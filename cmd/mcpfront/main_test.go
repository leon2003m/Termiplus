package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type seen struct {
	method string
	cl     int64
	te     []string
	hdr    http.Header
	body   []byte
}

// front starts an upstream that records the request and answers with resp, and
// a front handler in front of it.
func front(t *testing.T, resp []byte) (*httptest.Server, *seen, *atomic.Int32) {
	t.Helper()
	got := &seen{}
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		got.method, got.cl, got.te, got.hdr = r.Method, r.ContentLength, r.TransferEncoding, r.Header.Clone()
		got.body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Write(resp)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	fs := httptest.NewServer(newHandler(u, maxBody))
	t.Cleanup(fs.Close)
	return fs, got, &calls
}

func TestBodyForwardedChunked(t *testing.T) {
	fs, got, _ := front(t, []byte("ok"))
	payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	req, _ := http.NewRequest("POST", fs.URL, bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer abc.def")
	req.Header.Set("X-Termiplus-Owui-User", "u1")
	req.Header.Set("X-Termiplus-Plugin-Key", "k")
	if req.ContentLength != int64(len(payload)) {
		t.Fatal("test client must send Content-Length")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.cl != -1 || len(got.te) == 0 || got.te[0] != "chunked" {
		t.Errorf("upstream saw ContentLength %d, TE %v; want chunked", got.cl, got.te)
	}
	if !bytes.Equal(got.body, payload) {
		t.Errorf("body = %q", got.body)
	}
	for k, v := range map[string]string{"Authorization": "Bearer abc.def", "X-Termiplus-Owui-User": "u1", "X-Termiplus-Plugin-Key": "k"} {
		if got.hdr.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, got.hdr.Get(k), v)
		}
	}
}

func TestIdentityHeadersNotChanged(t *testing.T) {
	fs, got, _ := front(t, []byte("ok"))
	req, _ := http.NewRequest("GET", fs.URL, nil)
	req.Header.Set("X-Forwarded-User", "evil")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.hdr.Get("X-Forwarded-User") != "evil" {
		t.Error("front must pass headers through; oauth2-proxy strips them")
	}
}

func TestTooLarge(t *testing.T) {
	fs, _, calls := front(t, []byte("ok"))
	for name, body := range map[string]io.Reader{
		"known length": bytes.NewReader(make([]byte, maxBody+1)),
		"chunked":      io.MultiReader(bytes.NewReader(make([]byte, maxBody+1))),
	} {
		resp, err := http.Post(fs.URL, "application/json", body)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: status %d, want 413", name, resp.StatusCode)
		}
	}
	if calls.Load() != 0 {
		t.Error("upstream was called for an oversized body")
	}
}

func TestExactLimitPasses(t *testing.T) {
	fs, got, _ := front(t, []byte("ok"))
	resp, err := http.Post(fs.URL, "application/json", bytes.NewReader(make([]byte, maxBody)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(got.body) != maxBody {
		t.Errorf("status %d, body %d bytes", resp.StatusCode, len(got.body))
	}
}

func TestGetWithoutBody(t *testing.T) {
	fs, got, _ := front(t, []byte("hello"))
	resp, err := http.Get(fs.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "hello" {
		t.Errorf("status %d body %q", resp.StatusCode, b)
	}
	if got.method != "GET" || len(got.body) != 0 || len(got.te) != 0 || got.cl != 0 {
		t.Errorf("upstream saw %+v", got)
	}
}

func TestLargeResponseComplete(t *testing.T) {
	big := []byte(strings.Repeat("0123456789abcdef", 4096)) // 64 KiB
	fs, _, _ := front(t, big)
	resp, err := http.Post(fs.URL, "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !bytes.Equal(b, big) {
		t.Errorf("got %d bytes, err %v; want %d", len(b), err, len(big))
	}
}

func TestUpstreamDown(t *testing.T) {
	up := httptest.NewServer(http.NotFoundHandler())
	u, _ := url.Parse(up.URL)
	up.Close()
	fs := httptest.NewServer(newHandler(u, maxBody))
	defer fs.Close()
	resp, err := http.Post(fs.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d, want 502", resp.StatusCode)
	}
	if strings.Contains(string(b), u.Host) {
		t.Errorf("502 body leaks upstream address: %q", b)
	}
}

func TestParseUpstream(t *testing.T) {
	for _, bad := range []string{"", "mcp-oidc:4180", "ftp://x", "http://"} {
		if _, err := parseUpstream(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := parseUpstream("http://mcp-oidc:4180"); err != nil {
		t.Error(err)
	}
}

func TestHealthcheck(t *testing.T) {
	fs := httptest.NewServer(http.NotFoundHandler())
	u, _ := url.Parse(fs.URL)
	if healthcheck(":"+u.Port()) != 0 {
		t.Error("listening port should pass")
	}
	fs.Close()
	if healthcheck(":"+u.Port()) != 1 {
		t.Error("closed port should fail")
	}
	if healthcheck("nonsense") != 1 {
		t.Error("bad address should fail")
	}
}

// A slow upstream answer (a cold workspace start) must not be cut by the
// front's ReadTimeout, which is only meant for reading the request.
func TestSlowUpstreamOutlivesReadTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(600 * time.Millisecond)
		w.Write([]byte("late answer"))
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	fs := httptest.NewUnstartedServer(newHandler(u, maxBody))
	fs.Config.ReadTimeout = 200 * time.Millisecond
	fs.Start()
	defer fs.Close()
	resp, err := http.Post(fs.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(b) != "late answer" {
		t.Fatalf("status %d body %q err %v", resp.StatusCode, b, err)
	}
}

// A stream that keeps making progress runs longer than the idle write
// deadline; no fixed WriteTimeout cuts it.
func TestStreamLongerThanWriteIdle(t *testing.T) {
	old := writeIdle
	writeIdle = 300 * time.Millisecond
	defer func() { writeIdle = old }()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 8; i++ {
			fmt.Fprint(w, "data: x\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	fs := httptest.NewServer(newHandler(u, maxBody))
	defer fs.Close()
	resp, err := http.Get(fs.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || strings.Count(string(b), "data: x") != 8 {
		t.Fatalf("stream cut: %d bytes, err %v", len(b), err)
	}
}
