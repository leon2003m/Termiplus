package gateway

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"termiplus/internal/naming"
)

type refusalErrBody struct{}

func (refusalErrBody) Read([]byte) (int, error) { return 0, errors.New("boom") }

// refusalPolicySeed is a valid policy that the refusal tests must keep.
const refusalPolicySeed = `{"egress_allow":[{"cidr":"10.0.0.5/32","port":5432,"proto":"tcp"}]}`

func TestRefusalPutNetPolicyKeepsStoredPolicy(t *testing.T) {
	opt, store := withAdmin(t)
	h := newHarness(t, opt)
	if code, body := h.admin(t, http.MethodPut, testAdminKey, refusalPolicySeed); code != http.StatusOK {
		t.Fatalf("seed: %d %s", code, body)
	}
	want := store.Get()

	other := `{"egress_allow":[{"cidr":"10.0.0.6/32","port":22,"proto":"tcp"}]}`
	cases := []struct {
		name string
		body string
		want int
		msg  string
	}{
		{"body larger than the limit", strings.Repeat(" ", maxAdminBody+1), http.StatusRequestEntityTooLarge, "policy too large"},
		{"valid policy padded over the limit", other + strings.Repeat(" ", maxAdminBody), http.StatusRequestEntityTooLarge, "policy too large"},
		{"trailing object", other + ` {}`, http.StatusBadRequest, "trailing data"},
		{"trailing garbage", other + ` x`, http.StatusBadRequest, "trailing data"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, body := h.admin(t, http.MethodPut, testAdminKey, c.body)
			if code != c.want || !strings.Contains(body, c.msg) {
				t.Fatalf("want %d %q, got %d %s", c.want, c.msg, code, body)
			}
			if got := store.Get(); !reflect.DeepEqual(got, want) {
				t.Fatalf("stored policy changed: %+v", got)
			}
		})
	}

	t.Run("body read error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/admin/netpolicy", refusalErrBody{})
		rec := httptest.NewRecorder()
		h.g.putNetPolicy(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "could not read body") {
			t.Fatalf("want 400, got %d %s", rec.Code, rec.Body)
		}
		if got := store.Get(); !reflect.DeepEqual(got, want) {
			t.Fatalf("stored policy changed: %+v", got)
		}
	})
}

