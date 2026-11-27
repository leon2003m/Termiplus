package gateway

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"termiplus/internal/dockerapi"
	"termiplus/internal/naming"
)

// A failed Docker listing must change nothing: no removal, no registration.
// The next pass, with a working Docker, still removes the bad workspace.
func TestCheckNetworksListFailureChangesNothing(t *testing.T) {
	h := offlineHarness(t)
	off := naming.Container("alice", "off")
	if code, _ := h.get(t, "/p/off/files/cwd", "alice", testAPIKey); code != http.StatusOK {
		t.Fatal("offline request failed")
	}
	h.connectNetwork(off, "ai_ai")
	h.failNext("GET /containers/json", 1)
	m := h.g.mgr
	m.mu.Lock()
	m.instances = map[string]*instance{}
	m.mu.Unlock()
	m.checkNetworks(context.Background())
	m.mu.Lock()
	n := len(m.instances)
	m.mu.Unlock()
	if !h.exists(off) || n != 0 {
		t.Fatalf("list failure changed state: exists=%v instances=%d", h.exists(off), n)
	}
	m.checkNetworks(context.Background())
	if h.exists(off) {
		t.Fatal("bad workspace survived the next pass")
	}
}

// scriptedDocker is a minimal dockerd that serves fixed list and inspect
// answers and records every request, so a test can prove which calls the
// network check made.
type scriptedDocker struct {
	mu      sync.Mutex
	list    []map[string]any
	inspect map[string]func(w http.ResponseWriter)
	reqs    []string
}

func (s *scriptedDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/containers/json":
		_ = json.NewEncoder(w).Encode(s.list)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/containers/"), "/json")
		if fn := s.inspect[name]; fn != nil {
			fn(w)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *scriptedDocker) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

func TestCheckNetworksSkipsAndTolerates(t *testing.T) {
	h := offlineHarness(t)
	m := h.g.mgr
	managed := naming.Container("alice", "default")
	runningNotFound := naming.Container("bob", "default")
	runningStopped := naming.Container("carol", "default")
	exited := naming.Container("dave", "default")
	good := func(name string) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Name": "/" + name, "State": map[string]any{"Running": false},
			})
		}
	}
	sd := &scriptedDocker{
		list: []map[string]any{
			{"Names": []string{"/" + exited}, "State": "exited"},         // not running: skipped
			{"Names": []string{}, "State": "running"},                    // no name: skipped
			{"Names": []string{"/some-foreign-app"}, "State": "running"}, // not managed: skipped
			{"Names": []string{"/" + runningNotFound}, "State": "running"},
			{"Names": []string{"/" + runningStopped}, "State": "running"},
			{"Names": []string{"/" + managed}, "State": "running"},
		},
		inspect: map[string]func(http.ResponseWriter){
			runningStopped: good(runningStopped), // stopped between list and inspect
			managed: func(w http.ResponseWriter) { // inspect broke
				w.WriteHeader(http.StatusInternalServerError)
			},
		},
	}
	srv := httptest.NewServer(sd)
	defer srv.Close()
	m.docker = dockerapi.New(srv.URL, "")
	m.mu.Lock()
	m.instances = map[string]*instance{}
	m.mu.Unlock()

	m.checkNetworks(context.Background())

	var inspected []string
	for _, r := range sd.requests() {
		if strings.HasPrefix(r, "DELETE") || strings.HasPrefix(r, "POST") {
			t.Errorf("network check changed Docker: %s", r)
		}
		if strings.HasSuffix(r, "/json") && !strings.Contains(r, "/containers/json") {
			inspected = append(inspected, r)
		}
	}
	if len(inspected) != 3 {
		t.Fatalf("inspected %v, want only the 3 running managed containers", inspected)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.instances) != 0 {
		t.Fatalf("registered containers that vanished, stopped or could not be inspected: %v", m.instances)
	}
}

func TestNewBackupStoreDefaultsAndRefusals(t *testing.T) {
	dir := t.TempDir()
	for _, keep := range []int{0, -3} {
		b, err := newBackupStore(dir, keep)
		if err != nil || b.keep != 5 {
			t.Fatalf("keep=%d: store %+v err %v, want default 5", keep, b, err)
		}
	}
	b, err := newBackupStore(dir, 2)
	if err != nil || b.keep != 2 {
		t.Fatalf("explicit keep: %+v %v", b, err)
	}
	for _, k := range []string{kindSnapshot, kindArchived} {
		st, err := os.Stat(filepath.Join(dir, k))
		if err != nil || !st.IsDir() || st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s dir: %v %v", k, st, err)
		}
	}
	// A regular file where the backup dir should be is refused, not ignored.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := newBackupStore(filepath.Join(file, "sub"), 1); err == nil || b != nil {
		t.Fatalf("store under a regular file: %v %v", b, err)
	}
}

