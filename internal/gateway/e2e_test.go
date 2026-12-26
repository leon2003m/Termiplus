package gateway

// End-to-end test of the full chain without Docker:
//   test client -> gateway -> sockproxy (real) -> fake dockerd (unix socket)
//                         \-> fake Open Terminal instances (one per container)

import (
	"archive/tar"
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
	"termiplus/internal/sockproxy"
)

const (
	testAPIKey    = "owui-to-gateway-key-0123456789abcdef"
	testKeySecret = "per-container-key-secret-0123456789ab"
	testImage     = "registry.local/ot-terminal@sha256:test"
)

// --- fake Open Terminal -------------------------------------------------------

func fakeTerminal(t *testing.T, apiKey string) *httptest.Server {
	mux := http.NewServeMux()
	auth := func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+apiKey }
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/files/cwd", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"user": r.Header.Get("X-User-Id"), "key": apiKey[:8]})
	})
	// /hold is a transfer that stays open until /release, the client's exit or
	// a limit, so a test that stops the container meanwhile cannot hang.
	release := make(chan struct{}, 8)
	mux.HandleFunc("/hold", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "start\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, "end\n")
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	mux.HandleFunc("/release", func(http.ResponseWriter, *http.Request) { release <- struct{}{} })
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		for _, v := range r.URL.Query()["to"] {
			w.Header().Add("Location", strings.ReplaceAll(v, "TERMINAL", r.Host))
		}
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/headers", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"uri": r.RequestURI, "header": r.Header})
	})
	mux.HandleFunc("/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"openapi":"3.1.0","paths":{"/desktop/manage":{"post":{}}}}`)
	})
	mux.HandleFunc("/system", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"old"`)
		_, _ = io.WriteString(w, `{"prompt":"base prompt","kept":12345678901234567}`)
	})
	wsHandler := func(w http.ResponseWriter, r *http.Request) {
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintf(brw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", acceptKey(r.Header.Get("Sec-WebSocket-Key")))
		brw.Flush()
		p, err := readClientTextFrame(brw.Reader, 4096)
		if err != nil {
			return
		}
		recordTerminalFrame(p)
		var msg map[string]string
		_ = json.Unmarshal(p, &msg)
		if msg["token"] != apiKey || r.Header.Get("X-User-Id") == "" {
			writeClose(conn, 4001, "Invalid API key")
			return
		}
		// echo frames back unmasked, prefixed with the user id
		for {
			data, err := readAnyClientFrame(brw.Reader)
			if err != nil {
				return
			}
			out := []byte(r.Header.Get("X-User-Id") + ":" + string(data))
			conn.Write(append([]byte{0x82, byte(len(out))}, out...))
		}
	}
	for _, path := range []string{"/api/terminals/", "/desktop/stream", "/desktop/audio", "/events", "/execute", "/execute/proc/status"} {
		mux.HandleFunc(path, wsHandler)
	}

	return httptest.NewServer(recordTerminal(mux))
}

// terminalSeen holds every request line, header block and first WebSocket
// frame any fake terminal received, so a test can check what crossed the
// gateway.
var terminalSeen struct {
	mu    sync.Mutex
	dumps []string
}

func recordTerminal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		fmt.Fprintf(&b, "%s %s\n", r.Method, r.URL.RequestURI())
		_ = r.Header.Write(&b)
		terminalSeen.mu.Lock()
		terminalSeen.dumps = append(terminalSeen.dumps, b.String())
		terminalSeen.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func recordTerminalFrame(p []byte) {
	terminalSeen.mu.Lock()
	terminalSeen.dumps = append(terminalSeen.dumps, "frame "+string(p))
	terminalSeen.mu.Unlock()
}

func readAnyClientFrame(r io.Reader) ([]byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := int(h[1] & 0x7f)
	var mask [4]byte
	if _, err := io.ReadFull(r, mask[:]); err != nil {
		return nil, err
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	for i := range b {
		b[i] ^= mask[i%4]
	}
	return b, nil
}

// --- fake dockerd -------------------------------------------------------------

type fakeDocker struct {
	t        *testing.T
	mu       sync.Mutex
	ctrs     map[string]*fakeCtr          // by name
	volumes  map[string]map[string]string // name -> labels
	volOpts  map[string]map[string]string // volume -> driver options
	creates  int
	starts   int           // container start requests received
	gate     chan struct{} // when set, a start request blocks until it is closed
	inStart  chan struct{} // when set, receives one value per blocked start request
	stops    int           // container stop requests received
	addrs    map[string]string
	seen     []string                     // raw create bodies received from the proxy
	image    string                       // ID testImage currently points to; "" = no such image
	files    map[string]map[string]string // volume -> path below the home -> content
	tarPuts  []string                     // entry names of extracted tars, as received
	fail     map[string]int               // "METHOD /path" (container by name) -> requests to answer with failCode
	failCode int                          // 0 means 500

	reqLog    []string                 // every request as in fail's keys, in order
	rawTar    map[string][]byte        // volume -> the exact answer to an archive GET
	abortTar  bool                     // break the connection after rawTar
	failPut   bool                     // an archive PUT fails after its first file
	onArchive func(method, vol string) // called at the start of an archive call, with mu held
	volAge    time.Duration            // how long before now volumes were created
}

// mountedVolume returns the volume a fake container mounts, or "".
func (c *fakeCtr) mountedVolume() string {
	hc, _ := c.body["HostConfig"].(map[string]any)
	ms, _ := hc["Mounts"].([]any)
	if len(ms) != 1 {
		return ""
	}
	src, _ := ms[0].(map[string]any)["Source"].(string)
	return src
}

// archive serves GET/PUT /containers/<c>/archive?path=/home/user.
func (d *fakeDocker) archive(w http.ResponseWriter, r *http.Request, c *fakeCtr) {
	vol := c.mountedVolume()
	if vol == "" || r.URL.Query().Get("path") != naming.HomeDir {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if d.files[vol] == nil {
		d.files[vol] = map[string]string{}
	}
	if d.onArchive != nil {
		d.onArchive(r.Method, vol)
	}
	if raw, ok := d.rawTar[vol]; ok && r.Method == http.MethodGet {
		_, _ = w.Write(raw)
		if d.abortTar {
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		return
	}
	if r.Method == http.MethodGet {
		tw := tar.NewWriter(w)
		_ = tw.WriteHeader(&tar.Header{Name: "user/", Typeflag: tar.TypeDir, Mode: 0o755})
		names := make([]string, 0, len(d.files[vol]))
		for n := range d.files[vol] {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			_ = tw.WriteHeader(&tar.Header{Name: "user/" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(d.files[vol][n]))})
			_, _ = io.WriteString(tw, d.files[vol][n])
		}
		_ = tw.Close()
		return
	}
	tr := tar.NewReader(r.Body)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.tarPuts = append(d.tarPuts, h.Name)
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			d.files[vol][h.Name] = string(b)
			if d.failPut {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"no space left on device"}`)
				return
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}

