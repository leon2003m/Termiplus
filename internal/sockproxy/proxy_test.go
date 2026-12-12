package sockproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"termiplus/internal/naming"
)

// These tests drive the whole proxy against a fake dockerd on a unix socket,
// so they check what actually reaches the daemon, not only what the
// validators return.

type daemonReq struct {
	Method, Path, RawQuery string
	Header                 http.Header
	Body                   []byte
}

type fakeContainer struct {
	ID, Name string
	Labels   map[string]string
}

type fakeDaemon struct {
	mu         sync.Mutex
	reqs       []daemonReq
	containers map[string]fakeContainer // by name and by full ID
	inspectErr int                      // non-zero: container inspect answers this status
	volumes    map[string]fakeVolume
}

type fakeVolume struct {
	Driver          string
	Labels, Options map[string]string
}

func newDaemon(t *testing.T) (*fakeDaemon, string) {
	t.Helper()
	// unix socket paths are limited to ~108 bytes; t.TempDir() can be longer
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
	srv := &http.Server{Handler: d}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return d, sock
}

func (d *fakeDaemon) add(c fakeContainer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers[c.Name] = c
	d.containers[c.ID] = c
}

func (d *fakeDaemon) requests() []daemonReq {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]daemonReq(nil), d.reqs...)
}

func (d *fakeDaemon) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reqs = nil
}

func (d *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.reqs = append(d.reqs, daemonReq{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), b})
	inspectErr := d.inspectErr
	d.mu.Unlock()

	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "containers" && parts[2] == "json":
		if inspectErr != 0 {
			w.WriteHeader(inspectErr)
			return
		}
		d.mu.Lock()
		c, ok := d.containers[parts[1]]
		d.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id": c.ID, "Name": "/" + c.Name, "Config": map[string]any{"Labels": c.Labels},
		})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "volumes":
		d.mu.Lock()
		v, ok := d.volumes[parts[1]]
		d.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Name": parts[1], "Driver": v.Driver, "Labels": v.Labels, "Options": v.Options,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"x"}`))
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

const (
	termID   = "1111111111111111111111111111111111111111111111111111111111111111"
	helperID = "2222222222222222222222222222222222222222222222222222222222222222"
)

var managed = map[string]string{naming.ManagedLabel: naming.ManagedValue}

// setup returns a proxy in front of a daemon holding one managed terminal
// and one archive helper of user u1.
func setup(t *testing.T, rules Rules) (*Proxy, *fakeDaemon, string) {
	t.Helper()
	d, sock := newDaemon(t)
	term := naming.Container("u1", "default")
	d.add(fakeContainer{ID: termID, Name: term, Labels: managed})
	d.add(fakeContainer{ID: helperID, Name: naming.Archive("u1", "default"), Labels: managed})
	return New(rules, sock, "right-token"), d, term
}

func call(p *Proxy, method, target string, body io.Reader, hdr http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("X-Proxy-Token", "right-token")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	return rec
}

// onlyInspects fails unless every recorded daemon request is a container
// inspect (the owner lookup the proxy does before deciding).
func onlyInspects(t *testing.T, what string, reqs []daemonReq) {
	t.Helper()
	for _, r := range reqs {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.Path, "/json") || !strings.HasPrefix(r.Path, "/containers/") {
			t.Errorf("%s: daemon received %s %s?%s", what, r.Method, r.Path, r.RawQuery)
		}
	}
}

