package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestServeConnectionURLsFindsMatchingHTTPSProxy(t *testing.T) {
	t.Parallel()

	config := tailscaleServeConfig{
		TCP: map[string]tailscaleServeTCP{
			"443": {HTTPS: true},
		},
		Web: map[string]tailscaleServeWeb{
			"mcpbox.example.ts.net:443": {
				Handlers: map[string]tailscaleServeHandler{
					"/": {Proxy: "http://127.0.0.1:38182"},
				},
			},
		},
	}

	got := serveConnectionURLs(config, "38182", "/mcp/project-token")
	want := "https://mcpbox.example.ts.net/mcp/project-token"
	if !slices.Contains(got, want) {
		t.Fatalf("serveConnectionURLs() = %#v, want %q", got, want)
	}
}

func TestServeConnectionURLsIgnoresUnrelatedProxy(t *testing.T) {
	t.Parallel()

	config := tailscaleServeConfig{
		TCP: map[string]tailscaleServeTCP{
			"443": {HTTPS: true},
		},
		Web: map[string]tailscaleServeWeb{
			"other.example.ts.net:443": {
				Handlers: map[string]tailscaleServeHandler{
					"/": {Proxy: "http://127.0.0.1:8080"},
				},
			},
		},
	}

	if got := serveConnectionURLs(config, "38182", "/mcp/project-token"); len(got) != 0 {
		t.Fatalf("serveConnectionURLs() = %#v, want no URLs", got)
	}
}

func TestServeConnectionURLsReadsTailscaleService(t *testing.T) {
	t.Parallel()

	config := tailscaleServeConfig{
		Services: map[string]tailscaleServeConfig{
			"svc:mcpbox": {
				TCP: map[string]tailscaleServeTCP{
					"443": {HTTPS: true},
				},
				Web: map[string]tailscaleServeWeb{
					"mcpbox-service.example.ts.net:443": {
						Handlers: map[string]tailscaleServeHandler{
							"/mcp": {Proxy: "http://localhost:38182"},
						},
					},
				},
			},
		},
	}

	got := serveConnectionURLs(config, "38182", "/mcp/project-token")
	want := "https://mcpbox-service.example.ts.net/mcp/project-token"
	if !slices.Contains(got, want) {
		t.Fatalf("serveConnectionURLs() = %#v, want %q", got, want)
	}
}

func serveConnectionURLs(config tailscaleServeConfig, port, path string) []string {
	routes := map[string]string{}
	config.collectRoutes(routes, "127.0.0.1", port, path)
	urls := make([]string, 0, len(routes))
	for u := range routes {
		urls = append(urls, u)
	}
	return urls
}

func TestForegroundFunnelOptions(t *testing.T) {
	t.Setenv("MCPBOX_PUBLIC_MCP_URL", "")
	s := Server{connectHost: "127.0.0.1", connectPort: 38182}
	r := httptest.NewRequest("GET", "http://localhost:38181/api/projects", nil)
	snap := tailscaleSnapshot{online: true, serveKnown: true, dnsName: "demo.example.ts.net", ips: []string{"100.64.0.1"}}
	if err := json.Unmarshal([]byte(`{"Foreground":{"session":{"TCP":{"443":{"HTTPS":true},"8443":{"HTTPS":true}},"Web":{"demo.example.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:38182"}}},"demo.example.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://localhost:38182"}}}},"AllowFunnel":{"demo.example.ts.net:443":true}}}}`), &snap.serve); err != nil {
		t.Fatal(err)
	}
	urls, kinds, status := s.connectionOptions(r, "test", snap)
	public := "https://demo.example.ts.net/mcp/test"
	private := "https://demo.example.ts.net:8443/mcp/test"
	if status != "on" || kinds[public] != "funnel" || kinds[private] != "tailnet" || !slices.Contains(urls, public) || len(urls) != 4 || urls[0] != "http://127.0.0.1:38182/mcp/test" {
		t.Fatalf("unexpected options %v %v %s", urls, kinds, status)
	}
	cfg := snap.serve.Foreground["session"]
	cfg.AllowFunnel["demo.example.ts.net:443"] = false
	_, kinds, status = s.connectionOptions(r, "test", snap)
	if status != "off" || kinds[public] != "tailnet" {
		t.Fatal("private Serve mislabeled")
	}
	cfg.AllowFunnel["demo.example.ts.net:8443"] = true
	_, kinds, status = s.connectionOptions(r, "test", snap)
	if status != "on" || kinds[private] != "funnel" {
		t.Fatal("nonstandard public port lost")
	}
	cfg.Web["demo.example.ts.net:8443"].Handlers["/mcp"] = tailscaleServeHandler{Proxy: "http://localhost:38181"}
	_, kinds, status = s.connectionOptions(r, "test", snap)
	if status != "off" || kinds[private] != "" {
		t.Fatal("more specific mount ignored")
	}
	snap.serveKnown = false
	_, _, status = s.connectionOptions(r, "test", snap)
	if status != "unknown" {
		t.Fatal("failed discovery shown as disabled")
	}
	s.connectHost = "0.0.0.0"
	_, kinds, _ = s.connectionOptions(r, "test", snap)
	if kinds["http://demo.example.ts.net:38182/mcp/test"] != "tailnet" {
		t.Fatal("missing direct tailnet access")
	}
}