// refusalDo sends a control request without following redirects, so a path
// the server would redirect shows up as a redirect and not as its target.
func refusalDo(t *testing.T, h *harness, method, path, user string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, h.gw.URL+"/control/v1/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(controlKeyHeader, testControlKey)
	req.Header.Set("X-User-Id", user)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// refusalRefused tells whether a response is a refusal of a hostile path.
func refusalRefused(code int, body string) bool {
	return code == http.StatusNotFound ||
		code == http.StatusBadRequest && (strings.Contains(body, "non-canonical path") || strings.Contains(body, "encoded slashes not allowed"))
}

// refusalBackupFiles lists every regular file below the backup dir.
func refusalBackupFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func refusalSnapshot(t *testing.T, h *harness, user, content string) Backup {
	t.Helper()
	b, err := h.g.backups.create(kindSnapshot, naming.Volume(user, "default"), false, func(w io.Writer) error {
		_, err := io.WriteString(w, content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRefusalSnapshotUnknownAndHostileIDs(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	mine := refusalSnapshot(t, h, "alice", "alice data")
	refusalSnapshot(t, h, "bob", "bob data")
	before := refusalBackupFiles(t, h.g.cfg.BackupDir)
	if len(before) != 2 {
		t.Fatalf("setup: %v", before)
	}

	ids := map[string]string{
		"unknown":            "20200101T000000Z",
		"unknown with seq":   "20200101T000000Z-001",
		"dot dot":            "..",
		"dot":                ".",
		"encoded dots":       "%2e%2e",
		"encoded slash":      "..%2f..%2fbob",
		"encoded slash only": "a%2fb",
		"backslash":          "..%5c..",
		"nul":                "%00",
		"suffix":             mine.ID + ".tar.gz",
		"trailing dot":       mine.ID + ".",
		"glob":               "*",
		"empty":              "",
		"very long":          strings.Repeat("a", 5000),
	}
	base := "workspaces/default/home/snapshots/"
	for name, id := range ids {
		for _, req := range []struct{ method, path string }{
			{http.MethodGet, base + id},
			{http.MethodDelete, base + id},
			{http.MethodPost, base + id + "/restore"},
		} {
			code, body, _ := refusalDo(t, h, req.method, req.path, "alice")
			// The front door refuses non-canonical paths and encoded slashes
			// with 400 before the handler; everything else must be a 404.
			if !refusalRefused(code, body) {
				t.Errorf("%s %s (%s): %d %s", req.method, req.path, name, code, body)
			}
			if strings.Contains(body, "bob data") || strings.Contains(body, "alice data") {
				t.Errorf("%s %s (%s) leaked a snapshot: %s", req.method, req.path, name, body)
			}
		}
	}
	if after := refusalBackupFiles(t, h.g.cfg.BackupDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("backup files changed:\nbefore %v\nafter  %v", before, after)
	}
	h.docker.mu.Lock()
	puts := len(h.docker.tarPuts)
	h.docker.mu.Unlock()
	if puts != 0 {
		t.Fatalf("a refused restore reached the home volume: %d entries", puts)
	}
}

func TestRefusalSnapshotOtherUsersFileIs404(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	theirs := refusalSnapshot(t, h, "bob", "bob data")
	before := refusalBackupFiles(t, h.g.cfg.BackupDir)
	base := "workspaces/default/home/snapshots/" + theirs.ID
	// Alice names bob's snapshot ID, or tries to reach bob's directory
	// through the user part of the path.
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, base},
		{http.MethodDelete, base},
		{http.MethodPost, base + "/restore"},
	} {
		code, body, _ := refusalDo(t, h, req.method, req.path, "alice")
		if code != http.StatusNotFound || strings.Contains(body, "bob data") {
			t.Errorf("%s %s: %d %s", req.method, req.path, code, body)
		}
	}
	if code, body, _ := refusalDo(t, h, http.MethodGet, "workspaces/default/home/snapshots", "alice"); code != http.StatusOK || strings.Contains(body, theirs.ID) {
		t.Errorf("alice lists bob's snapshot: %d %s", code, body)
	}
	if after := refusalBackupFiles(t, h.g.cfg.BackupDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("backup files changed: %v -> %v", before, after)
	}
}

func TestRefusalForeignHomeAnswersNotFound(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	b := refusalSnapshot(t, h, "alice", "alice data")
	before := refusalBackupFiles(t, h.g.cfg.BackupDir)
	vol := naming.Volume("alice", "default")
	h.docker.mu.Lock()
	h.docker.volumes[vol] = map[string]string{naming.LabelUser: "mallory"}
	h.docker.mu.Unlock()

	base := "workspaces/default/home/snapshots"
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, base},
		{http.MethodPost, base},
		{http.MethodGet, base + "/" + b.ID},
		{http.MethodDelete, base + "/" + b.ID},
		{http.MethodPost, base + "/" + b.ID + "/restore"},
		{http.MethodPut, base}, // wrong method: the owner check comes first
	} {
		code, body, _ := refusalDo(t, h, req.method, req.path, "alice")
		if code != http.StatusNotFound || !strings.Contains(body, "not found") || strings.Contains(body, b.ID) {
			t.Errorf("%s %s: want 404 not found, got %d %s", req.method, req.path, code, body)
		}
	}
	if after := refusalBackupFiles(t, h.g.cfg.BackupDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("backup files changed: %v -> %v", before, after)
	}
}

func TestRefusalHomeOwnerCheckFailureIs502(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	b := refusalSnapshot(t, h, "alice", "alice data")
	before := refusalBackupFiles(t, h.g.cfg.BackupDir)
	vol := naming.Volume("alice", "default")

	base := "workspaces/default/home/snapshots"
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, base},
		{http.MethodGet, base + "/" + b.ID},
		{http.MethodDelete, base + "/" + b.ID},
		{http.MethodPost, base + "/" + b.ID + "/restore"},
	} {
		h.docker.mu.Lock()
		h.docker.fail = map[string]int{"GET /volumes/" + vol: 1}
		h.docker.mu.Unlock()
		code, body, _ := refusalDo(t, h, req.method, req.path, "alice")
		if code != http.StatusBadGateway || !strings.Contains(body, "could not check the home") || strings.Contains(body, "alice data") {
			t.Errorf("%s %s: want 502, got %d %s", req.method, req.path, code, body)
		}
	}
	if after := refusalBackupFiles(t, h.g.cfg.BackupDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("backup files changed: %v -> %v", before, after)
	}
}