// SP-03: endpoints the gateway never needs stay closed, whatever the target.
func TestProxyDeniesUnlistedEndpoints(t *testing.T) {
	p, d, term := setup(t, testRules)
	cases := []struct{ method, path string }{}
	for _, a := range []string{"exec", "attach", "update", "rename?name=x", "kill", "pause", "unpause", "restart", "wait", "resize"} {
		cases = append(cases, struct{ method, path string }{http.MethodPost, "/containers/" + term + "/" + a})
	}
	for _, a := range []string{"logs", "top", "export", "changes", "stats", "attach/ws"} {
		cases = append(cases, struct{ method, path string }{http.MethodGet, "/containers/" + term + "/" + a})
	}
	for _, path := range []string{
		"/exec/" + termID + "/start", "/commit", "/containers/prune", "/volumes/prune", "/networks/create",
		"/networks/ot-sandbox/connect", "/images/load", "/images/x/tag", "/images/create", "/build", "/auth",
		"/session", "/grpc", "/swarm/init", "/plugins/pull", "/secrets/create", "/configs/create",
	} {
		cases = append(cases, struct{ method, path string }{http.MethodPost, path})
	}
	for _, path := range []string{"/info", "/events", "/system/df", "/networks", "/volumes", "/images/json", "/secrets", "/nodes", "/services"} {
		cases = append(cases, struct{ method, path string }{http.MethodGet, path})
	}
	cases = append(cases,
		struct{ method, path string }{http.MethodDelete, "/images/x"},
		struct{ method, path string }{http.MethodDelete, "/networks/ot-sandbox"},
		struct{ method, path string }{http.MethodPut, "/containers/" + term + "/archive?path=/home/user"},
		struct{ method, path string }{http.MethodGet, "/v1.47/v1.47/_ping"},
	)
	for _, c := range cases {
		d.reset()
		rec := call(p, c.method, c.path, strings.NewReader("{}"), nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d, want 403", c.method, c.path, rec.Code)
		}
		onlyInspects(t, c.method+" "+c.path, d.requests())
	}
}

// SP-04: nothing the client sends beyond what the proxy rebuilt reaches the
// daemon: no body on start, no client headers, no proxy token, no extra
// query parameters.
func TestProxyForwardsOnlyRebuiltRequests(t *testing.T) {
	p, d, term := setup(t, testRules)
	hdr := http.Header{"X-Registry-Auth": {"creds"}, "X-Docker-Foo": {"1"}, "Cookie": {"c=1"}, "Authorization": {"Bearer x"}}
	rec := call(p, http.MethodPost, "/containers/"+term+"/start", strings.NewReader(`{"DetachKeys":"x"}`), hdr)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("start: got %d", rec.Code)
	}
	reqs := d.requests()
	last := reqs[len(reqs)-1]
	if last.Path != "/containers/"+termID+"/start" || last.RawQuery != "" || len(last.Body) != 0 {
		t.Fatalf("start forwarded as %s?%s body %q", last.Path, last.RawQuery, last.Body)
	}
	for _, h := range []string{"X-Registry-Auth", "X-Docker-Foo", "Cookie", "Authorization", "X-Proxy-Token"} {
		if last.Header.Get(h) != "" {
			t.Errorf("header %s reached the daemon", h)
		}
	}

	name := naming.Container("u1", "default")
	other := naming.Container("u1", "other")
	for _, target := range []string{
		"/containers/" + term + "/stop?t=5&signal=KILL",
		"/containers/" + term + "?force=1&link=1",
		"/containers/" + term + "?v=1",
		"/containers/" + term + "/stop?t=1&t=junk",
		"/containers/" + term + "/stop?t=1&t=2",
		"/containers/" + term + "?force=1&force=0",
		"/containers/" + term + "?force=1&force=1",
		"/containers/create?name=" + name + "&platform=x",
		"/containers/create?name=" + name + "&name=" + other,
	} {
		d.reset()
		method := http.MethodPost
		if !strings.Contains(target, "/stop") && !strings.Contains(target, "/create") {
			method = http.MethodDelete
		}
		rec := call(p, method, target, body(t, goodCreate(name)), nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d, want 403", method, target, rec.Code)
		}
		onlyInspects(t, target, d.requests())
	}
}