func TestAdminExportRefusals(t *testing.T) {
	h := homesHarness(t, false)
	h.get(t, "/files/cwd", "alice", testAPIKey)
	vol := naming.Volume("alice", "default")
	h.docker.mu.Lock()
	h.docker.files[vol] = map[string]string{"notes.txt": "hello"}
	h.docker.mu.Unlock()

	// A user without a home gets a plain 404.
	code, b := h.homes(t, http.MethodGet, "default/archive", "carol", nil)
	if code != http.StatusNotFound || !strings.Contains(string(b), "no such home") {
		t.Fatalf("no home: %d %s", code, b)
	}

	// A second export of the same user is refused while one runs.
	lim := &h.g.mgr.exportLimits
	lim.mu.Lock()
	lim.users = map[string]bool{"alice": true}
	lim.mu.Unlock()
	code, b = h.homes(t, http.MethodGet, "default/archive", "alice", nil)
	if code != http.StatusTooManyRequests {
		t.Fatalf("busy: %d %s", code, b)
	}
	lim.mu.Lock()
	delete(lim.users, "alice")
	lim.mu.Unlock()

	// A Docker failure before the first byte is a 502 that leaks nothing.
	helper := naming.Archive("alice", "default")
	h.failNext("GET /containers/"+helper+"/archive", 1)
	code, b = h.homes(t, http.MethodGet, "default/archive", "alice", nil)
	if code != http.StatusBadGateway || strings.Contains(string(b), "injected") || strings.Contains(string(b), helper) {
		t.Fatalf("docker failure: %d %s", code, b)
	}
	h.noHelpersLeft(t)

	// And the next export works: the failures left no state behind.
	code, b = h.homes(t, http.MethodGet, "default/archive", "alice", nil)
	if code != http.StatusOK || tarNames(t, b)["user/notes.txt"] != "hello" {
		t.Fatalf("export after failures: %d", code)
	}
}

// Over the byte cap the stream is cut: the client never receives more than
// the cap, and the tar has no valid end, so it cannot pass for a full export.
func TestAdminExportStreamCutAtCap(t *testing.T) {
	const limit = 4096
	adminOpt, _ := withAdmin(t)
	h := newHarness(t, adminOpt, func(o *harnessOpts) {
		inner := o.gateway
		o.gateway = func(c *Config) {
			if inner != nil {
				inner(c)
			}
			c.ExportMaxBytes = limit
		}
	})
	if code, _ := h.get(t, "/files/cwd", "alice", testAPIKey); code != http.StatusOK {
		t.Fatalf("home setup: %d", code)
	}
	h.docker.mu.Lock()
	h.docker.files[naming.Volume("alice", "default")] = map[string]string{
		"a-small": "x", "b-big": strings.Repeat("y", 64<<10),
	}
	h.docker.mu.Unlock()
	req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/admin/homes/default/archive", nil)
	req.Header.Set("X-Admin-Key", testAdminKey)
	req.Header.Set("X-User-Id", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export status %d, want a 200 stream that is cut", resp.StatusCode)
	}
	if len(body) > limit {
		t.Fatalf("client received %d bytes, cap is %d", len(body), limit)
	}
	tr := tar.NewReader(bytes.NewReader(body))
	var readErr error
	entries := 0
	for {
		if _, readErr = tr.Next(); readErr != nil {
			break
		}
		entries++
	}
	// At least one entry proves a tar was streamed, not an error body.
	if entries == 0 {
		t.Fatalf("no tar entry before the cut: %v", readErr)
	}
	if errors.Is(readErr, io.EOF) {
		t.Fatal("a cut export looks like a complete tar")
	}
	h.noHelpersLeft(t)
}

// If Docker sends an empty archive, the handler still answers 200 with the tar
// headers and no body. (Docker always sends a tar, so this is a defensive path.)
func TestAdminExportEmptyArchive(t *testing.T) {
	h := homesHarness(t, false)
	vol := naming.Volume("alice", "default")
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/volumes/"+vol:
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": vol, "Driver": "local",
				"Labels": map[string]string{naming.LabelUser: "alice"}})
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"abc"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/archive"):
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	h.g.mgr.docker = dockerapi.New(srv.URL, "")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/homes/default/archive", nil)
	h.g.exportHome(rec, req, "alice", "default")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/x-tar" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="home-default.tar"` || rec.Body.Len() != 0 {
		t.Fatalf("empty export: %d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if last, want := reqs[len(reqs)-1], "DELETE /containers/"+naming.Archive("alice", "default"); last != want {
		t.Fatalf("helper not removed, last request %q", last)
	}
}