type fakeCtr struct {
	id      string
	name    string
	body    map[string]any
	image   string // image ID at create time
	running bool
	started string // State.StartedAt, RFC 3339
	srv     *httptest.Server
	// extraNets are networks attached after create (docker network connect).
	extraNets []string
}

// networks is what inspect reports in NetworkSettings.Networks.
func (c *fakeCtr) networks() map[string]any {
	out := map[string]any{}
	if hc, ok := c.body["HostConfig"].(map[string]any); ok {
		if nm, _ := hc["NetworkMode"].(string); nm != "" {
			out[nm] = map[string]any{}
		}
	}
	for _, n := range c.extraNets {
		out[n] = map[string]any{}
	}
	return out
}

func (d *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if d.gate != nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start") {
		d.inStart <- struct{}{}
		<-d.gate // read-only after test setup; waits without holding d.mu
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	p := r.URL.Path
	k := r.Method + " " + p
	if rest, ok := strings.CutPrefix(p, "/containers/"); ok { // the proxy sends IDs; key by name
		id, tail, _ := strings.Cut(rest, "/")
		if c := d.find(id); c != nil {
			k = r.Method + " /containers/" + c.name + strings.TrimSuffix("/"+tail, "/")
		}
	}
	d.reqLog = append(d.reqLog, k)
	if d.fail[k] > 0 {
		d.fail[k]--
		code := d.failCode
		if code == 0 {
			code = http.StatusInternalServerError
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"message":"injected failure"}`)
		return
	}
	switch {
	case p == "/volumes/create":
		var v map[string]any
		_ = json.NewDecoder(r.Body).Decode(&v)
		labels := map[string]string{}
		if l, ok := v["Labels"].(map[string]any); ok {
			for k, val := range l {
				labels[k], _ = val.(string)
			}
		}
		// Like Docker: creating an existing volume changes nothing.
		name := v["Name"].(string)
		if _, exists := d.volumes[name]; !exists {
			opts := map[string]string{}
			if o, ok := v["DriverOpts"].(map[string]any); ok {
				for k, val := range o {
					opts[k], _ = val.(string)
				}
			}
			d.volumes[name], d.volOpts[name] = labels, opts
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "{}")
	case strings.HasPrefix(p, "/volumes/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(p, "/volumes/")
		if _, ok := d.volumes[name]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		for _, c := range d.ctrs {
			if c.mountedVolume() == name {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"message":"volume is in use"}`)
				return
			}
		}
		delete(d.volumes, name)
		delete(d.files, name)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		labels, ok := d.volumes[name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such volume"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Name": name, "Driver": "local", "CreatedAt": time.Now().Add(-d.volAge).Format(time.RFC3339), "Labels": labels, "Options": d.volOpts[name]})
	case p == "/containers/create" && d.image == "":
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No such image"}`)
	case p == "/containers/create":
		raw, _ := io.ReadAll(r.Body)
		d.seen = append(d.seen, string(raw))
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		name := r.URL.Query().Get("name")
		d.creates++
		id := fmt.Sprintf("%064x", d.creates)
		d.ctrs[name] = &fakeCtr{id: id, name: name, body: b, image: d.image}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"Id":%q}`, id)
	case p == "/containers/json":
		var out []map[string]any
		for _, c := range d.ctrs {
			st := "exited"
			if c.running {
				st = "running"
			}
			out = append(out, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "State": st, "Labels": c.body["Labels"]})
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/json"):
		if d.image == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such image"}`)
			return
		}
		// Everything but Id must be stripped by the proxy.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id": d.image, "RepoTags": []string{testImage},
			"Config": map[string]any{"Env": []string{"BUILD_SECRET=leak"}},
		})
	case strings.HasPrefix(p, "/containers/"):
		parts := strings.Split(strings.TrimPrefix(p, "/containers/"), "/")
		c := d.find(parts[0])
		if c == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such container"}`)
			return
		}
		switch {
		case len(parts) == 2 && parts[1] == "json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": c.id, "Name": "/" + c.name, "Image": c.image,
				"State":           map[string]any{"Running": c.running, "StartedAt": c.started},
				"Config":          map[string]any{"Image": c.body["Image"], "Labels": c.body["Labels"]},
				"HostConfig":      c.body["HostConfig"],
				"NetworkSettings": map[string]any{"Networks": c.networks()},
			})
		case len(parts) == 2 && parts[1] == "archive":
			d.archive(w, r, c)
		case len(parts) == 2 && parts[1] == "start":
			d.starts++
			if !c.running {
				key := strings.TrimPrefix(c.body["Env"].([]any)[0].(string), "OPEN_TERMINAL_API_KEY=")
				c.srv = fakeTerminal(d.t, key)
				d.addrs[c.name] = strings.TrimPrefix(c.srv.URL, "http://")
				c.running = true
				c.started = time.Now().UTC().Format(time.RFC3339Nano)
			}
			w.WriteHeader(http.StatusNoContent)
		case len(parts) == 2 && parts[1] == "stop":
			d.stops++
			if c.running {
				c.srv.Close()
				c.running = false
			}
			if hc, _ := c.body["HostConfig"].(map[string]any); hc["AutoRemove"] == true {
				delete(d.ctrs, c.name)
			}
			w.WriteHeader(http.StatusNoContent)
		case len(parts) == 1 && r.Method == http.MethodDelete:
			if c.running {
				c.srv.Close()
			}
			delete(d.ctrs, c.name)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	default:
		d.t.Errorf("fake dockerd got unexpected %s %s", r.Method, p)
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func (d *fakeDocker) find(ref string) *fakeCtr {
	if c, ok := d.ctrs[ref]; ok {
		return c
	}
	for _, c := range d.ctrs {
		if c.id == ref {
			return c
		}
	}
	return nil
}