// SP-05: a container is addressed by the full ID the daemon resolved, and
// only when it carries the managed label and a termiplus name.
func TestProxyResolvesOwnedContainerByID(t *testing.T) {
	p, d, term := setup(t, testRules)

	rec := call(p, http.MethodPost, "/containers/"+term+"/stop", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("stop by name: got %d", rec.Code)
	}
	reqs := d.requests()
	if got := reqs[len(reqs)-1].Path; got != "/containers/"+termID+"/stop" {
		t.Fatalf("forwarded to %s, want the resolved full ID", got)
	}

	// references the proxy must refuse before asking the daemon
	for _, ref := range []string{termID[:12], "%2F" + term, "traefik", "x" + term} {
		d.reset()
		rec := call(p, http.MethodPost, "/containers/"+ref+"/stop", nil, nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("ref %q: got %d, want 403", ref, rec.Code)
		}
		if n := len(d.requests()); n != 0 {
			t.Errorf("ref %q: daemon got %d requests", ref, n)
		}
	}

	// what the daemon resolves decides: a wrong label, a foreign name or a
	// non-hex ID is refused and nothing is forwarded
	for name, c := range map[string]fakeContainer{
		"unlabelled":   {ID: termID, Name: naming.Container("u2", "default"), Labels: nil},
		"label false":  {ID: termID, Name: naming.Container("u2", "default"), Labels: map[string]string{naming.ManagedLabel: "false"}},
		"foreign name": {ID: termID, Name: "traefik", Labels: managed},
		"bad id":       {ID: strings.Repeat("Z", 64), Name: naming.Container("u2", "default"), Labels: managed},
	} {
		d2, sock := newDaemon(t)
		ref := naming.Container("u2", "default")
		d2.containers[ref] = c
		p2 := New(testRules, sock, "right-token")
		rec := call(p2, http.MethodPost, "/containers/"+ref+"/stop", nil, nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", name, rec.Code)
		}
		onlyInspects(t, name, d2.requests())
	}

	// a failing inspect never falls through to forwarding
	d.inspectErr = http.StatusInternalServerError
	d.reset()
	if rec := call(p, http.MethodPost, "/containers/"+term+"/stop", nil, nil); rec.Code < 400 {
		t.Fatalf("inspect error: got %d", rec.Code)
	}
	onlyInspects(t, "inspect error", d.requests())
}

// SP-06: upgrades, list filters, volume lookups and forced volume removal.
func TestProxyNarrowReads(t *testing.T) {
	rules := testRules
	rules.AllowHomeRemove = true
	p, d, term := setup(t, rules)

	d.reset()
	if rec := call(p, http.MethodGet, "/containers/"+term+"/json", nil, http.Header{"Upgrade": {"tcp"}, "Connection": {"Upgrade"}}); rec.Code != http.StatusForbidden {
		t.Errorf("upgrade: got %d", rec.Code)
	}
	if n := len(d.requests()); n != 0 {
		t.Errorf("upgrade: daemon got %d requests", n)
	}

	d.reset()
	if rec := call(p, http.MethodGet, `/containers/json?filters={"label":["x=y"]}`, nil, nil); rec.Code != http.StatusForbidden {
		t.Errorf("client filters: got %d", rec.Code)
	}
	if n := len(d.requests()); n != 0 {
		t.Errorf("client filters: daemon got %d requests", n)
	}

	d.reset()
	if rec := call(p, http.MethodGet, "/containers/json?all=1", nil, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("list: got %d", rec.Code)
	}
	reqs := d.requests()
	if len(reqs) != 1 {
		t.Fatalf("list: %d daemon requests", len(reqs))
	}
	var f map[string][]string
	q := reqs[0].RawQuery
	if err := json.Unmarshal([]byte(queryValue(t, q, "filters")), &f); err != nil {
		t.Fatalf("filters %q: %v", q, err)
	}
	if want := naming.ManagedLabel + "=" + naming.ManagedValue; len(f) != 1 || len(f["label"]) != 1 || f["label"][0] != want {
		t.Fatalf("list filters %v, want only %s", f, want)
	}

	home := naming.Volume("u1", "default")
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/volumes/evil"},
		{http.MethodGet, "/volumes/" + home + "?x=1"},
		{http.MethodDelete, "/volumes/" + home + "?force=1"},
		{http.MethodDelete, "/volumes/evil"},
	} {
		d.reset()
		if rec := call(p, c.method, c.path, nil, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d, want 403", c.method, c.path, rec.Code)
		}
		if n := len(d.requests()); n != 0 {
			t.Errorf("%s %s: daemon got %d requests", c.method, c.path, n)
		}
	}
}

