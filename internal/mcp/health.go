package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ReadyPath is the path the binary's own -healthcheck requests. It is answered
// only to loopback connections; see Readiness.Wrap.
const ReadyPath = "/readyz"

// readyTimeout bounds one readiness check. It stays below the 3s client
// timeout of -healthcheck (config.HealthcheckIfRequested), so that the reason
// still reaches the container's health log.
const readyTimeout = 2500 * time.Millisecond

// Readiness answers whether the server can do its work, not only whether its
// port is open.
type Readiness struct {
	// Peers are the host names the listeners' PeerFilters answer to. While one
	// of them does not resolve, its listener refuses every request.
	Peers []string
	// GatewayURL is the gateway's base URL; empty skips the gateway check.
	GatewayURL string
	// Lookup resolves a peer; nil uses the system resolver.
	Lookup func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Check returns nil when every peer resolves and the gateway answers its health
// path. The error text holds no URL and no secret.
func (h *Readiness) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	lookup := h.Lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	for _, p := range h.Peers {
		if addrs, err := lookup(ctx, p); err != nil || len(addrs) == 0 {
			return fmt.Errorf("listener peer %q does not resolve", p)
		}
	}
	if h.GatewayURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.GatewayURL, "/")+"/healthz", nil)
	if err != nil {
		return errors.New("GATEWAY_URL is not a valid URL")
	}
	// A redirect is not a healthy gateway.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("gateway health path is not reachable")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gateway health path answered %d", resp.StatusCode)
	}
	return nil
}

// Wrap answers GET ReadyPath from a loopback address. Every other request,
// including one for ReadyPath from another address, goes to next unchanged, so
// next's PeerFilter decides about it as before.
func (h *Readiness) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != ReadyPath || !fromLoopback(r) {
			next.ServeHTTP(w, r)
			return
		}
		if err := h.Check(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
}

// fromLoopback reports whether the connection comes from this container. The
// kernel drops loopback source addresses that arrive on a network interface.
func fromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
