package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const tailscaleSnapshotTTL = 5 * time.Second

type tailscaleStatusPayload struct {
	BackendState string `json:"BackendState"`
	Self         struct {
		TailscaleIPs []string `json:"TailscaleIPs"`
		DNSName      string   `json:"DNSName"`
		Online       bool     `json:"Online"`
	} `json:"Self"`
}

type tailscaleServeTCP struct {
	HTTP  bool `json:"HTTP"`
	HTTPS bool `json:"HTTPS"`
}

type tailscaleServeHandler struct {
	Proxy string `json:"Proxy"`
}

type tailscaleServeWeb struct {
	Handlers map[string]tailscaleServeHandler `json:"Handlers"`
}

type tailscaleServeConfig struct {
	Foreground  map[string]tailscaleServeConfig `json:"Foreground"`
	AllowFunnel map[string]bool                 `json:"AllowFunnel"`
	TCP         map[string]tailscaleServeTCP    `json:"TCP"`
	Web         map[string]tailscaleServeWeb    `json:"Web"`
	Services    map[string]tailscaleServeConfig `json:"Services"`
}

type tailscaleSnapshot struct {
	online     bool
	serveKnown bool
	ips        []string
	dnsName    string
	serve      tailscaleServeConfig
	discovered time.Time
}

var tailscaleCache struct {
	sync.Mutex
	snapshot tailscaleSnapshot
}

func cachedTailscaleSnapshot() tailscaleSnapshot {
	tailscaleCache.Lock()
	defer tailscaleCache.Unlock()

	if time.Since(tailscaleCache.snapshot.discovered) < tailscaleSnapshotTTL {
		return tailscaleCache.snapshot
	}

	tailscaleCache.snapshot = discoverTailscaleSnapshot()
	return tailscaleCache.snapshot
}

func discoverTailscaleSnapshot() tailscaleSnapshot {
	snapshot := tailscaleSnapshot{discovered: time.Now()}
	executable := tailscaleExecutable()
	if executable == "" {
		return snapshot
	}

	var status tailscaleStatusPayload
	if !runTailscaleJSON(executable, &status, "status", "--json") {
		return snapshot
	}
	if !strings.EqualFold(strings.TrimSpace(status.BackendState), "running") || !status.Self.Online {
		return snapshot
	}

	snapshot.online = true
	snapshot.dnsName = strings.TrimSuffix(strings.TrimSpace(status.Self.DNSName), ".")
	snapshot.ips = status.Self.TailscaleIPs
	snapshot.serveKnown = runTailscaleJSON(executable, &snapshot.serve, "serve", "status", "--json")
	return snapshot
}

func tailscaleExecutable() string {
	if executable, err := exec.LookPath("tailscale"); err == nil {
		return executable
	}

	const macOSAppExecutable = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
	if info, err := os.Stat(macOSAppExecutable); err == nil && !info.IsDir() {
		return macOSAppExecutable
	}
	return ""
}

func runTailscaleJSON(executable string, target any, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	output, err := exec.CommandContext(ctx, executable, args...).Output()
	if err != nil {
		return false
	}
	return json.Unmarshal(output, target) == nil
}

func (config tailscaleServeConfig) collectRoutes(routes map[string]string, bindHost, connectPort, requestPath string) {
	for _, nested := range []map[string]tailscaleServeConfig{config.Services, config.Foreground} {
		for _, child := range nested {
			child.collectRoutes(routes, bindHost, connectPort, requestPath)
		}
	}
	for listener, web := range config.Web {
		if !serveWebTargetsPort(web, bindHost, connectPort, requestPath) {
			continue
		}
		host, listenerPort := splitHostPort(listener)
		if host == "" {
			continue
		}

		scheme := "http"
		if tcp, ok := config.TCP[listenerPort]; ok && tcp.HTTPS {
			scheme = "https"
		} else if listenerPort == "443" {
			scheme = "https"
		}

		authority := host
		if listenerPort != "" && !isDefaultURLPort(scheme, listenerPort) {
			authority = net.JoinHostPort(host, listenerPort)
		}
		target := scheme + "://" + authority + requestPath
		if config.AllowFunnel[listener] && scheme == "https" {
			routes[target] = "funnel"
		} else if routes[target] == "" {
			routes[target] = "tailnet"
		}
	}
}

func serveWebTargetsPort(web tailscaleServeWeb, bindHost, connectPort, requestPath string) bool {
	// A narrower mount overrides the root handler, even when it targets another app.
	best, proxy := -1, ""
	for mountPath, handler := range web.Handlers {
		mountPath = strings.TrimSpace(mountPath)
		if mountPath == "" {
			mountPath = "/"
		}
		if mountPath != "/" && requestPath != mountPath && !strings.HasPrefix(requestPath, strings.TrimSuffix(mountPath, "/")+"/") {
			continue
		}
		if len(mountPath) > best {
			best, proxy = len(mountPath), handler.Proxy
		}
	}
	return proxyTargetsPort(proxy, bindHost, connectPort)
}

func proxyTargetsPort(rawProxy, bindHost, connectPort string) bool {
	rawProxy = strings.TrimSpace(rawProxy)
	if rawProxy == "" || connectPort == "" {
		return false
	}
	if !strings.Contains(rawProxy, "://") {
		rawProxy = "http://" + rawProxy
	}

	parsed, err := url.Parse(rawProxy)
	if err != nil || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https" && parsed.Scheme != "https+insecure") {
		return false
	}
	target := parsed.Hostname()
	if !loopbackHost(target) && target != bindHost {
		return false
	}
	if !isWildcardHost(bindHost) && target != bindHost && !(loopbackHost(bindHost) && loopbackHost(target) && (target == "localhost" || bindHost == "localhost")) {
		return false
	}
	port := parsed.Port()
	if port == "" {
		if parsed.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return port == connectPort
}

func isDefaultURLPort(scheme, port string) bool {
	return (scheme == "https" && port == "443") || (scheme == "http" && port == "80")
}

func loopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()
}

func (snapshot tailscaleSnapshot) directHost(host string) bool {
	return snapshot.online && (slices.Contains(snapshot.ips, host) || (snapshot.dnsName != "" && strings.EqualFold(snapshot.dnsName, host)))
}
