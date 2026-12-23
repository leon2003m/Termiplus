package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"termiplus/internal/mcp"
)

// Role lists from the environment: blanks and empty entries are dropped.
func TestSplitRoles(t *testing.T) {
	for in, want := range map[string][]string{
		"":                       nil,
		" , ,":                   nil,
		"admin":                  {"admin"},
		" admin , termiplus-ops": {"admin", "termiplus-ops"},
		"a,,b,":                  {"a", "b"},
	} {
		got := splitRoles(in)
		if len(got) != len(want) {
			t.Errorf("splitRoles(%q) = %q, want %q", in, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("splitRoles(%q) = %q, want %q", in, got, want)
			}
		}
	}
}

// In proxy mode the MCP listener answers only its sign-in proxy; a request
// with forged identity headers from any other address gets 401.
func TestMainHandlerPeerFilter(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	forged := func(h http.Handler, remote string) int {
		reached = false
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-User", "x")
		r.Header.Set("X-Forwarded-Groups", "termiplus-admin")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}

	t.Setenv("MCP_AUTH", "proxy")
	t.Setenv("MCP_TRUSTED_PEER", "")
	h := mainHandler(next)
	pf, ok := h.(*mcp.PeerFilter)
	if !ok || pf.Host != "mcp-oidc" {
		t.Fatalf("proxy mode: handler = %T %+v, want PeerFilter for mcp-oidc", h, h)
	}
	pf.Lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}}, nil
	}
	if code := forged(h, "10.0.0.3:5000"); code != http.StatusUnauthorized || reached {
		t.Errorf("other peer: code %d, reached %v; want 401 and not reached", code, reached)
	}
	if code := forged(h, "10.0.0.2:5000"); code != http.StatusOK || !reached {
		t.Errorf("trusted peer: code %d, reached %v; want 200 and reached", code, reached)
	}

	t.Setenv("MCP_TRUSTED_PEER", "auth-proxy")
	if pf, ok := mainHandler(next).(*mcp.PeerFilter); !ok || pf.Host != "auth-proxy" {
		t.Errorf("MCP_TRUSTED_PEER not used: %+v", pf)
	}

	t.Setenv("MCP_AUTH", "dev")
	if _, ok := mainHandler(next).(*mcp.PeerFilter); ok {
		t.Error("dev mode must not filter peers (static token, no proxy)")
	}
}

// The container healthcheck runs inside the mcp container, so the peer filter
// of proxy mode refuses its HTTP requests. The check must pass anyway while the
// listener accepts connections, and fail when nothing listens.
func TestHealthcheckPassesBehindPeerFilter(t *testing.T) {
	t.Setenv("MCP_AUTH", "proxy")
	t.Setenv("MCP_TRUSTED_PEER", "")
	h := mainHandler(http.NotFoundHandler())
	h.(*mcp.PeerFilter).Lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}}, nil
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("loopback request: %d, want 401 (the filter must stay strict)", resp.StatusCode)
	}
	env := map[string]string{"TP_TEST_HEALTHCHECK": "1", "LISTEN_ADDR": srv.Listener.Addr().String()}
	if out, err := runMCPChild(t, env, nil); err != nil {
		t.Errorf("listening: %v\n%s", err, out)
	}
	srv.Close()
	if out, err := runMCPChild(t, env, nil); err == nil {
		t.Errorf("port closed: healthcheck passed\n%s", out)
	}
}
