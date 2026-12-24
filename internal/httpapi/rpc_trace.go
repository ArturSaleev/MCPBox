package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"time"

	"github.com/ArturSaleev/MCPBox/internal/models"
)

const rpcDiscoveryTimeout = 10 * time.Second

type oauthConnectionKey struct{}
type rpcTraceKey struct{}
type rpcTrace struct {
	id, actor string
	project   uint
}

func rpcMethod(method string) string {
	switch method {
	case "initialize", "notifications/initialized", "ping", "tools/list", "tools/call", "resources/list", "resources/read", "prompts/list", "prompts/get":
		return method
	default:
		return "unknown"
	}
}

type rpcHTTPError int

func (e rpcHTTPError) Error() string { return fmt.Sprintf("upstream returned status %d", e) }

func (s *Server) markRPCTimeout(ctx context.Context, id uint, method string) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := s.store.UpdateServerHealth(writeCtx, id, models.ServerHealthFailed, rpcMethod(method)+": timeout", time.Now()); err != nil {
		log.Printf("server %d timeout status write failed: %v", id, err)
	}
}

func rpcOutcome(err error) string {
	var httpErr rpcHTTPError
	var netErr net.Error
	var syntaxErr *json.SyntaxError
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &httpErr):
		return fmt.Sprintf("http_%d", httpErr)
	case errors.As(err, &netErr):
		return "network_error"
	case errors.As(err, &syntaxErr):
		return "invalid_json"
	case isIgnorableAggregateListError(err):
		return "unsupported"
	default:
		return "error"
	}
}

func (s *Server) traceRPC(ctx context.Context, server *uint, action, method, outcome string, started time.Time, size int64, count int) {
	trace, ok := ctx.Value(rpcTraceKey{}).(rpcTrace)
	if !ok {
		return
	}
	detail := map[string]any{"request_id": trace.id, "method": rpcMethod(method), "outcome": outcome}
	if id, ok := ctx.Value(oauthConnectionKey{}).(uint); ok {
		detail["oauth_client_id"] = id
	}
	if !started.IsZero() {
		detail["duration_ms"] = time.Since(started).Milliseconds()
		detail["response_bytes"] = size
	}
	if count >= 0 {
		detail["count"] = count
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	s.logAudit(writeCtx, &trace.project, server, action, trace.actor, mustJSON(detail))
}

func (s *Server) dispatchProjectJSONRPC(ctx context.Context, actor string, project models.Project, servers []models.MCPServer, payload []byte) ([]byte, bool, error) {
	var req projectRequestEnvelope
	_ = json.Unmarshal(payload, &req)
	var id [12]byte
	rand.Read(id[:])
	ctx = context.WithValue(ctx, rpcTraceKey{}, rpcTrace{hex.EncodeToString(id[:]), actor, project.ID})
	started := time.Now()
	s.traceRPC(ctx, nil, "mcp_request", req.Method, "started", time.Time{}, 0, -1)
	response, send, err := s.processProjectJSONRPC(ctx, actor, project, servers, payload)
	outcome := rpcOutcome(err)
	count := -1
	if err == nil && send {
		var envelope struct {
			Error  *projectRPCError
			Result struct {
				Tools, Resources, Prompts []json.RawMessage
				IsError                   bool
			}
		}
		if json.Unmarshal(response, &envelope) != nil || envelope.Error != nil {
			outcome = "rpc_error"
		} else if envelope.Result.IsError {
			outcome = "tool_error"
		} else {
			switch req.Method {
			case "tools/list":
				count = len(envelope.Result.Tools)
			case "resources/list":
				count = len(envelope.Result.Resources)
			case "prompts/list":
				count = len(envelope.Result.Prompts)
			}
		}
	}
	s.traceRPC(ctx, nil, "mcp_result", req.Method, outcome, started, int64(len(response)), count)
	return response, send, err
}
