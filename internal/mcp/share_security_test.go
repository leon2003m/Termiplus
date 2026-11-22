//go:build !noshare

package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// MCP-02: a share link shows only its owner's one session, image only, to its
// one viewer. Nothing the viewer sends changes the session or user the
// gateway is asked for, and the viewer never supplies the control key.
func TestShareLinkScope(t *testing.T) {
	data := screenFixture(t)
	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" user="+strings.Join(r.Header.Values("X-User-Id"), ",")+" key="+strings.Join(r.Header.Values(controlKeyHeaderMCP), ","))
		mu.Unlock()
		_, _ = w.Write(data)
	}))
	defer upstream.Close()
	shares, err := OpenShareStore("")
	if err != nil {
		t.Fatal(err)
	}
	sh, token, err := shares.Create("alice", "ot-u-0123456789abcdef-default", "default", time.Hour, "viewer", "")
	if err != nil {
		t.Fatal(err)
	}
	revokedSh, revoked, err := shares.Create("alice", "ot-u-0123456789abcdef-default", "default", time.Hour, "viewer", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := shares.Revoke("alice", revokedSh.ID); err != nil {
		t.Fatal(err)
	}
	expiredSh, expired, err := shares.Create("alice", "ot-u-0123456789abcdef-default", "default", time.Hour, "viewer", "")
	if err != nil {
		t.Fatal(err)
	}
	shares.mu.Lock()
	expiredSh.Expires = time.Now().Add(-time.Second)
	shares.shares[expiredSh.Hash] = expiredSh
	shares.mu.Unlock()

	h, err := NewDesktopHandler(&Server{shares: shares}, nil, upstream.URL, "the-control-key")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	do := func(method, path string, hdr map[string][]string) int {
		r, err := http.NewRequest(method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, vs := range hdr {
			for _, v := range vs {
				r.Header.Add(k, v)
			}
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	viewer := map[string][]string{proxyUserHeader: {"viewer"}}
	forged := map[string][]string{
		proxyUserHeader:     {"viewer"},
		"X-User-Id":         {"bob"},
		controlKeyHeaderMCP: {"forged-key"},
	}
	base := sharePathPrefix + token
	for _, c := range []struct {
		name, method, path string
		hdr                map[string][]string
		want               int
	}{
		{"viewer sees the page", "GET", base + "/", viewer, 200},
		{"forged headers and query", "GET", base + "/screen.png?session=other&user=bob", forged, 200},
		{"someone else", "GET", base + "/screen.png", map[string][]string{proxyUserHeader: {"mallory"}}, 403},
		{"two user headers", "GET", base + "/screen.png", map[string][]string{proxyUserHeader: {"viewer", "mallory"}}, 401},
		{"not signed in", "GET", base + "/screen.png", nil, 401},
		{"unknown token", "GET", sharePathPrefix + strings.Repeat("0", 64) + "/screen.png", viewer, 404},
		{"revoked token", "GET", sharePathPrefix + revoked + "/screen.png", viewer, 404},
		{"expired token", "GET", sharePathPrefix + expired + "/screen.png", viewer, 404},
		{"input", "POST", base + "/screen.png", viewer, 403},
		{"other route", "GET", base + "/files", viewer, 404},
		{"traversal", "GET", base + "/../screen.png", viewer, 404},
		{"stream", "GET", base + "/stream/", viewer, 404},
	} {
		if got := do(c.method, c.path, c.hdr); got != c.want {
			t.Errorf("%s: %s %s = %d, want %d", c.name, c.method, c.path, got, c.want)
		}
	}
	if got := do("GET", base+"/screen.png", map[string][]string{proxyUserHeader: {"viewer"}, "Upgrade": {"websocket"}, "Connection": {"Upgrade"}}); got != 403 {
		t.Errorf("upgrade: %d", got)
	}

	want := "GET /control/v1/screen/" + sh.Session + " user=alice key=the-control-key"
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != want {
		t.Fatalf("gateway saw %q, want exactly [%q]", seen, want)
	}
}