func queryValue(t *testing.T, raw, key string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/?"+raw, nil)
	return req.URL.Query().Get(key)
}

// SP-02: a terminal may only be created on a home volume that already exists
// and was created through the proxy with the configured quota. Docker would
// otherwise create a missing volume itself, unlabelled and unbounded.
func TestProxyCreateRequiresManagedHomeVolume(t *testing.T) {
	rules := testRules
	rules.HomeVolumeSize = "20G"
	name := naming.Container("u1", "default")
	vol := naming.Volume("u1", "default")
	body, err := json.Marshal(goodCreate(name))
	if err != nil {
		t.Fatal(err)
	}
	quota := map[string]string{"size": "20G"}
	cases := []struct {
		label string
		vol   *fakeVolume
		want  int
	}{
		{"missing", nil, http.StatusForbidden},
		{"bigger quota", &fakeVolume{"local", managed, map[string]string{"size": "1T"}}, http.StatusForbidden},
		{"no quota", &fakeVolume{"local", managed, nil}, http.StatusForbidden},
		{"extra option", &fakeVolume{"local", managed, map[string]string{"size": "20G", "device": "/"}}, http.StatusForbidden},
		{"unmanaged", &fakeVolume{"local", nil, quota}, http.StatusForbidden},
		{"other driver", &fakeVolume{"nfs", managed, quota}, http.StatusForbidden},
		{"bad size", &fakeVolume{"local", managed, map[string]string{"size": "lots"}}, http.StatusForbidden},
		{"managed", &fakeVolume{"local", managed, quota}, http.StatusCreated},
		// Created before HOME_VOLUME_SIZE was raised: still bounded, still fine.
		{"smaller quota", &fakeVolume{"local", managed, map[string]string{"size": "10G"}}, http.StatusCreated},
		{"same quota other unit", &fakeVolume{"local", managed, map[string]string{"size": "20480M"}}, http.StatusCreated},
	}
	run := func(rules Rules, c struct {
		label string
		vol   *fakeVolume
		want  int
	}) {
		p, d, _ := setup(t, rules)
		if c.vol != nil {
			d.volumes[vol] = *c.vol
		}
		rec := call(p, http.MethodPost, "/containers/create?name="+name, bytes.NewReader(body), nil)
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", c.label, rec.Code, c.want, rec.Body.String())
		}
		created := false
		for _, r := range d.requests() {
			if r.Method == http.MethodPost && r.Path == "/containers/create" {
				created = true
			}
		}
		if created != (c.want == http.StatusCreated) {
			t.Errorf("%s: create forwarded = %v", c.label, created)
		}
	}
	for _, c := range cases {
		run(rules, c)
	}
	// The archive helper of a home without a quota may still be created, so
	// the home can be exported; it still needs an existing, managed volume.
	helper, err := json.Marshal(goodCreate(name))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		vol  *fakeVolume
		want int
	}{
		{nil, http.StatusForbidden},
		{&fakeVolume{"local", nil, nil}, http.StatusForbidden},
		{&fakeVolume{"local", managed, nil}, http.StatusCreated},
	} {
		p, d, _ := setup(t, rules)
		if c.vol != nil {
			d.volumes[vol] = *c.vol
		}
		rec := call(p, http.MethodPost, "/containers/create?name="+naming.Archive("u1", "default"), bytes.NewReader(helper), nil)
		if rec.Code != c.want {
			t.Errorf("helper on %+v: got %d, want %d (%s)", c.vol, rec.Code, c.want, rec.Body.String())
		}
	}
	// Without a quota the volume still has to exist and be managed.
	rules.HomeVolumeSize = ""
	run(rules, cases[0])
	run(rules, cases[4])
	run(rules, struct {
		label string
		vol   *fakeVolume
		want  int
	}{"no quota configured", &fakeVolume{"local", managed, nil}, http.StatusCreated})
}
