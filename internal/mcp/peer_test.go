package mcp

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"termiplus/internal/denylog"
)

func TestPeerFilterOnlyServesItsProxy(t *testing.T) {
	served := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { served++ })
	proxy := "10.0.5.2"
	lookups := 0
	f := OnlyFrom("desk-auth", next)
	f.Lookup = func(_ context.Context, host string) ([]net.IPAddr, error) {
		lookups++
		if host != "desk-auth" {
			t.Fatalf("looked up %q", host)
		}
		return []net.IPAddr{{IP: net.ParseIP(proxy)}}, nil
	}
	clock := time.Unix(1000, 0)
	f.now = func() time.Time { return clock }

	call := func(remote string) int {
		r := httptest.NewRequest(http.MethodGet, "/ui/api/me", nil)
		r.RemoteAddr = remote
		// Identity headers alone never get a request past the filter.
		r.Header.Set("X-Forwarded-User", "x")
		r.Header.Set("X-Forwarded-Groups", "termiplus-admin")
		w := httptest.NewRecorder()
		f.ServeHTTP(w, r)
		return w.Code
	}

	for _, remote := range []string{"10.0.6.3:4000", "127.0.0.1:4000", "[::1]:4000", "garbage", "10.0.5.20:1"} {
		if got := call(remote); got != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", remote, got)
		}
	}
	if served != 0 {
		t.Fatalf("other peers reached the handler %d times", served)
	}
	if got := call("10.0.5.2:4000"); got != http.StatusOK || served != 1 {
		t.Fatalf("the proxy: got %d, served %d", got, served)
	}
	if got := call("[::ffff:10.0.5.2]:4000"); got != http.StatusOK {
		t.Fatalf("the proxy as a v4-mapped address: got %d", got)
	}
	if lookups != 1 {
		t.Fatalf("lookups within the TTL: %d, want 1", lookups)
	}

	// The proxy restarts with another address: after the TTL the old one is
	// no longer trusted.
	proxy = "10.0.5.9"
	clock = clock.Add(peerTTL + time.Second)
	if got := call("10.0.5.2:4000"); got != http.StatusUnauthorized {
		t.Fatalf("stale address after the TTL: got %d", got)
	}
	if got := call("10.0.5.9:4000"); got != http.StatusOK {
		t.Fatalf("new address: got %d", got)
	}
}

func TestPeerFilterFailsClosedWhenTheProxyDoesNotResolve(t *testing.T) {
	f := OnlyFrom("desk-auth", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("served without a resolved proxy")
	}))
	calls := 0
	f.Lookup = func(context.Context, string) ([]net.IPAddr, error) {
		calls++
		return nil, errors.New("no such host")
	}
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.5.2:1"
		w := httptest.NewRecorder()
		f.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("got %d, want 401", w.Code)
		}
	}
	if calls != 2 {
		t.Fatalf("a failed lookup must not be cached: %d lookups", calls)
	}
}

func TestPeerFilterLogsRefusal(t *testing.T) {
	denylog.Reset()
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })
	f := OnlyFrom("mcp-oidc", http.NotFoundHandler())
	f.Lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.5.2")}}, nil
	}
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.RemoteAddr = "10.0.6.3:4000"
	f.ServeHTTP(httptest.NewRecorder(), r)
	if got := out.String(); !strings.Contains(got, "from 10.0.6.3:4000: only connections from mcp-oidc are answered") {
		t.Errorf("log = %q", got)
	}
}
