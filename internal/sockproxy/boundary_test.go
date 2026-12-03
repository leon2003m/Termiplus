package sockproxy

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"termiplus/internal/naming"
)

// Tests for the token gate, the narrow reads, healthz, imageID and the tar
// stream path. They use the fake daemon from proxy_test.go, with an optional
// override for the endpoints that file does not fake.

const allowedImage = "registry.local/ot-terminal@sha256:abc"

// setupWith is setup with an override handler in front of the fake daemon.
// The override returns true when it has answered the request itself.
func setupWith(t *testing.T, rules Rules, override func(w http.ResponseWriter, r *http.Request) bool) (*Proxy, *fakeDaemon, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDaemon{containers: map[string]fakeContainer{}, volumes: map[string]fakeVolume{}}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if override != nil {
			// Record what the override answers itself, so tests can see it.
			d.mu.Lock()
			d.reqs = append(d.reqs, daemonReq{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: r.Header.Clone()})
			d.mu.Unlock()
			if override(w, r) {
				return
			}
			d.mu.Lock()
			d.reqs = d.reqs[:len(d.reqs)-1] // the fake daemon records it again
			d.mu.Unlock()
		}
		d.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	term := naming.Container("u1", "default")
	d.add(fakeContainer{ID: termID, Name: term, Labels: managed})
	d.add(fakeContainer{ID: helperID, Name: naming.Archive("u1", "default"), Labels: managed})
	return New(rules, sock, "right-token"), d, term
}

func rawCall(p *Proxy, method, target string, hdr http.Header) int {
	req, _ := http.NewRequest(method, target, nil)
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := &recorder{h: http.Header{}}
	p.ServeHTTP(rec, req)
	return rec.code
}

type recorder struct {
	h    http.Header
	code int
}

func (r *recorder) Header() http.Header         { return r.h }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(c int)           { r.code = c }

func TestProxyTokenChecks(t *testing.T) {
	p, d, term := setup(t, testRules)
	targets := []struct{ method, path string }{
		{http.MethodGet, "/_ping"},
		{http.MethodGet, "/containers/json"},
		{http.MethodPost, "/containers/" + term + "/start"},
		{http.MethodGet, "/termiplus/stats"},
		{http.MethodGet, "/healthz?x=1"}, // a query: not the liveness path
	}
	headers := map[string]http.Header{
		"missing":   {},
		"wrong":     {"X-Proxy-Token": {"wrong-token"}},
		"prefix":    {"X-Proxy-Token": {"right-toke"}},
		"longer":    {"X-Proxy-Token": {"right-token-x"}},
		"empty":     {"X-Proxy-Token": {""}},
		"duplicate": {"X-Proxy-Token": {"right-token", "right-token"}},
		"dup-wrong": {"X-Proxy-Token": {"right-token", "wrong"}},
	}
	for _, tg := range targets {
		for name, h := range headers {
			d.reset()
			if got := rawCall(p, tg.method, tg.path, h); got != http.StatusUnauthorized {
				t.Errorf("%s %s with %s token: got %d, want 401", tg.method, tg.path, name, got)
			}
			if n := len(d.requests()); n != 0 {
				t.Errorf("%s %s with %s token reached the daemon (%d requests)", tg.method, tg.path, name, n)
			}
		}
	}
	// Header name is case-insensitive, one right token passes.
	if got := rawCall(p, http.MethodGet, "/_ping", http.Header{"x-proxy-token": {"right-token"}}); got != http.StatusNoContent {
		t.Errorf("right token: got %d", got)
	}
}

