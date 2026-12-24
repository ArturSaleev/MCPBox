package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ArturSaleev/MCPBox/internal/models"
	"github.com/ArturSaleev/MCPBox/internal/orchestrator"
	"github.com/ArturSaleev/MCPBox/internal/storage"
)

func TestRPCDiagnostics(t *testing.T) {
	ctx := context.Background()
	db, err := storage.NewStore(filepath.Join(t.TempDir(), "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := NewServer(db, orchestrator.NewRegistry(ctx))
	project := models.Project{Name: "trace"}
	if err := db.CreateProject(ctx, &project); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req projectRequestEnvelope
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return
		}
		switch r.URL.Path {
		case "/hang":
			select {
			case <-r.Context().Done():
			case <-time.After(15 * time.Second):
			}
			return
		case "/fail":
			http.Error(w, "PRIVATE_BODY", 503)
			return
		}
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{}}})
	}))
	defer upstream.Close()
	server := models.MCPServer{ProjectID: project.ID, Name: "trace", Transport: models.ServerTransportHTTPStream, IsEnabled: true, URL: upstream.URL}
	if err := db.AddServer(ctx, &server); err != nil {
		t.Fatal(err)
	}
	api.initializedServers[server.ID] = true
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, tc := range []struct {
		path, want string
		ctx        context.Context
	}{{"/hang", "timeout", ctx}, {"/fail", "http_503", ctx}, {"/cancel", "canceled", canceled}, {"/ok", "ok", ctx}} {
		t.Run(tc.want, func(t *testing.T) {
			server.URL = upstream.URL + tc.path
			_, _, err := api.dispatchProjectJSONRPC(tc.ctx, "Claude", project, []models.MCPServer{server}, []byte(`{"id":1,"method":"tools/list","params":{"key":"PRIVATE_INPUT"}}`))
			if tc.want == "timeout" {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("got %v", err)
				}
				saved, err := db.GetServer(ctx, server.ID)
				if err != nil || saved.HealthStatus != models.ServerHealthFailed {
					t.Fatal("timeout did not update health")
				}
			}
			logs, err := db.ListAuditLogs(ctx, &project.ID, 20)
			if err != nil || len(logs) < 4 {
				t.Fatalf("missing logs %v", err)
			}
			var result map[string]any
			if json.Unmarshal([]byte(logs[len(logs)-1].Detail), &result) != nil || logs[len(logs)-1].Action != "mcp_result" || result["outcome"] != tc.want {
				t.Fatalf("unexpected result %+v", logs[len(logs)-1])
			}
			if tc.want == "ok" && result["count"] != float64(0) {
				t.Fatal(result)
			}
			if logs[len(logs)-2].Action != "mcp_upstream_result" || logs[len(logs)-2].ServerID == nil || !strings.Contains(logs[len(logs)-2].Detail, result["request_id"].(string)) {
				t.Fatal(logs[len(logs)-2])
			}
			for _, l := range logs {
				if strings.Contains(l.Detail, "PRIVATE") {
					t.Fatal("leaked payload")
				}
			}
			metrics, err := db.ListPerformanceMetrics(ctx, &project.ID, time.Time{})
			if err != nil || len(metrics) == 0 {
				t.Fatal("missing metric")
			}
			last := metrics[len(metrics)-1]
			if last.Success != (tc.want == "ok") || (!last.Success && last.ErrorDetail != tc.want) {
				t.Fatal(last)
			}
			for _, m := range metrics {
				if m.Success != (m.ErrorDetail == "") || strings.Contains(m.ErrorDetail, "PRIVATE") {
					t.Fatal(m)
				}
			}
		})
	}
}