// --- harness ------------------------------------------------------------------

type harness struct {
	gw     *httptest.Server
	g      *Gateway
	docker *fakeDocker
	proxy  *httptest.Server
}

// harnessOpts lets a test tweak the socket-proxy rules and gateway config
// before they are constructed (e.g. to enable the DNS forwarder).
type harnessOpts struct {
	rules   func(*sockproxy.Rules)
	gateway func(*Config)
}

func newHarness(t *testing.T, opts ...func(*harnessOpts)) *harness {
	var o harnessOpts
	for _, fn := range opts {
		fn(&o)
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDocker{t: t, image: imageV1, ctrs: map[string]*fakeCtr{}, volumes: map[string]map[string]string{}, volOpts: map[string]map[string]string{}, addrs: map[string]string{}, files: map[string]map[string]string{}}
	dsrv := &http.Server{Handler: fd}
	go dsrv.Serve(l)
	t.Cleanup(func() {
		dsrv.Close()
		os.Remove(sock)
		fd.mu.Lock()
		for _, c := range fd.ctrs {
			if c.running {
				c.srv.Close()
			}
		}
		fd.mu.Unlock()
	})

	rules := sockproxy.Rules{
		Image: testImage, Runtimes: map[string]bool{"runsc": true, "sysbox-runc": true},
		Network: "ot-sandbox", MaxMemory: 8 << 30, MaxNanoCPUs: 4e9, MaxPids: 2048,
	}
	if o.rules != nil {
		o.rules(&rules)
	}
	proxy := httptest.NewServer(sockproxy.New(rules, sock, "proxy-token"))
	t.Cleanup(proxy.Close)

	cfg := Config{
		APIKey: testAPIKey, KeySecret: testKeySecret, Image: testImage, Network: "ot-sandbox", Port: 8000,
		Policies: map[string]Policy{
			"default": {Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256},
			"sysbox":  {Runtime: "sysbox-runc", MemoryMB: 2048, CPUs: 2, Pids: 512, Home: "default"},
			"scratch": {Label: "Temporary terminal", Description: "Deleted when idle.", Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Storage: "ephemeral", IdleTimeout: "10m", MaxPerUser: 2},
		},
		StartWait: 5 * time.Second, IdleTimeout: time.Hour, MaxRunning: 3,
		Docker: dockerapi.New(proxy.URL, "proxy-token"),
		AddrFor: func(name string, _ int) string {
			fd.mu.Lock()
			defer fd.mu.Unlock()
			return fd.addrs[name]
		},
	}
	if o.gateway != nil {
		o.gateway(&cfg)
	}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(g)
	t.Cleanup(gw.Close)
	return &harness{gw: gw, g: g, docker: fd, proxy: proxy}
}

func (h *harness) get(t *testing.T, path, user, key string) (int, string) {
	return h.getChat(t, path, user, "", key)
}

func (h *harness) getChat(t *testing.T, path, user, chat, key string) (int, string) {
	req, _ := http.NewRequest(http.MethodGet, h.gw.URL+path, nil)
	if chat != "" {
		req.Header.Set("X-Session-Id", chat)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if user != "" {
		req.Header.Set("X-User-Id", user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// --- tests --------------------------------------------------------------------

func TestPerUserRouting(t *testing.T) {
	h := newHarness(t)

	code, body := h.get(t, "/files/cwd", "alice", testAPIKey)
	if code != 200 || !strings.Contains(body, `"user":"alice"`) {
		t.Fatalf("alice: %d %s", code, body)
	}
	code, body2 := h.get(t, "/files/cwd", "bob", testAPIKey)
	if code != 200 || !strings.Contains(body2, `"user":"bob"`) {
		t.Fatalf("bob: %d %s", code, body2)
	}
	// different containers => different per-container keys
	if body[strings.Index(body, `"key"`):] == body2[strings.Index(body2, `"key"`):] {
		t.Fatal("alice and bob share a container key")
	}
	// second request for alice reuses the container
	h.get(t, "/files/cwd", "alice", testAPIKey)
	if h.docker.creates != 2 {
		t.Fatalf("expected 2 containers, got %d", h.docker.creates)
	}
	// the body the daemon received was rebuilt by the proxy
	for _, raw := range h.docker.seen {
		if !strings.Contains(raw, `"Privileged":false`) || !strings.Contains(raw, `"Runtime":"runsc"`) {
			t.Fatalf("unexpected create body: %s", raw)
		}
	}
}

func TestAuthAndInputChecks(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.get(t, "/files/cwd", "alice", ""); code != 401 {
		t.Fatalf("no key: %d", code)
	}
	if code, _ := h.get(t, "/files/cwd", "alice", "wrong-key-wrong-key-wrong-key-wrong"); code != 401 {
		t.Fatalf("wrong key: %d", code)
	}
	if code, _ := h.get(t, "/files/cwd", "", testAPIKey); code != 400 {
		t.Fatalf("no user: %d", code)
	}
	if code, _ := h.get(t, "/files/cwd", "a b/c", testAPIKey); code != 400 {
		t.Fatalf("bad user: %d", code)
	}
	if code, _ := h.get(t, "/files/cwd", specUser, testAPIKey); code != 400 {
		t.Fatalf("spec identity via header must be refused: %d", code)
	}
	if code, _ := h.get(t, "/p/nope/files/cwd", "alice", testAPIKey); code != 404 {
		t.Fatalf("unknown policy: %d", code)
	}
	if code, _ := h.get(t, "/api/v1/policies", "", testAPIKey); code != 404 {
		t.Fatalf("policies api must not exist: %d", code)
	}
	if h.docker.creates != 0 {
		t.Fatalf("rejected requests created %d containers", h.docker.creates)
	}
}

func TestUserlessSpecRequests(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.get(t, "/health", "", testAPIKey); code != 200 {
		t.Fatalf("health: %d", code)
	}
	if h.docker.creates != 0 {
		t.Fatal("health must not spawn a container")
	}
	code, body := h.get(t, "/openapi.json", "", testAPIKey)
	if code != 200 || !strings.Contains(body, "openapi") {
		t.Fatalf("openapi: %d %s", code, body)
	}
	// user-less requests to anything else are refused
	if code, _ := h.get(t, "/files/cwd", "", testAPIKey); code != 400 {
		t.Fatalf("user-less files: %d", code)
	}
}

func TestOpenAPIAlwaysFromSpecContainer(t *testing.T) {
	h := newHarness(t)
	// A user's container is under that user's control; the shared tool
	// schema must not come from it, even when the request names the user.
	code, body := h.get(t, "/openapi.json", "alice", testAPIKey)
	if code != 200 || !strings.Contains(body, "openapi") {
		t.Fatalf("openapi: %d %s", code, body)
	}
	if h.ctr(naming.Container("alice", "default")) != nil {
		t.Fatal("openapi with X-User-Id must not start the user's container")
	}
	if h.ctr(naming.Container(specUser, "default")) == nil {
		t.Fatal("openapi with X-User-Id must use the spec container")
	}
	// The spec identity itself stays unusable as a header value.
	if code, _ := h.get(t, "/openapi.json", specUser, testAPIKey); code != 400 {
		t.Fatalf("spec user header: %d, want 400", code)
	}
}

func TestRejectsNonCanonicalPath(t *testing.T) {
	h := newHarness(t)
	// ".." and "//" must be refused before routing, so a terminal that
	// normalizes them cannot be reached at the blocked /api/v1 admin path.
	for _, p := range []string{
		"/x/../api/v1/policies",
		"/p/default/x/../api/v1/x",
		"/files//cwd",
		"/..",
	} {
		if code, _ := h.get(t, p, "alice", testAPIKey); code != 400 {
			t.Fatalf("%s: got %d, want 400", p, code)
		}
	}
	// a single trailing slash is still allowed (not a 400 from the guard)
	if code, _ := h.get(t, "/files/cwd/", "alice", testAPIKey); code == 400 {
		t.Fatal("legitimate trailing slash was rejected")
	}
}

func TestSpecContainerSharedPerRuntime(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/openapi.json", "/p/scratch/openapi.json", "/p/sysbox/openapi.json"} {
		if code, body := h.get(t, path, "", testAPIKey); code != 200 {
			t.Fatalf("%s: %d %s", path, code, body)
		}
	}
	// default and scratch both use runsc: one shared spec container in the
	// preferred "default" policy, no ephemeral spec sandbox. sysbox keeps its own.
	if h.ctr(naming.Container(specUser, "default")) == nil || h.ctr(naming.Container(specUser, "sysbox")) == nil {
		t.Fatal("expected spec containers for default (runsc) and sysbox")
	}
	if h.ctr(naming.Ephemeral(specUser, "spec", "scratch")) != nil {
		t.Fatal("scratch must reuse the runsc spec container")
	}
	if h.docker.creates != 2 {
		t.Fatalf("want 2 spec containers, got %d creates", h.docker.creates)
	}
}

func TestSpecPolicies(t *testing.T) {
	got := specPolicies(map[string]Policy{
		"default": {Runtime: "runsc"},
		"scratch": {Runtime: "runsc", Storage: storageEphemeral},
		"zz":      {Runtime: "sysbox-runc", Storage: storageEphemeral},
		"desk":    {Runtime: "sysbox-runc", Storage: storagePersistent},
	})
	want := map[string]string{"default": "default", "scratch": "default", "zz": "desk", "desk": "desk"}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("spec policy for %s: got %q want %q (all: %v)", k, got[k], v, got)
		}
	}
}

func TestPolicySharesHome(t *testing.T) {
	h := newHarness(t)
	if code, b := h.get(t, "/p/sysbox/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("sysbox policy: %d %s", code, b)
	}
	c := h.docker.ctrs[naming.Container("alice", "sysbox")]
	if c == nil {
		t.Fatal("sysbox container missing")
	}
	hc := c.body["HostConfig"].(map[string]any)
	m := hc["Mounts"].([]any)[0].(map[string]any)
	if hc["Runtime"] != "sysbox-runc" || m["Source"] != naming.Volume("alice", "default") {
		t.Fatalf("unexpected sysbox container: %v", hc)
	}
}

// A persistent volume whose name matches but whose owner label is a different
// user (e.g. a 64-bit user-hash collision) must not be reused. Mirrors the
// container ownership check. Regression test for #16.
func TestPersistentVolumeOwnerMismatchRefused(t *testing.T) {
	h := newHarness(t)
	vol := naming.Volume("alice", "default")
	h.docker.mu.Lock()
	h.docker.volumes[vol] = map[string]string{naming.LabelUser: "mallory"}
	h.docker.mu.Unlock()

	if code, _ := h.get(t, "/p/sysbox/files/cwd", "alice", testAPIKey); code == 200 {
		t.Fatalf("expected refusal reusing another user's volume, got 200")
	}

	h.docker.mu.Lock()
	owner := h.docker.volumes[vol][naming.LabelUser]
	_, created := h.docker.ctrs[naming.Container("alice", "sysbox")]
	h.docker.mu.Unlock()
	if owner != "mallory" {
		t.Fatalf("foreign volume owner changed to %q", owner)
	}
	if created {
		t.Fatal("container was created despite volume ownership mismatch")
	}
}

func TestCapacityLimit(t *testing.T) {
	h := newHarness(t)
	for _, u := range []string{"u1", "u2", "u3"} {
		if code, b := h.get(t, "/files/cwd", u, testAPIKey); code != 200 {
			t.Fatalf("%s: %d %s", u, code, b)
		}
	}
	if code, _ := h.get(t, "/files/cwd", "u4", testAPIKey); code != 503 {
		t.Fatalf("expected 503 at capacity, got %d", code)
	}
}

func TestIdleReapAndRestart(t *testing.T) {
	h := newHarness(t)
	h.get(t, "/files/cwd", "alice", testAPIKey)
	h.settle(t, naming.Container("alice", "default"))
	h.g.mgr.mu.Lock()
	for _, inst := range h.g.mgr.instances {
		inst.idle = time.Nanosecond
	}
	h.g.mgr.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	h.g.mgr.reap(t.Context())
	if c := h.docker.ctrs[naming.Container("alice", "default")]; c == nil || c.running {
		t.Fatal("container should exist and be stopped")
	}
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("restart after reap: %d %s", code, b)
	}
	if h.docker.creates != 1 {
		t.Fatalf("restart must reuse the container, creates=%d", h.docker.creates)
	}
}

func TestConfigChangeRecreates(t *testing.T) {
	h := newHarness(t)
	h.get(t, "/files/cwd", "alice", testAPIKey)
	h.g.mgr.invalidate(naming.Container("alice", "default"))
	h.g.cfg.Policies["default"] = Policy{Runtime: "runsc", MemoryMB: 1536, CPUs: 1, Pids: 256}
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if h.docker.creates != 2 {
		t.Fatalf("config change should recreate, creates=%d", h.docker.creates)
	}
}

// --- websocket ----------------------------------------------------------------

func wsDial(t *testing.T, gwURL, path, user string) (net.Conn, *bufio.Reader) {
	addr := strings.TrimPrefix(gwURL, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	fmt.Fprintf(c, "GET %s?user_id=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\nX-User-Id: %s\r\nX-Session-Id: chat1\r\n\r\n", path, user, addr, key, user)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		t.Fatalf("handshake failed: %v %v", err, resp)
	}
	return c, br
}

func readServerFrame(t *testing.T, br *bufio.Reader) (byte, []byte) {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, h[1]&0x7f)
	if _, err := io.ReadFull(br, b); err != nil {
		t.Fatal(err)
	}
	return h[0] & 0x0f, b
}