func TestProxyUpgradeDenied(t *testing.T) {
	p, d, term := setup(t, testRules)
	for _, tg := range []struct{ method, path string }{
		{http.MethodGet, "/_ping"},
		{http.MethodPost, "/containers/" + term + "/start"},
		{http.MethodGet, "/termiplus/stats"},
	} {
		d.reset()
		rec := call(p, tg.method, tg.path, nil, http.Header{"Upgrade": {"tcp"}, "Connection": {"Upgrade"}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with Upgrade: got %d, want 403", tg.method, tg.path, rec.Code)
		}
		if n := len(d.requests()); n != 0 {
			t.Errorf("%s %s with Upgrade reached the daemon", tg.method, tg.path)
		}
	}
}

func TestProxyStats(t *testing.T) {
	p, _, _ := setup(t, testRules)
	if got := rawCall(p, http.MethodGet, "/termiplus/stats", nil); got != http.StatusUnauthorized {
		t.Fatalf("stats without token: got %d", got)
	}
	call(p, http.MethodGet, "/info", nil, nil) // one denial
	rec := call(p, http.MethodGet, "/termiplus/stats", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats: got %d", rec.Code)
	}
	var s Stats
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Denied < 1 {
		t.Errorf("denied counter not counted: %+v", s)
	}
	for _, target := range []string{"/termiplus/stats?x=1", "/termiplus/stats/", "/termiplus/stats/x"} {
		if rec := call(p, http.MethodGet, target, nil, nil); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s: got %d, want 403", target, rec.Code)
		}
	}
	if rec := call(p, http.MethodPost, "/termiplus/stats", nil, nil); rec.Code != http.StatusForbidden {
		t.Errorf("POST stats: got %d, want 403", rec.Code)
	}
}

func TestProxyVolumeReadsAndDeletes(t *testing.T) {
	vol := naming.Volume("u1", "default")
	badNames := []string{"other", "ot-home-", "ot-home-ZZ", strings.ToUpper(vol), vol + "_x", vol + "-UP", naming.Container("u1", "default"), "ot-a-" + vol[len(naming.VolumePrefix):]}

	t.Run("get", func(t *testing.T) {
		p, d, _ := setup(t, testRules)
		d.volumes[vol] = fakeVolume{Driver: "local", Labels: managed}
		if rec := call(p, http.MethodGet, "/volumes/"+vol, nil, nil); rec.Code != http.StatusOK {
			t.Errorf("valid volume get: got %d", rec.Code)
		}
		d.reset()
		for _, n := range badNames {
			if rec := call(p, http.MethodGet, "/volumes/"+n, nil, nil); rec.Code != http.StatusForbidden {
				t.Errorf("GET volume %q: got %d, want 403", n, rec.Code)
			}
		}
		for _, q := range []string{"?x=1", "?filters=%7B%7D", "?"} {
			want := http.StatusForbidden
			if q == "?" {
				want = http.StatusOK
			}
			if rec := call(p, http.MethodGet, "/volumes/"+vol+q, nil, nil); rec.Code != want {
				t.Errorf("GET volume%s: got %d, want %d", q, rec.Code, want)
			}
		}
		for _, r := range d.requests() {
			if r.RawQuery != "" {
				t.Errorf("query reached the daemon: %s?%s", r.Path, r.RawQuery)
			}
		}
	})

	t.Run("delete denied by default", func(t *testing.T) {
		p, d, _ := setup(t, testRules)
		d.reset()
		if rec := call(p, http.MethodDelete, "/volumes/"+vol, nil, nil); rec.Code != http.StatusForbidden {
			t.Errorf("DELETE with AllowHomeRemove=false: got %d, want 403", rec.Code)
		}
		if n := len(d.requests()); n != 0 {
			t.Errorf("daemon received %d requests", n)
		}
	})

	t.Run("delete when enabled", func(t *testing.T) {
		r := testRules
		r.AllowHomeRemove = true
		p, d, _ := setup(t, r)
		d.reset()
		for _, n := range badNames {
			if rec := call(p, http.MethodDelete, "/volumes/"+n, nil, nil); rec.Code != http.StatusForbidden {
				t.Errorf("DELETE volume %q: got %d, want 403", n, rec.Code)
			}
		}
		for _, q := range []string{"?force=1", "?force=true", "?x=1"} {
			if rec := call(p, http.MethodDelete, "/volumes/"+vol+q, nil, nil); rec.Code != http.StatusForbidden {
				t.Errorf("DELETE volume%s: got %d, want 403", q, rec.Code)
			}
		}
		if n := len(d.requests()); n != 0 {
			t.Errorf("denied deletes reached the daemon: %v", d.requests())
		}
		if rec := call(p, http.MethodDelete, "/volumes/"+vol, nil, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("valid delete: got %d", rec.Code)
		}
		reqs := d.requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodDelete || reqs[0].Path != "/volumes/"+vol || reqs[0].RawQuery != "" {
			t.Errorf("daemon got %+v", reqs)
		}
	})
}

