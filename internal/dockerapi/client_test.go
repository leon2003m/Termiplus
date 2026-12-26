package dockerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// rec is what the fake server saw for one request.
type rec struct {
	method, uri, path, query, ct, token string
	hasToken                            bool
	body                                []byte
}

// fake starts a loopback server that records the last request and answers
// with the given status and body.
func fake(t *testing.T, status int, resp string) (*Client, *rec) {
	t.Helper()
	r := &rec{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.method, r.uri = req.Method, req.RequestURI
		r.path, r.query = req.URL.Path, req.URL.RawQuery
		r.ct = req.Header.Get("Content-Type")
		_, r.hasToken = req.Header["X-Proxy-Token"]
		r.token = req.Header.Get("X-Proxy-Token")
		r.body, _ = io.ReadAll(req.Body)
		w.WriteHeader(status)
		io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "tok"), r
}

func bg() context.Context { return context.Background() }

func TestNewDefaults(t *testing.T) {
	c := New("http://x:1", "t")
	if c.Base != "http://x:1" || c.Token != "t" || c.HTTP == nil || c.HTTP.Timeout != 90*time.Second {
		t.Fatalf("bad client: %+v", c)
	}
}

func TestInspect(t *testing.T) {
	c, r := fake(t, 200, `{"Id":"abc","Name":"/n","Image":"sha256:i","State":{"Running":true,"Status":"running"},
"Config":{"Image":"img","Labels":{"a":"b"}},"HostConfig":{"NetworkMode":"net"},
"NetworkSettings":{"Networks":{"n1":{},"n2":{}}}}`)
	ct, err := c.Inspect(bg(), "box")
	if err != nil {
		t.Fatal(err)
	}
	if r.method != "GET" || r.path != "/containers/box/json" || r.query != "" {
		t.Fatalf("request: %+v", r)
	}
	if ct.ID != "abc" || ct.Image != "sha256:i" || !ct.State.Running || ct.Config.Labels["a"] != "b" ||
		ct.HostConfig.NetworkMode != "net" || len(ct.NetworkSettings.Networks) != 2 {
		t.Fatalf("decode: %+v", ct)
	}
}