func TestWebSocketAuthRewrite(t *testing.T) {
	h := newHarness(t)
	c, br := wsDial(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))

	auth, _ := json.Marshal(map[string]string{"type": "auth", "token": testAPIKey})
	if err := writeMaskedText(c, auth); err != nil {
		t.Fatal(err)
	}
	// a binary keystroke frame, masked
	payload := []byte("ls\n")
	mask := []byte{1, 2, 3, 4}
	frame := []byte{0x82, 0x80 | byte(len(payload))}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	c.Write(frame)

	op, got := readServerFrame(t, br)
	if op != 0x2 || string(got) != "alice:ls\n" {
		t.Fatalf("echo: op=%d %q", op, got)
	}
}

func TestWebSocketBadToken(t *testing.T) {
	h := newHarness(t)
	c, br := wsDial(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	auth, _ := json.Marshal(map[string]string{"type": "auth", "token": "nope"})
	writeMaskedText(c, auth)
	op, p := readServerFrame(t, br)
	if op != 0x8 || binary.BigEndian.Uint16(p[:2]) != 4001 {
		t.Fatalf("expected close 4001, got op=%d %q", op, p)
	}
	if h.docker.creates != 0 {
		t.Fatal("unauthenticated websocket must not spawn a container")
	}
}

func TestProxyBlocksDirectAbuse(t *testing.T) {
	h := newHarness(t)
	h.get(t, "/files/cwd", "alice", testAPIKey) // one managed container exists
	// an unmanaged container the attacker would like to touch
	h.docker.mu.Lock()
	h.docker.ctrs["traefik"] = &fakeCtr{id: fmt.Sprintf("%064x", 999), name: "traefik", body: map[string]any{"Labels": map[string]any{}}}
	h.docker.mu.Unlock()

	do := func(method, path, body string, token string) int {
		req, _ := http.NewRequest(method, h.proxy.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("X-Proxy-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	alice := naming.Container("alice", "default")
	cases := []struct {
		method, path, body, token string
		want                      int
	}{
		{"GET", "/containers/json", "", "", 401},
		{"POST", "/containers/create?name=" + naming.Container("eve", "default"), `{"Image":"alpine","HostConfig":{"Privileged":true}}`, "proxy-token", 403},
		{"POST", "/v1.47/containers/" + alice + "/exec", `{"Cmd":["sh"],"Privileged":true}`, "proxy-token", 403},
		{"POST", "/containers/" + fmt.Sprintf("%064x", 999) + "/stop", "", "proxy-token", 403},
		{"GET", "/containers/traefik/json", "", "proxy-token", 403},
		{"POST", "/images/create?fromImage=alpine", "", "proxy-token", 403},
		{"POST", "/build", "", "proxy-token", 403},
		{"DELETE", "/containers/" + alice + "?v=1", "", "proxy-token", 403},
		{"POST", "/volumes/create", `{"Name":"` + naming.Volume("eve", "x") + `","DriverOpts":{"o":"bind","device":"/"}}`, "proxy-token", 403},
		{"GET", "/containers/" + alice + "/json", "", "proxy-token", 200},
	}
	for _, c := range cases {
		if got := do(c.method, c.path, c.body, c.token); got != c.want {
			t.Errorf("%s %s: got %d want %d", c.method, c.path, got, c.want)
		}
	}
}

// --- storage profiles ---------------------------------------------------------

func (h *harness) ctr(name string) *fakeCtr {
	h.docker.mu.Lock()
	defer h.docker.mu.Unlock()
	return h.docker.ctrs[name]
}

func TestEphemeralPerChat(t *testing.T) {
	h := newHarness(t)
	for _, chat := range []string{"chat-1", "chat-2", "chat-1"} {
		if code, b := h.getChat(t, "/p/scratch/files/cwd", "alice", chat, testAPIKey); code != 200 {
			t.Fatalf("%s: %d %s", chat, code, b)
		}
	}
	if h.docker.creates != 2 {
		t.Fatalf("expected one sandbox per chat (2), got %d", h.docker.creates)
	}
	c := h.ctr(naming.Ephemeral("alice", "chat-1", "scratch"))
	if c == nil {
		t.Fatal("sandbox for chat-1 missing")
	}
	hc := c.body["HostConfig"].(map[string]any)
	if hc["AutoRemove"] != true || hc["Mounts"] != nil {
		t.Fatalf("ephemeral sandbox must auto-remove and mount nothing: %v", hc)
	}
	if c.body["Labels"].(map[string]any)[naming.LabelStorage] != "ephemeral" {
		t.Fatal("storage label missing")
	}
	// the persistent policy is untouched by chats: one container regardless
	h.getChat(t, "/files/cwd", "alice", "chat-1", testAPIKey)
	h.getChat(t, "/files/cwd", "alice", "chat-2", testAPIKey)
	if h.docker.creates != 3 {
		t.Fatalf("persistent policy must ignore the chat, creates=%d", h.docker.creates)
	}
}

func TestEphemeralDeletedPersistentStoppedOnIdle(t *testing.T) {
	h := newHarness(t)
	h.getChat(t, "/p/scratch/files/cwd", "alice", "chat-1", testAPIKey)
	h.get(t, "/files/cwd", "alice", testAPIKey)
	h.settle(t, naming.Container("alice", "default"))
	h.settle(t, naming.Ephemeral("alice", "chat-1", "scratch"))
	h.g.mgr.mu.Lock()
	for _, inst := range h.g.mgr.instances {
		inst.idle = time.Nanosecond
	}
	h.g.mgr.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	h.g.mgr.reap(t.Context())
	if h.ctr(naming.Ephemeral("alice", "chat-1", "scratch")) != nil {
		t.Fatal("idle sandbox should be deleted")
	}
	if c := h.ctr(naming.Container("alice", "default")); c == nil || c.running {
		t.Fatal("idle persistent container should be stopped, not deleted")
	}
	// coming back to the same chat gives a fresh sandbox
	if code, _ := h.getChat(t, "/p/scratch/files/cwd", "alice", "chat-1", testAPIKey); code != 200 {
		t.Fatal("fresh sandbox not created")
	}
}

func TestEphemeralPerUserCap(t *testing.T) {
	h := newHarness(t)
	h.g.mgr.maxRunning = 0
	h.getChat(t, "/p/scratch/files/cwd", "alice", "c1", testAPIKey)
	time.Sleep(2 * time.Millisecond)
	h.getChat(t, "/p/scratch/files/cwd", "alice", "c2", testAPIKey)
	// bob's sandboxes do not count against alice
	h.getChat(t, "/p/scratch/files/cwd", "bob", "c1", testAPIKey)
	// third chat for alice: the least recently used (c1) is deleted
	if code, b := h.getChat(t, "/p/scratch/files/cwd", "alice", "c3", testAPIKey); code != 200 {
		t.Fatalf("c3: %d %s", code, b)
	}
	if h.ctr(naming.Ephemeral("alice", "c1", "scratch")) != nil {
		t.Fatal("LRU sandbox c1 should have been deleted")
	}
	if h.ctr(naming.Ephemeral("alice", "c2", "scratch")) == nil || h.ctr(naming.Ephemeral("bob", "c1", "scratch")) == nil {
		t.Fatal("wrong sandbox deleted")
	}
	// if all of alice's sandboxes have an open terminal, a new one is refused
	h.g.mgr.mu.Lock()
	for _, inst := range h.g.mgr.instances {
		inst.conns = 1
	}
	h.g.mgr.mu.Unlock()
	if code, _ := h.getChat(t, "/p/scratch/files/cwd", "alice", "c4", testAPIKey); code != 429 {
		t.Fatalf("expected 429 when every sandbox is in use, got %d", code)
	}
}

const (
	imageV1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	imageV2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// stopBehindGateway stops a container as `docker stop` or a host reboot would
// and makes the gateway re-check it on the next request.
func (h *harness) stopBehindGateway(name string) {
	h.docker.mu.Lock()
	if c := h.docker.ctrs[name]; c.running {
		c.srv.Close()
		c.running = false
	}
	h.docker.mu.Unlock()
	h.g.mgr.invalidate(name)
}

func (h *harness) setImage(id string) {
	h.docker.mu.Lock()
	h.docker.image = id
	h.docker.mu.Unlock()
}

func TestImageUpdateRecreatesStoppedWorkspace(t *testing.T) {
	h := newHarness(t)
	name := naming.Container("alice", "default")
	if code, _ := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatal("first request failed")
	}
	vol := h.ctr(name).body["HostConfig"].(map[string]any)["Mounts"].([]any)[0].(map[string]any)["Source"]

	// stopped, same image: just started again
	h.stopBehindGateway(name)
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 || h.docker.creates != 1 {
		t.Fatalf("unchanged image must not recreate: %d %s creates=%d", code, b, h.docker.creates)
	}

	// running, image updated: never touched
	h.setImage(imageV2)
	h.g.mgr.invalidate(name)
	if code, _ := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 || h.docker.creates != 1 {
		t.Fatalf("a running workspace must not be recreated, creates=%d", h.docker.creates)
	}

	// stopped, image updated: recreated on the new image with the same home
	h.stopBehindGateway(name)
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	c := h.ctr(name)
	if h.docker.creates != 2 || c.image != imageV2 {
		t.Fatalf("stopped workspace should be recreated on the new image, creates=%d image=%s", h.docker.creates, c.image)
	}
	if got := c.body["HostConfig"].(map[string]any)["Mounts"].([]any)[0].(map[string]any)["Source"]; got != vol {
		t.Fatalf("home volume changed: %v -> %v", vol, got)
	}
}

func TestImageCheckFailureKeepsWorkspace(t *testing.T) {
	h := newHarness(t)
	name := naming.Container("alice", "default")
	h.get(t, "/files/cwd", "alice", testAPIKey)
	h.setImage("") // image lookup answers 404
	h.stopBehindGateway(name)
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 || h.docker.creates != 1 {
		t.Fatalf("an unknown current image must keep the container: %d %s creates=%d", code, b, h.docker.creates)
	}
}

func TestProxyImageLookupIsNarrow(t *testing.T) {
	h := newHarness(t)
	do := func(path string) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodGet, h.proxy.URL+path, nil)
		req.Header.Set("X-Proxy-Token", "proxy-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, body := do("/v1.47/images/" + testImage + "/json")
	if code != 200 || body["Id"] != imageV1 || len(body) != 1 {
		t.Fatalf("allowed image lookup must return only the id: %d %v", code, body)
	}
	for _, p := range []string{
		"/images/alpine/json",
		"/images/" + testImage + "/history",
		"/images/" + testImage + "/json?x=1",
		"/images/json",
		"/images/" + testImage + "x/json",
	} {
		if code, _ := do(p); code != 403 {
			t.Errorf("GET %s: got %d want 403", p, code)
		}
	}
}

func TestRemovedContainerIsRecreated(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatal("first request failed")
	}
	// remove the container behind the gateway's back
	name := naming.Container("alice", "default")
	h.settle(t, name)
	h.docker.mu.Lock()
	c := h.docker.ctrs[name]
	c.srv.Close()
	delete(h.docker.ctrs, name)
	h.docker.mu.Unlock()
	// The closed port can be reused at once by a parallel test's fake
	// terminal, whose unauthenticated /health would answer 200 and keep the
	// stale instance. Point the cached instance at a server that stays open
	// for this test and refuses /health, so the probe always fails.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer dead.Close()
	// make the cached instance look idle so the next request probes it
	h.g.mgr.mu.Lock()
	h.g.mgr.instances[name].lastUsed = time.Now().Add(-time.Minute)
	h.g.mgr.instances[name].addr = strings.TrimPrefix(dead.URL, "http://")
	h.g.mgr.mu.Unlock()

	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("expected transparent recreate, got %d %s", code, b)
	}
	if h.docker.creates != 2 {
		t.Fatalf("container should have been recreated, creates=%d", h.docker.creates)
	}
}

func TestPolicyImage(t *testing.T) {
	const pyImage = "registry.local/ot-python:1"
	h := newHarness(t, func(o *harnessOpts) {
		o.rules = func(r *sockproxy.Rules) { r.ExtraImages = []string{pyImage} }
		o.gateway = func(c *Config) {
			c.Policies["py"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Image: pyImage}
			c.Policies["rogue"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Image: "registry.local/evil:1"}
		}
	})
	if code, b := h.get(t, "/p/py/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("py: %d %s", code, b)
	}
	if img := h.ctr(naming.Container("alice", "py")).body["Image"]; img != pyImage {
		t.Fatalf("py runs %v, want %s", img, pyImage)
	}
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 || h.ctr(naming.Container("alice", "default")).body["Image"] != testImage {
		t.Fatalf("default must keep TERMINAL_IMAGE: %d %s", code, b)
	}
	// An image the proxy does not allow is refused there.
	if code, _ := h.get(t, "/p/rogue/files/cwd", "alice", testAPIKey); code != http.StatusBadGateway {
		t.Fatalf("rogue image: got %d", code)
	}
	if h.ctr(naming.Container("alice", "rogue")) != nil {
		t.Fatal("container with a disallowed image created")
	}
}

func TestPolicyImageValidated(t *testing.T) {
	cfg := Config{APIKey: testAPIKey, KeySecret: testKeySecret, Image: testImage, Policies: map[string]Policy{
		"default": {Runtime: "runsc", MemoryMB: 1, CPUs: 1, Pids: 1, Image: "../x"},
	}}
	if _, err := New(cfg); err == nil {
		t.Fatal("invalid image accepted")
	}
}

func TestPolicyDisplayTextValidated(t *testing.T) {
	for _, p := range []Policy{
		{Label: strings.Repeat("x", maxPolicyLabel+1)},
		{Description: strings.Repeat("x", maxPolicyDescription+1)},
		{Label: "two\nlines"},
		{Description: "bell\a"},
		{Label: "bad \xff utf8"},
	} {
		p.Runtime, p.MemoryMB, p.CPUs, p.Pids = "runsc", 1, 1, 1
		cfg := Config{APIKey: testAPIKey, KeySecret: testKeySecret, Image: testImage, Policies: map[string]Policy{"default": p}}
		if _, err := New(cfg); err == nil {
			t.Fatalf("display text accepted: %+v", p)
		}
	}
	cfg := Config{APIKey: testAPIKey, KeySecret: testKeySecret, Image: testImage, Policies: map[string]Policy{
		"default": {Label: "Temporäres Terminal", Description: "Wird nach 15 Minuten gelöscht.", Runtime: "runsc", MemoryMB: 1, CPUs: 1, Pids: 1},
	}}
	if _, err := New(cfg); err != nil {
		t.Fatalf("valid display text rejected: %v", err)
	}
}

// Policies without their own image must hash exactly as before the field
// existed, or every existing workspace would be recreated on upgrade.
func TestConfigHashUnchangedWithoutImage(t *testing.T) {
	m := &manager{image: testImage, network: "ot-sandbox", port: 8000, keySecret: []byte(testKeySecret)}
	pol := Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256}
	secretFP := sha256.Sum256(m.keySecret)
	legacyPol := struct {
		Runtime  string  `json:"runtime"`
		MemoryMB int64   `json:"memory_mb"`
		CPUs     float64 `json:"cpus"`
		Pids     int64   `json:"pids"`
	}{pol.Runtime, pol.MemoryMB, pol.CPUs, pol.Pids}
	b, _ := json.Marshal([]any{testImage, "ot-sandbox", 8000, legacyPol, "default", hex.EncodeToString(secretFP[:4]), ""})
	sum := sha256.Sum256(b)
	if got, want := m.configHash(pol, "default"), hex.EncodeToString(sum[:8]); got != want {
		t.Fatalf("hash changed: %s != %s", got, want)
	}
	labelled := pol
	labelled.Label, labelled.Description = "Terminal", "Your own terminal."
	if got, want := m.configHash(labelled, "default"), hex.EncodeToString(sum[:8]); got != want {
		t.Fatalf("label or description changed the hash: %s != %s", got, want)
	}
	pol.Image = "registry.local/ot-python:1"
	if m.configHash(pol, "default") == hex.EncodeToString(sum[:8]) {
		t.Fatal("a policy image must change the hash")
	}
}

// wsAuthEcho opens a terminal socket, authenticates in-band and confirms the
// proxy pipe is live (so the connection is counted) by echoing one keystroke.
func wsAuthEcho(t *testing.T, gwURL, path, user string) net.Conn {
	t.Helper()
	c, br := wsDial(t, gwURL, path, user)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	auth, _ := json.Marshal(map[string]string{"type": "auth", "token": testAPIKey})
	if err := writeMaskedText(c, auth); err != nil {
		c.Close()
		t.Fatal(err)
	}
	frame := []byte{0x82, 0x80 | 1, 1, 2, 3, 4, 'x' ^ 1} // masked keystroke "x"
	if _, err := c.Write(frame); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if op, _ := readServerFrame(t, br); op != 0x2 {
		c.Close()
		t.Fatalf("expected echo frame, got op=%d", op)
	}
	return c
}

// One user must not pin the shared gateway with sockets: concurrent proxied
// connections per container are capped like the preview/screen paths, and the
// one past the cap is closed with 1013 (security audit run 4).
func TestWebSocketConnectionCap(t *testing.T) {
	h := newHarness(t)
	var held []net.Conn
	defer func() {
		for _, c := range held {
			c.Close()
		}
	}()
	for i := 0; i < maxProxiedConns; i++ {
		held = append(held, wsAuthEcho(t, h.gw.URL, "/api/terminals/sess1", "alice"))
	}
	// The next connection authenticates but is refused the proxy slot.
	c, br := wsDial(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	auth, _ := json.Marshal(map[string]string{"type": "auth", "token": testAPIKey})
	if err := writeMaskedText(c, auth); err != nil {
		t.Fatal(err)
	}
	op, body := readServerFrame(t, br)
	if op != 0x8 || len(body) < 2 || binary.BigEndian.Uint16(body[:2]) != 1013 {
		t.Fatalf("connection past the cap: op=%d body=%q", op, body)
	}
	// Freeing one connection lets a new one in again.
	held[0].Close()
	held = held[1:]
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.g.mgr.mu.Lock()
		inst := h.g.mgr.instances[naming.Container("alice", "default")]
		var n int
		if inst != nil {
			n = inst.conns
		}
		h.g.mgr.mu.Unlock()
		if n < maxProxiedConns {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("closing a connection did not free a proxy slot")
		}
		time.Sleep(20 * time.Millisecond)
	}
	held = append(held, wsAuthEcho(t, h.gw.URL, "/api/terminals/sess1", "alice"))
}

// A cached instance whose owner differs from the requesting user (a 64-bit
// name-hash collision or a corrupted cache) must never be routed to, over
// HTTP or WebSocket, and must stay intact for its real owner.
func TestCachedInstanceOwnerMismatchRefused(t *testing.T) {
	h := newHarness(t)
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("warm-up: %d %s", code, b)
	}
	var hits atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer trap.Close()

	name := naming.Container("alice", "default")
	h.g.mgr.mu.Lock()
	inst := h.g.mgr.instances[name]
	if inst == nil || !inst.ready {
		h.g.mgr.mu.Unlock()
		t.Fatal("alice's instance is not cached")
	}
	inst.userID = "mallory"
	inst.addr = strings.TrimPrefix(trap.URL, "http://")
	h.g.mgr.mu.Unlock()

	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code == 200 {
		t.Fatalf("owner mismatch served over HTTP: %d %s", code, b)
	}

	c, br := wsDial(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	auth, _ := json.Marshal(map[string]string{"type": "auth", "token": testAPIKey})
	if err := writeMaskedText(c, auth); err != nil {
		t.Fatal(err)
	}
	op, p := readServerFrame(t, br)
	if op != 0x8 || len(p) < 2 || binary.BigEndian.Uint16(p[:2]) != 1011 {
		t.Fatalf("expected close 1011, got op=%d %q", op, p)
	}

	if n := hits.Load(); n != 0 {
		t.Fatalf("mismatched instance received %d request(s)", n)
	}
	h.g.mgr.mu.Lock()
	still := h.g.mgr.instances[name]
	h.g.mgr.mu.Unlock()
	if still != inst || !inst.ready {
		t.Fatal("refusal must leave the cached instance untouched")
	}
}
