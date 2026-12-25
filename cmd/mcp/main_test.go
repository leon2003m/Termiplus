package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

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

// startMCP runs main() in a child process on a free loopback port and waits
// until it listens. The child is stopped when the test ends.
func startMCP(t *testing.T, env map[string]string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartupChild$")
	cmd.Env = []string{"TP_TEST_CHILD=1", "PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "LISTEN_ADDR=" + addr}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			c.Close()
			return addr
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("mcp did not listen: %v\n%s", err, out.String())
		}
	}
}

// The container healthcheck asks the running server over loopback: it fails
// while a peer does not resolve or the gateway is down, and the peer filter
// still refuses every other loopback request.
func TestHealthcheck(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer gateway.Close()
	// mcp needs the gateway to start, so this one stops afterwards.
	stopping := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer stopping.Close()

	proxy := func(peer, gatewayURL string) map[string]string {
		env := mcpProxyBase(t)
		delete(env, "LISTEN_ADDR")
		delete(env, "MCP_STUB_BACKEND")
		env["MCP_TRUSTED_PEER"] = peer
		env["GATEWAY_URL"] = gatewayURL
		return env
	}
	dev := map[string]string{
		"CONTROL_API_KEY": mcpTestKey,
		"MCP_AUTH":        "dev",
		"MCP_DEV_TOKEN":   mcpTestKey,
		"GATEWAY_URL":     gateway.URL,
	}
	uiPeerMissing := proxy("localhost", gateway.URL)
	uiPeerMissing["UI_LISTEN_ADDR"] = "127.0.0.1:0"
	uiPeerMissing["UI_TRUSTED_PEER"] = "desk.invalid"

	for _, c := range []struct {
		name string
		env  map[string]string
		want string // empty: healthy
	}{
		{"proxy mode", proxy("localhost", gateway.URL), ""},
		{"dev mode needs no peer", dev, ""},
		{"MCP peer does not resolve", proxy("oidc.invalid", gateway.URL), `"oidc.invalid" does not resolve`},
		{"console peer does not resolve", uiPeerMissing, `"desk.invalid" does not resolve`},
		{"gateway stopped", proxy("localhost", stopping.URL), "gateway health path is not reachable"},
	} {
		addr := startMCP(t, c.env)
		if c.env["GATEWAY_URL"] == stopping.URL {
			stopping.Close()
		}
		check := map[string]string{"TP_TEST_HEALTHCHECK": "1", "LISTEN_ADDR": addr}
		out, err := runMCPChild(t, check, nil)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v\n%s", c.name, err, out)
		case c.want != "" && (err == nil || !strings.Contains(out, c.want)):
			t.Errorf("%s: err %v, output %q, want %q", c.name, err, out, c.want)
		}
		if strings.Contains(out, mcpTestKey) {
			t.Errorf("%s: the health answer holds a key", c.name)
		}
	}
	// Nothing listens.
	if out, err := runMCPChild(t, map[string]string{"TP_TEST_HEALTHCHECK": "1", "LISTEN_ADDR": stopping.Listener.Addr().String()}, nil); err == nil {
		t.Errorf("port closed: healthcheck passed\n%s", out)
	}
}