func TestRefusalHomeControlMethodsAndPaths(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	b := refusalSnapshot(t, h, "alice", "alice data")
	before := refusalBackupFiles(t, h.g.cfg.BackupDir)
	base := "workspaces/default/home/"

	for _, c := range []struct {
		method, path, allow string
	}{
		{http.MethodPost, "archive", "GET"},
		{http.MethodPut, "archive", "GET"},
		{http.MethodDelete, "archive", "GET"},
		{http.MethodPut, "snapshots", "GET, POST"},
		{http.MethodDelete, "snapshots", "GET, POST"},
		{http.MethodPatch, "snapshots", "GET, POST"},
	} {
		code, _, hdr := refusalDo(t, h, c.method, base+c.path, "alice")
		if code != http.StatusMethodNotAllowed || hdr.Get("Allow") != c.allow {
			t.Errorf("%s %s: want 405 Allow %q, got %d %q", c.method, c.path, c.allow, code, hdr.Get("Allow"))
		}
	}

	for _, c := range []struct{ method, path string }{
		{http.MethodGet, ""},
		{http.MethodGet, "other"},
		{http.MethodGet, "archive/x"},
		{http.MethodGet, "snapshots/" + b.ID + "/restore"},    // restore is POST only
		{http.MethodPut, "snapshots/" + b.ID},                 // no such method on one snapshot
		{http.MethodPost, "snapshots/" + b.ID},                // restore needs the /restore suffix
		{http.MethodPost, "snapshots/" + b.ID + "/other"},     // unknown action
		{http.MethodPost, "snapshots/" + b.ID + "/restore/x"}, // too deep
		{http.MethodGet, "snapshots/" + b.ID + "/x/y"},
		{http.MethodGet, "snapshots/"}, // empty id
		{http.MethodGet, "snapshot"},
	} {
		code, body, _ := refusalDo(t, h, c.method, base+c.path, "alice")
		if code != http.StatusNotFound || strings.Contains(body, "alice data") {
			t.Errorf("%s %s: want 404, got %d %s", c.method, c.path, code, body)
		}
	}

	// Unknown workspaces have no home.
	for _, ws := range []string{"nope", ".."} {
		if code, body, _ := refusalDo(t, h, http.MethodGet, "workspaces/"+ws+"/home/snapshots", "alice"); !refusalRefused(code, body) {
			t.Errorf("workspace %q: want a refusal, got %d %s", ws, code, body)
		}
	}
	if after := refusalBackupFiles(t, h.g.cfg.BackupDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("backup files changed: %v -> %v", before, after)
	}
}

func TestRefusalControlArchivesWithoutBackups(t *testing.T) {
	h := newHarness(t, func(o *harnessOpts) {
		o.gateway = func(c *Config) { c.ControlKey = testControlKey }
	})
	if h.g.backups != nil {
		t.Fatal("setup: backups must be off")
	}
	code, body, _ := refusalDo(t, h, http.MethodGet, "user/archives", "alice")
	if code != http.StatusNotFound || !strings.Contains(body, errNoBackups.Error()) {
		t.Fatalf("archives without backups: want 404, got %d %s", code, body)
	}
	// The same refusal for the snapshot routes of a workspace.
	if code, _, _ := refusalDo(t, h, http.MethodGet, "workspaces/default/home/snapshots", "alice"); code != http.StatusNotFound {
		t.Fatalf("snapshots without backups: want 404, got %d", code)
	}
}

func TestRefusalControlWrongMethods(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	// The workspace list answers a wrong method with 405 and Allow: GET.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		code, _, hdr := refusalDo(t, h, m, "workspaces", "alice")
		if code != http.StatusMethodNotAllowed || hdr.Get("Allow") != "GET" {
			t.Errorf("%s workspaces: want 405 Allow GET, got %d %q", m, code, hdr.Get("Allow"))
		}
	}
	// user/* routes have no 405: another method falls through to 404.
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "user/archives"},
		{http.MethodDelete, "user/archives"},
		{http.MethodGet, "user/archive"},
		{http.MethodGet, "user/restore"},
		{http.MethodGet, "user/other"},
	} {
		if code, body, _ := refusalDo(t, h, c.method, c.path, "alice"); code != http.StatusNotFound {
			t.Errorf("%s %s: want 404, got %d %s", c.method, c.path, code, body)
		}
	}
}