func imageHandler(status int, body string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/images/") {
			return false
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return true
	}
}

func TestProxyImageInspectOnlyAllowedImages(t *testing.T) {
	rules := testRules
	rules.ExtraImages = []string{"registry.local/extra:1"}
	const sha = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	full, _ := json.Marshal(map[string]any{
		"Id":              sha,
		"RepoTags":        []string{"secret:tag"},
		"Config":          map[string]any{"Env": []string{"API_KEY=hunter2"}, "Labels": map[string]string{"k": "leak"}, "Cmd": []string{"x"}},
		"ContainerConfig": map[string]any{"Env": []string{"OLD=leak"}},
		"Labels":          map[string]string{"k": "leak"},
		"History":         []string{"RUN leak"},
	})
	p, d, _ := setupWith(t, rules, imageHandler(http.StatusOK, string(full)))

	for _, ref := range []string{allowedImage, "registry.local/extra:1"} {
		d.reset()
		rec := call(p, http.MethodGet, "/images/"+ref+"/json", nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("image %s: got %d", ref, rec.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got["Id"] != sha {
			t.Errorf("response must hold only Id, got %v", got)
		}
		for _, leak := range []string{"hunter2", "leak", "secret:tag", "Labels", "Env", "Config", "History"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Errorf("response leaks %q: %s", leak, rec.Body.String())
			}
		}
	}

	d.reset()
	for _, target := range []string{
		"/images/other:latest/json", "/images/" + allowedImage + "x/json", "/images//json", "/images/json",
		"/images/" + allowedImage + "/history", "/images/" + allowedImage + "/json?x=1", "/images/" + allowedImage + "/get",
		"/images/" + allowedImage + "/json/", "/images/" + allowedImage,
	} {
		if rec := call(p, http.MethodGet, target, nil, nil); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s: got %d, want 403", target, rec.Code)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodDelete, http.MethodPut} {
		if rec := call(p, m, "/images/"+allowedImage+"/json", nil, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s image json: got %d, want 403", m, rec.Code)
		}
	}
	if n := len(d.requests()); n != 0 {
		t.Errorf("denied image requests reached the daemon: %v", d.requests())
	}
}

func TestProxyImageIDDaemonAnswers(t *testing.T) {
	const sha = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := []struct {
		name   string
		status int
		body   string
		want   int
	}{
		{"not found", http.StatusNotFound, `{"message":"No such image: secret detail"}`, http.StatusNotFound},
		{"server error", http.StatusInternalServerError, `{"message":"boom"}`, http.StatusBadGateway},
		{"no content", http.StatusNoContent, ``, http.StatusBadGateway},
		{"not json", http.StatusOK, `not json`, http.StatusBadGateway},
		{"no id", http.StatusOK, `{"Config":{}}`, http.StatusBadGateway},
		{"empty id", http.StatusOK, `{"Id":""}`, http.StatusBadGateway},
		{"id without sha256", http.StatusOK, `{"Id":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`, http.StatusBadGateway},
		{"id short", http.StatusOK, `{"Id":"sha256:abc"}`, http.StatusBadGateway},
		{"id upper", http.StatusOK, `{"Id":"sha256:` + strings.Repeat("A", 64) + `"}`, http.StatusBadGateway},
		{"id long", http.StatusOK, `{"Id":"` + sha + `0"}`, http.StatusBadGateway},
		{"id newline", http.StatusOK, `{"Id":"` + sha + `\n"}`, http.StatusBadGateway},
		{"id wrong type", http.StatusOK, `{"Id":5}`, http.StatusBadGateway},
		{"good", http.StatusOK, `{"Id":"` + sha + `"}`, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, _, _ := setupWith(t, testRules, imageHandler(c.status, c.body))
			rec := call(p, http.MethodGet, "/images/"+allowedImage+"/json", nil, nil)
			if rec.Code != c.want {
				t.Fatalf("got %d (%s), want %d", rec.Code, rec.Body.String(), c.want)
			}
			if c.want != http.StatusOK && strings.Contains(rec.Body.String(), "secret detail") {
				t.Errorf("daemon detail leaked: %s", rec.Body.String())
			}
		})
	}
}