func TestInspectErrors(t *testing.T) {
	c, _ := fake(t, 404, "")
	if _, err := c.Inspect(bg(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	c, _ = fake(t, 200, `{not json`)
	if _, err := c.Inspect(bg(), "x"); err == nil {
		t.Fatal("bad JSON must fail")
	}
}

func TestImageID(t *testing.T) {
	c, r := fake(t, 200, `{"Id":"sha256:abc"}`)
	id, err := c.ImageID(bg(), "repo/img:tag")
	if err != nil || id != "sha256:abc" {
		t.Fatalf("%q %v", id, err)
	}
	if r.method != "GET" || r.path != "/images/repo/img:tag/json" {
		t.Fatalf("request: %+v", r)
	}
	c, _ = fake(t, 404, "")
	if _, err := c.ImageID(bg(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestList(t *testing.T) {
	c, r := fake(t, 200, `[{"Id":"1","Names":["/a"],"State":"running","Labels":{"k":"v"}},{"Id":"2"}]`)
	items, err := c.List(bg())
	if err != nil {
		t.Fatal(err)
	}
	if r.method != "GET" || r.path != "/containers/json" || r.query != "all=1" {
		t.Fatalf("request: %+v", r)
	}
	if len(items) != 2 || items[0].Names[0] != "/a" || items[0].Labels["k"] != "v" || items[1].ID != "2" {
		t.Fatalf("decode: %+v", items)
	}
}

func TestCreateVolume(t *testing.T) {
	c, r := fake(t, 201, `{}`)
	if err := c.CreateVolume(bg(), "vol", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	if r.method != "POST" || r.path != "/volumes/create" || r.query != "" || r.ct != "application/json" {
		t.Fatalf("request: %+v", r)
	}
	var got struct {
		Name   string
		Labels map[string]string
	}
	if err := json.Unmarshal(r.body, &got); err != nil || got.Name != "vol" || got.Labels["a"] != "b" {
		t.Fatalf("body %s: %v", r.body, err)
	}
}

func TestInspectVolume(t *testing.T) {
	c, r := fake(t, 200, `{"Name":"v","Labels":{"x":"y"}}`)
	v, err := c.InspectVolume(bg(), "v")
	if err != nil || v.Name != "v" || v.Labels["x"] != "y" {
		t.Fatalf("%+v %v", v, err)
	}
	if r.method != "GET" || r.path != "/volumes/v" {
		t.Fatalf("request: %+v", r)
	}
	c, _ = fake(t, 404, "")
	if _, err := c.InspectVolume(bg(), "v"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestCreate(t *testing.T) {
	c, r := fake(t, 201, `{"Id":"x"}`)
	if err := c.Create(bg(), "my box", map[string]any{"Image": "img"}); err != nil {
		t.Fatal(err)
	}
	if r.method != "POST" || r.path != "/containers/create" || r.query != "name=my+box" || r.ct != "application/json" {
		t.Fatalf("request: %+v", r)
	}
	if string(r.body) != `{"Image":"img"}` {
		t.Fatalf("body %s", r.body)
	}
	// A spec that cannot be marshalled fails before any request is sent.
	if err := c.Create(bg(), "x", make(chan int)); err == nil {
		t.Fatal("unmarshalable spec must fail")
	}
}

func TestStartStop(t *testing.T) {
	c, r := fake(t, 204, "")
	if err := c.Start(bg(), "b"); err != nil {
		t.Fatal(err)
	}
	if r.method != "POST" || r.path != "/containers/b/start" || r.query != "" || r.ct != "" {
		t.Fatalf("start: %+v", r)
	}
	if err := c.Stop(bg(), "b", 7); err != nil {
		t.Fatal(err)
	}
	if r.method != "POST" || r.path != "/containers/b/stop" || r.query != "t=7" || r.ct != "" {
		t.Fatalf("stop: %+v", r)
	}
	// 304 means already started / stopped: not an error.
	c, _ = fake(t, 304, "")
	if c.Start(bg(), "b") != nil || c.Stop(bg(), "b", 1) != nil {
		t.Fatal("304 must be nil")
	}
	c, _ = fake(t, 404, "")
	if !errors.Is(c.Start(bg(), "b"), ErrNotFound) {
		t.Fatal("want ErrNotFound")
	}
}

func TestRemove(t *testing.T) {
	c, r := fake(t, 204, "")
	if err := c.Remove(bg(), "b"); err != nil {
		t.Fatal(err)
	}
	if r.method != "DELETE" || r.path != "/containers/b" || r.query != "force=1" {
		t.Fatalf("request: %+v", r)
	}
	// 404 is swallowed.
	c, _ = fake(t, 404, "")
	if err := c.Remove(bg(), "b"); err != nil {
		t.Fatalf("404 must be nil, got %v", err)
	}
	c, _ = fake(t, 500, "boom")
	if err := c.Remove(bg(), "b"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestRemoveVolume(t *testing.T) {
	c, r := fake(t, 204, "")
	if err := c.RemoveVolume(bg(), "v"); err != nil {
		t.Fatal(err)
	}
	if r.method != "DELETE" || r.path != "/volumes/v" || r.query != "" {
		t.Fatalf("request: %+v", r)
	}
	c, _ = fake(t, 404, "")
	if err := c.RemoveVolume(bg(), "v"); err != nil {
		t.Fatalf("404 must be nil, got %v", err)
	}
	c, _ = fake(t, 403, "no")
	if err := c.RemoveVolume(bg(), "v"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v", err)
	}
}

func TestProxyStats(t *testing.T) {
	c, r := fake(t, 200, `{"allowed":5,"denied":2,"failed":1}`)
	s, err := c.ProxyStats(bg())
	if err != nil || s != (ProxyStats{Allowed: 5, Denied: 2, Failed: 1}) {
		t.Fatalf("%+v %v", s, err)
	}
	if r.method != "GET" || r.path != "/termiplus/stats" {
		t.Fatalf("request: %+v", r)
	}
}

func TestTokenHeader(t *testing.T) {
	c, r := fake(t, 200, `{}`)
	if _, err := c.ProxyStats(bg()); err != nil || r.token != "tok" {
		t.Fatalf("token %q err %v", r.token, err)
	}
	c.Token = ""
	if _, err := c.ProxyStats(bg()); err != nil || r.hasToken {
		t.Fatalf("empty token must send no header (has=%v)", r.hasToken)
	}
	// Same for the archive path.
	c.Token = "tok2"
	rc, err := c.GetHomeArchive(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if r.token != "tok2" {
		t.Fatalf("archive token %q", r.token)
	}
	c.Token = ""
	rc, err = c.GetHomeArchive(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if r.hasToken {
		t.Fatal("archive: empty token must send no header")
	}
}

func TestContentTypeOnlyWithBody(t *testing.T) {
	c, r := fake(t, 200, `{}`)
	c.ProxyStats(bg())
	if r.ct != "" {
		t.Fatalf("GET has Content-Type %q", r.ct)
	}
	c.Create(bg(), "n", map[string]string{})
	if r.ct != "application/json" {
		t.Fatalf("POST body Content-Type %q", r.ct)
	}
	rc, _ := c.GetHomeArchive(bg(), "b")
	rc.Close()
	if r.ct != "" {
		t.Fatalf("archive GET has Content-Type %q", r.ct)
	}
	c.PutHomeArchive(bg(), "b", strings.NewReader("x"))
	if r.ct != "application/x-tar" {
		t.Fatalf("archive PUT Content-Type %q", r.ct)
	}
}

func TestStatusMapping(t *testing.T) {
	c, _ := fake(t, 403, " denied by policy \n")
	err := c.Start(bg(), "box")
	if !errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		t.Fatalf("403: %v", err)
	}
	if want := "docker POST /containers/box/start: 403 denied by policy"; err.Error() != want {
		t.Fatalf("text %q, want %q", err.Error(), want)
	}
	c, _ = fake(t, 500, "oops")
	err = c.Start(bg(), "box")
	var se *statusError
	if !errors.As(err, &se) || se.status != 500 || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		t.Fatalf("500: %v", err)
	}
	for _, code := range []int{300, 301, 400, 409, 502} {
		c, _ = fake(t, code, "x")
		err = c.Start(bg(), "box")
		if !errors.As(err, &se) || se.status != code || errors.Is(err, ErrForbidden) {
			t.Fatalf("%d: %v", code, err)
		}
	}
	// 304 with an out value stays nil and leaves out untouched.
	c, _ = fake(t, 304, "")
	if _, err := c.Inspect(bg(), "x"); err != nil {
		t.Fatalf("304: %v", err)
	}
}

func TestEmptyBodyWithOut(t *testing.T) {
	c, _ := fake(t, 200, "")
	ct, err := c.Inspect(bg(), "x")
	if err != nil || ct == nil || ct.ID != "" {
		t.Fatalf("%+v %v", ct, err)
	}
	items, err := func() ([]ListItem, error) {
		c, _ := fake(t, 204, "")
		return c.List(bg())
	}()
	if err != nil || items != nil {
		t.Fatalf("%v %v", items, err)
	}
}

func TestBodyLimit(t *testing.T) {
	// A JSON answer bigger than 8 MiB is cut and so cannot decode.
	big := `{"Id":"` + strings.Repeat("a", 9<<20) + `"}`
	c, _ := fake(t, 200, big)
	if _, err := c.Inspect(bg(), "x"); err == nil {
		t.Fatal("over-limit JSON must fail to decode")
	}
	// An error body over the limit is truncated to 8 MiB.
	c, _ = fake(t, 500, strings.Repeat("e", 9<<20))
	err := c.Start(bg(), "x")
	var se *statusError
	if !errors.As(err, &se) || len(se.body) != 8<<20 {
		t.Fatalf("err body len %d", len(se.body))
	}
	// Just under the limit still decodes.
	ok := `{"Id":"` + strings.Repeat("a", 1<<20) + `"}`
	c, _ = fake(t, 200, ok)
	ct, err := c.Inspect(bg(), "x")
	if err != nil || len(ct.ID) != 1<<20 {
		t.Fatalf("1MiB body: %v", err)
	}
}

func TestContextCancel(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c := New(srv.URL, "")

	ctx, cancel := context.WithCancel(bg())
	cancel()
	if _, err := c.ProxyStats(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	ctx, cancel = context.WithTimeout(bg(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.ProxyStats(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	ctx, cancel = context.WithTimeout(bg(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.GetHomeArchive(ctx, "b"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("archive timeout: %v", err)
	}
	// The client's own timeout applies to normal calls.
	c.HTTP.Timeout = 50 * time.Millisecond
	if _, err := c.ProxyStats(bg()); err == nil {
		t.Fatal("client timeout must fail")
	}
}

func TestConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	c := New(base, "")
	if _, err := c.ProxyStats(bg()); err == nil {
		t.Fatal("want error")
	}
	if _, err := c.GetHomeArchive(bg(), "b"); err == nil {
		t.Fatal("want archive error")
	}
	// A base that is not a URL fails at request build time.
	c = New("http://bad host", "")
	if _, err := c.ProxyStats(bg()); err == nil {
		t.Fatal("want error")
	}
	if _, err := c.GetHomeArchive(bg(), "b"); err == nil {
		t.Fatal("want archive error")
	}
}

// Create passes the name as a query value, so hostile text stays in the query.
func TestCreateNameEscaped(t *testing.T) {
	c, r := fake(t, 201, "")
	for _, name := range []string{"../x", "a/b", "a?b=c", "a#b", "a%2fb", "a b", "a&force=1"} {
		if err := c.Create(bg(), name, map[string]string{}); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if r.path != "/containers/create" {
			t.Fatalf("%q changed path to %q", name, r.path)
		}
		vals := mustQuery(t, r.query)
		if len(vals) != 1 || vals.Get("name") != name {
			t.Fatalf("%q: query %q", name, r.query)
		}
	}
}

// A hostile name stays one path segment: "/", "?", "#" and "%" are escaped,
// so the request cannot reach another endpoint or add a query.
func TestPathNamesAreEscaped(t *testing.T) {
	c, r := fake(t, 200, `{}`)
	for _, call := range []struct {
		do       func(string) error
		name     string
		wantPath string // decoded path the proxy sees
	}{
		{func(n string) error { _, err := c.Inspect(bg(), n); return err }, "../volumes/v", "/containers/../volumes/v/json"},
		{func(n string) error { _, err := c.Inspect(bg(), n); return err }, "x?all=1", "/containers/x?all=1/json"},
		{func(n string) error { return c.Start(bg(), n) }, "x#frag", "/containers/x#frag/start"},
		{func(n string) error { return c.Stop(bg(), n, 1) }, "x/y", "/containers/x/y/stop"},
		{func(n string) error { return c.Remove(bg(), n) }, "x/y", "/containers/x/y"},
		{func(n string) error { _, err := c.InspectVolume(bg(), n); return err }, "a b", "/volumes/a b"},
		{func(n string) error { return c.RemoveVolume(bg(), n) }, "%2e%2e/containers/x", "/volumes/%2e%2e/containers/x"},
	} {
		*r = rec{}
		if err := call.do(call.name); err != nil {
			t.Fatalf("%q: %v", call.name, err)
		}
		if r.path != call.wantPath {
			t.Fatalf("%q: path %q, want %q", call.name, r.path, call.wantPath)
		}
		// Nothing from the name may leak into the query.
		if strings.Contains(r.query, "all=") || strings.Contains(r.query, "frag") {
			t.Fatalf("%q: query %q", call.name, r.query)
		}
	}
}

// An empty name, "." or ".." would make a "//" or a dot segment; the client
// refuses it before it sends anything.
func TestDotAndEmptyNamesRefused(t *testing.T) {
	c, r := fake(t, 200, `{}`)
	for _, n := range []string{"", ".", ".."} {
		*r = rec{}
		if _, err := c.Inspect(bg(), n); err == nil || !strings.Contains(err.Error(), "invalid request path") {
			t.Fatalf("Inspect(%q) err = %v", n, err)
		}
		if err := c.RemoveVolume(bg(), n); err == nil {
			t.Fatalf("RemoveVolume(%q) accepted", n)
		}
		if _, err := c.GetHomeArchive(bg(), n); err == nil {
			t.Fatalf("GetHomeArchive(%q) accepted", n)
		}
		if r.method != "" {
			t.Fatalf("%q: a request was sent: %s %s", n, r.method, r.uri)
		}
	}
}

// A space cannot be sent raw: the request is escaped by net/http, so it stays
// in one path segment.
func TestPathSpaceIsEscapedByTransport(t *testing.T) {
	c, r := fake(t, 200, `{}`)
	if _, err := c.Inspect(bg(), "a b"); err != nil {
		t.Fatal(err)
	}
	if r.path != "/containers/a b/json" || r.uri != "/containers/a%20b/json" {
		t.Fatalf("path %q uri %q", r.path, r.uri)
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	req := httptest.NewRequest("GET", "/?"+raw, nil)
	return req.URL.Query()
}

func TestGetHomeArchive(t *testing.T) {
	c, r := fake(t, 200, "TARDATA")
	rc, err := c.GetHomeArchive(bg(), "helper")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if string(data) != "TARDATA" {
		t.Fatalf("data %q", data)
	}
	if r.method != "GET" || r.path != "/containers/helper/archive" || r.query != "path=%2Fhome%2Fuser" {
		t.Fatalf("request: %+v", r)
	}
}

// The archive response is streamed, not buffered: the caller reads the first
// bytes while the server is still holding the rest back.
func TestGetHomeArchiveStreams(t *testing.T) {
	gotFirst := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		select {
		case <-gotFirst:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "second")
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	rc, err := c.GetHomeArchive(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(rc, buf); err != nil || string(buf) != "first" {
		t.Fatalf("%q %v", buf, err)
	}
	close(gotFirst)
	rest, _ := io.ReadAll(rc)
	if string(rest) != "second" {
		t.Fatalf("rest %q", rest)
	}
}

func TestPutHomeArchive(t *testing.T) {
	c, r := fake(t, 200, "")
	payload := bytes.Repeat([]byte("t"), 1<<20)
	if err := c.PutHomeArchive(bg(), "helper", bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	if r.method != "PUT" || r.path != "/containers/helper/archive" || r.query != "path=%2Fhome%2Fuser" {
		t.Fatalf("request: %+v", r)
	}
	if !bytes.Equal(r.body, payload) {
		t.Fatalf("body len %d", len(r.body))
	}
}

// The upload body is read from the caller's reader as the request goes out.
func TestPutHomeArchiveStreamsBody(t *testing.T) {
	c, _ := fake(t, 200, "")
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- c.PutHomeArchive(bg(), "b", pr) }()
	pw.Write([]byte("chunk1"))
	pw.Write([]byte("chunk2"))
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestArchiveErrors(t *testing.T) {
	c, _ := fake(t, 404, "")
	if _, err := c.GetHomeArchive(bg(), "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get 404: %v", err)
	}
	if err := c.PutHomeArchive(bg(), "b", strings.NewReader("x")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("put 404: %v", err)
	}
	c, _ = fake(t, 500, " broken \n")
	_, err := c.GetHomeArchive(bg(), "b")
	if err == nil || err.Error() != "docker GET archive: 500 broken" {
		t.Fatalf("get 500: %v", err)
	}
	err = c.PutHomeArchive(bg(), "b", strings.NewReader("x"))
	if err == nil || err.Error() != "docker PUT archive: 500 broken" {
		t.Fatalf("put 500: %v", err)
	}
	// Archive errors are plain errors: a 403 does not match ErrForbidden.
	c, _ = fake(t, 403, "no")
	_, err = c.GetHomeArchive(bg(), "b")
	if err == nil || errors.Is(err, ErrForbidden) {
		t.Fatalf("get 403: %v (finding: archive 403 is not ErrForbidden)", err)
	}
	// The error body read is capped at 4 KiB.
	c, _ = fake(t, 500, strings.Repeat("e", 100<<10))
	_, err = c.GetHomeArchive(bg(), "b")
	if err == nil || len(err.Error()) > 4<<10+64 {
		t.Fatalf("error text too long: %d", len(err.Error()))
	}
}

// With a custom transport the archive request uses it (and no 90s timeout).
func TestArchiveUsesClientTransport(t *testing.T) {
	c, _ := fake(t, 200, "x")
	used := false
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(r)
	})}
	rc, err := c.GetHomeArchive(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if !used {
		t.Fatal("custom transport not used")
	}
	// A nil HTTP client falls back to the package client.
	c.HTTP = nil
	rc, err = c.GetHomeArchive(bg(), "b")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRemoveWaitsForSlowKill(t *testing.T) {
	old := removePause
	removePause = time.Millisecond
	t.Cleanup(func() { removePause = old })
	const slow = `{"message":"could not kill container: tried to kill container, but did not receive an exit event"}`
	for _, tc := range []struct {
		name      string
		slow      int // answers with the slow-kill error before the last one
		status    int
		body      string
		wantCalls int
		wantErr   bool
	}{
		{"second try works", 1, 204, "", 2, false},
		{"gone after the kill", 2, 404, "", 3, false},
		{"gives up", 99, 204, "", removeTries, true},
		{"other error", 0, 500, `{"message":"disk full"}`, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if calls <= tc.slow {
					w.WriteHeader(500)
					io.WriteString(w, slow)
					return
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			err := New(srv.URL, "").Remove(bg(), "x")
			if (err != nil) != tc.wantErr || calls != tc.wantCalls {
				t.Fatalf("err %v after %d calls", err, calls)
			}
		})
	}
	// A cancelled caller does not wait for the next try.
	removePause = time.Hour
	c, _ := fake(t, 500, slow)
	ctx, cancel := context.WithTimeout(bg(), 50*time.Millisecond)
	defer cancel()
	if err := c.Remove(ctx, "x"); err == nil {
		t.Fatal("no error")
	}
}

func TestHomeQuotaRefusal(t *testing.T) {
	const refusal = `{"message":"termiplus-sockproxy: home volume \"ot-home-x\" does not carry the configured quota 20G"}`
	for _, tc := range []struct {
		name             string
		status           int
		body             string
		quota, forbidden bool
	}{
		{"quota", 403, refusal, true, true},
		{"other refusal", 403, `{"message":"termiplus-sockproxy: image not allowed"}`, false, true},
		{"not from the allowlist", 500, refusal, false, false},
	} {
		c, _ := fake(t, tc.status, tc.body)
		err := c.Create(bg(), "x", map[string]any{})
		if errors.Is(err, ErrHomeQuota) != tc.quota || errors.Is(err, ErrForbidden) != tc.forbidden {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
