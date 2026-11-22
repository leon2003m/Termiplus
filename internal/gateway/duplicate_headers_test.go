package gateway

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

// A repeated identity or key header must be refused, never resolved to its
// first copy: a proxy in front may pick a different copy than Header.Get does.

func (h *harness) raw(t *testing.T, method, path string, hdr http.Header) int {
	t.Helper()
	req, _ := http.NewRequest(method, h.gw.URL+path, nil)
	req.Header = hdr
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func hdrs(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

func TestDuplicateHeadersRefusedOnTerminalAPI(t *testing.T) {
	h := newHarness(t)
	bearer := "Bearer " + testAPIKey
	cases := []struct {
		name string
		hdr  http.Header
		want int
	}{
		{"two user ids", hdrs("Authorization", bearer, "X-User-Id", "alice", "X-User-Id", "bob"), 400},
		{"same user id twice", hdrs("Authorization", bearer, "X-User-Id", "alice", "X-User-Id", "alice"), 400},
		{"two session ids", hdrs("Authorization", bearer, "X-User-Id", "alice", "X-Session-Id", "c1", "X-Session-Id", "c2"), 400},
		{"two bearers, first valid", hdrs("Authorization", bearer, "Authorization", "Bearer wrong", "X-User-Id", "alice"), 401},
		{"two bearers, second valid", hdrs("Authorization", "Bearer wrong", "Authorization", bearer, "X-User-Id", "alice"), 401},
		{"the valid bearer twice", hdrs("Authorization", bearer, "Authorization", bearer, "X-User-Id", "alice"), 401},
	}
	for _, c := range cases {
		for _, path := range []string{"/files/cwd", "/p/scratch/files/cwd"} {
			if got := h.raw(t, http.MethodGet, path, c.hdr); got != c.want {
				t.Errorf("%s %s: got %d, want %d", c.name, path, got, c.want)
			}
		}
	}
	if h.docker.creates != 0 {
		t.Fatalf("duplicate headers created %d containers", h.docker.creates)
	}
	// The single-header request still works.
	if got := h.raw(t, http.MethodGet, "/files/cwd", hdrs("Authorization", bearer, "X-User-Id", "alice")); got != 200 {
		t.Fatalf("single headers: %d", got)
	}
}

func TestDuplicateUserIDRefusedOnWebSocket(t *testing.T) {
	h := newHarness(t)
	addr := strings.TrimPrefix(h.gw.URL, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	fmt.Fprintf(c, "GET /terminals/x HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\nX-User-Id: alice\r\nX-User-Id: bob\r\n\r\n", addr, key)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("duplicate X-User-Id on upgrade: got %d, want 400", resp.StatusCode)
	}
	if h.docker.creates != 0 {
		t.Fatalf("refused upgrade created %d containers", h.docker.creates)
	}
}

func TestDuplicateHeadersRefusedOnControlAPI(t *testing.T) {
	h := newHarness(t, withControl)
	body := `{"workspace":"scratch"}`
	post := func(hdr http.Header) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, h.gw.URL+"/control/v1/sessions", strings.NewReader(body))
		req.Header = hdr
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := post(hdrs(controlKeyHeader, testControlKey, "X-User-Id", "alice", "X-User-Id", "bob")); got != 400 {
		t.Errorf("two user ids: got %d, want 400", got)
	}
	if got := post(hdrs(controlKeyHeader, testControlKey, controlKeyHeader, testControlKey, "X-User-Id", "alice")); got != 401 {
		t.Errorf("two control keys: got %d, want 401", got)
	}
	if got := h.raw(t, http.MethodGet, "/control/v1/sessions", hdrs(controlKeyHeader, testControlKey, "X-User-Id", "alice", "X-User-Id", "bob")); got != 400 {
		t.Errorf("list with two user ids: got %d, want 400", got)
	}
	if h.docker.creates != 0 {
		t.Fatalf("duplicate headers created %d containers", h.docker.creates)
	}
}

func TestDuplicateHeadersRefusedOnAdminAPI(t *testing.T) {
	h := homesHarness(t, false)
	if got := h.raw(t, http.MethodGet, "/admin/netpolicy", hdrs("X-Admin-Key", testAdminKey, "X-Admin-Key", testAdminKey)); got != 401 {
		t.Errorf("two admin keys: got %d, want 401", got)
	}
	if got := h.raw(t, http.MethodGet, "/admin/netpolicy", hdrs("X-Admin-Key", "wrong", "X-Admin-Key", testAdminKey)); got != 401 {
		t.Errorf("wrong then right admin key: got %d, want 401", got)
	}
	if got := h.raw(t, http.MethodGet, "/admin/homes/default/archive", hdrs("X-Admin-Key", testAdminKey, "X-User-Id", "alice", "X-User-Id", "bob")); got != 400 {
		t.Errorf("home export with two user ids: got %d, want 400", got)
	}
	if got := h.raw(t, http.MethodGet, "/admin/netpolicy", hdrs("X-Admin-Key", testAdminKey)); got != 200 {
		t.Errorf("single admin key: got %d", got)
	}
	if h.docker.creates != 0 {
		t.Fatalf("duplicate headers created %d containers", h.docker.creates)
	}
}