func TestProxyHealthz(t *testing.T) {
	t.Run("daemon 200", func(t *testing.T) {
		p, _, _ := setupWith(t, testRules, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/_ping" {
				_, _ = io.WriteString(w, "OK")
				return true
			}
			return false
		})
		if got := httpGet(p, "/healthz", nil); got != http.StatusOK {
			t.Errorf("got %d, want 200", got)
		}
	})
	t.Run("daemon non-200", func(t *testing.T) {
		p, _, _ := setupWith(t, testRules, func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		})
		if got := httpGet(p, "/healthz", nil); got != http.StatusServiceUnavailable {
			t.Errorf("got %d, want 503", got)
		}
	})
	t.Run("daemon unreachable", func(t *testing.T) {
		p := New(testRules, filepath.Join(t.TempDir(), "none.sock"), "right-token")
		if got := httpGet(p, "/healthz", nil); got != http.StatusServiceUnavailable {
			t.Errorf("got %d, want 503", got)
		}
	})
	t.Run("not the liveness path", func(t *testing.T) {
		p, d, _ := setup(t, testRules)
		d.reset()
		if got := httpGet(p, "/healthz?x=1", nil); got != http.StatusUnauthorized {
			t.Errorf("GET /healthz?x=1 without token: got %d, want 401", got)
		}
		if n := len(d.requests()); n != 0 {
			t.Errorf("daemon was asked %d times", n)
		}
		// With the token it is an unlisted endpoint.
		if rec := call(p, http.MethodGet, "/healthz?x=1", nil, nil); rec.Code != http.StatusForbidden {
			t.Errorf("healthz with query and token: got %d, want 403", rec.Code)
		}
		// Other methods and paths are not liveness either.
		for _, c := range []struct{ m, path string }{{http.MethodPost, "/healthz"}, {http.MethodGet, "/healthz/"}, {http.MethodHead, "/healthz"}} {
			req, _ := http.NewRequest(c.m, c.path, nil)
			rec := &recorder{h: http.Header{}}
			p.ServeHTTP(rec, req)
			if rec.code != http.StatusUnauthorized {
				t.Errorf("%s %s without token: got %d, want 401", c.m, c.path, rec.code)
			}
		}
	})
}

func httpGet(p *Proxy, target string, hdr http.Header) int {
	return rawCall(p, http.MethodGet, target, hdr)
}

type upload struct {
	mu sync.Mutex
	b  []byte
}

func (u *upload) set(b []byte) { u.mu.Lock(); u.b = b; u.mu.Unlock() }
func (u *upload) get() []byte  { u.mu.Lock(); defer u.mu.Unlock(); return u.b }

func archiveHandler(tarData []byte, got *upload) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/archive") {
			return false
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/x-tar")
			_, _ = w.Write(tarData)
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			got.set(b)
			w.WriteHeader(http.StatusOK)
		}
		return true
	}
}

func lastArchive(t *testing.T, d *fakeDaemon) daemonReq {
	t.Helper()
	reqs := d.requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if strings.HasSuffix(reqs[i].Path, "/archive") {
			return reqs[i]
		}
	}
	t.Fatal("no archive request reached the daemon")
	return daemonReq{}
}

