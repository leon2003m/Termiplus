package mcp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resolves(names ...string) func(context.Context, string) ([]net.IPAddr, error) {
	return func(_ context.Context, host string) ([]net.IPAddr, error) {
		for _, n := range names {
			if n == host {
				return []net.IPAddr{{IP: net.ParseIP("10.0.5.2")}}, nil
			}
		}
		return nil, errors.New("no such host")
	}
}

func TestReadinessCheck(t *testing.T) {
	gateway := func(status int) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				status = http.StatusNotFound
			}
			if status == http.StatusFound {
				w.Header().Set("Location", "/healthz")
			}
			w.WriteHeader(status)
		}))
		t.Cleanup(s.Close)
		return s
	}
	ok, broken, redirect := gateway(http.StatusOK), gateway(http.StatusBadGateway), gateway(http.StatusFound)
	down := gateway(http.StatusOK)
	down.Close()

	both := []string{"mcp-oidc", "desk-auth"}
	for _, c := range []struct {
		name    string
		peers   []string
		lookup  func(context.Context, string) ([]net.IPAddr, error)
		gateway string
		want    string
	}{
		{"all good", both, resolves(both...), ok.URL + "/", ""},
		{"dev mode: no peers", nil, resolves(), ok.URL, ""},
		{"stub backend: no gateway", nil, resolves(), "", ""},
		{"first peer missing", both, resolves("desk-auth"), ok.URL, `"mcp-oidc" does not resolve`},
		{"second peer missing", both, resolves("mcp-oidc"), ok.URL, `"desk-auth" does not resolve`},
		{"peer without address", both, func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }, ok.URL, "does not resolve"},
		{"gateway error", nil, resolves(), broken.URL, "answered 502"},
		{"gateway redirect", nil, resolves(), redirect.URL, "answered 302"},
		{"gateway down", nil, resolves(), down.URL, "not reachable"},
		{"bad URL", nil, resolves(), "http://user:s3cret@[bad", "not a valid URL"},
	} {
		err := (&Readiness{Peers: c.peers, Lookup: c.lookup, GatewayURL: c.gateway}).Check(context.Background())
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		case err != nil && (strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "127.0.0.1")):
			t.Errorf("%s: reason names the URL: %v", c.name, err)
		}
	}
}

// A hanging gateway must not hang the health answer.
func TestReadinessCheckIsBounded(t *testing.T) {
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer s.Close()
	defer close(release)
	start := time.Now()
	if err := (&Readiness{GatewayURL: s.URL}).Check(context.Background()); err == nil {
		t.Fatal("a gateway that never answers passed")
	}
	if d := time.Since(start); d >= 3*time.Second {
		t.Fatalf("check took %v, the healthcheck client gives up after 3s", d)
	}
}

// Only loopback gets the health answer; everything else is left to the
// PeerFilter, unchanged.
func TestReadinessWrapKeepsPeerFilter(t *testing.T) {
	served := 0
	f := OnlyFrom("mcp-oidc", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }))
	f.Lookup = resolves("mcp-oidc")
	h := &Readiness{Peers: []string{"mcp-oidc"}, Lookup: resolves("mcp-oidc")}
	wrapped := h.Wrap(f)
	call := func(method, path, remote string) (int, string) {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		w := httptest.NewRecorder()
		wrapped.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	for _, remote := range []string{"127.0.0.1:4000", "[::1]:4000", "[::ffff:127.0.0.1]:4000"} {
		if code, _ := call(http.MethodGet, ReadyPath, remote); code != http.StatusOK {
			t.Errorf("loopback %s: %d", remote, code)
		}
	}
	for _, c := range []struct{ method, path, remote string }{
		{http.MethodGet, ReadyPath, "10.0.6.3:4000"},
		{http.MethodGet, ReadyPath, "[2001:db8::1]:4000"},
		{http.MethodGet, ReadyPath, "garbage"},
		{http.MethodPost, ReadyPath, "127.0.0.1:4000"},
		{http.MethodGet, ReadyPath + "/", "127.0.0.1:4000"},
		{http.MethodGet, "/mcp", "127.0.0.1:4000"},
		{http.MethodPost, "/", "127.0.0.1:4000"},
	} {
		if code, _ := call(c.method, c.path, c.remote); code != http.StatusUnauthorized {
			t.Errorf("%s %s from %s: got %d, want 401", c.method, c.path, c.remote, code)
		}
	}
	if served != 0 {
		t.Fatalf("handler behind the filter reached %d times", served)
	}
	// The proxy's own request for the path reaches the server as before.
	if code, _ := call(http.MethodGet, ReadyPath, "10.0.5.2:4000"); code != http.StatusOK || served != 1 {
		t.Fatalf("the proxy: %d, served %d", code, served)
	}

	h.Lookup = resolves()
	code, body := call(http.MethodGet, ReadyPath, "127.0.0.1:4000")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "does not resolve") {
		t.Fatalf("unresolved peer: %d %q", code, body)
	}
}