func TestProxyArchiveStreaming(t *testing.T) {
	helper := naming.Archive("u1", "default")
	big := bytes.Repeat([]byte("0123456789abcdef"), 2<<20) // 32 MiB: above the 16 MiB cap of forward
	src := mkTar(t, reg("big.bin", string(big)))
	var up upload
	p, d, term := setupWith(t, testRules, archiveHandler(src.Bytes(), &up))
	home := "/home/user"

	t.Run("download is not capped", func(t *testing.T) {
		rec := call(p, http.MethodGet, "/containers/"+helper+"/archive?path="+home, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d", rec.Code)
		}
		if rec.Header().Get("Content-Type") != "application/x-tar" {
			t.Errorf("content type %q", rec.Header().Get("Content-Type"))
		}
		if rec.Body.Len() != src.Len() {
			t.Errorf("body %d bytes, want %d", rec.Body.Len(), src.Len())
		}
		last := lastArchive(t, d)
		if last.Path != "/containers/"+helperID+"/archive" || last.RawQuery != "path=%2Fhome%2Fuser" {
			t.Errorf("daemon got %s?%s", last.Path, last.RawQuery)
		}
	})

	t.Run("denied variants", func(t *testing.T) {
		d.reset()
		for _, c := range []struct{ m, target string }{
			{http.MethodGet, "/containers/" + term + "/archive?path=" + home},           // terminal, not helper
			{http.MethodGet, "/containers/" + helper + "/archive"},                      // no path
			{http.MethodGet, "/containers/" + helper + "/archive?path=/etc"},            // wrong path
			{http.MethodGet, "/containers/" + helper + "/archive?path=/home/user/.ssh"}, // below home
			{http.MethodGet, "/containers/" + helper + "/archive?path=" + home + "&path=/etc"},
			{http.MethodGet, "/containers/" + helper + "/archive?path=" + home + "&noOverwriteDirNonDir=1"},
			{http.MethodPut, "/containers/" + term + "/archive?path=" + home},
			{http.MethodPut, "/containers/" + helper + "/archive?path=/"},
			{http.MethodPost, "/containers/" + helper + "/archive?path=" + home},
			{http.MethodHead, "/containers/" + helper + "/archive?path=" + home},
		} {
			rec := call(p, c.m, c.target, strings.NewReader("x"), nil)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: got %d, want 403", c.m, c.target, rec.Code)
			}
		}
		for _, r := range d.requests() {
			if strings.HasSuffix(r.Path, "/archive") {
				t.Errorf("denied archive request reached the daemon: %s %s", r.Method, r.Path)
			}
		}
	})

	t.Run("upload is filtered", func(t *testing.T) {
		in := mkTar(t, entry{tar.Header{Name: "suid", Typeflag: tar.TypeReg, Mode: 0o4755}, "x"})
		rec := call(p, http.MethodPut, "/containers/"+helper+"/archive?path="+home, in, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
		}
		hs := readTar(t, up.get())
		if len(hs) != 1 || hs[0].Name != "suid" || hs[0].Mode&0o6000 != 0 {
			t.Errorf("daemon received %+v", hs)
		}
		if ct := lastArchive(t, d).Header.Get("Content-Type"); ct != "application/x-tar" {
			t.Errorf("content type %q", ct)
		}
	})

	t.Run("upload with bad entry never completes", func(t *testing.T) {
		up.set(nil)
		in := mkTar(t, reg("ok.txt", "fine"), reg("../escape", "bad"))
		rec := call(p, http.MethodPut, "/containers/"+helper+"/archive?path="+home, in, nil)
		if rec.Code == http.StatusOK || rec.Code == http.StatusNoContent {
			t.Fatalf("bad tar accepted: %d", rec.Code)
		}
		// The daemon may have seen the entries before the bad one, but
		// never the bad entry and never a complete archive.
		if bytes.Contains(up.get(), []byte("escape")) {
			t.Error("bad entry reached the daemon")
		}
	})
}

func TestForwardStreamDaemonUnreachable(t *testing.T) {
	p := New(testRules, filepath.Join(t.TempDir(), "none.sock"), "t")
	req, _ := http.NewRequest(http.MethodGet, "/x", nil)
	rec := &recorder{h: http.Header{}}
	if err := p.forwardStream(rec, req, http.MethodGet, "/containers/x/archive", nil, nil); err == nil {
		t.Error("expected an error for an unreachable daemon")
	}
}
