package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"termiplus/internal/naming"
	"termiplus/internal/sockproxy"
)

// sizeHarness has a persistent desktop with desktop_size_choice and a temporary
// one, both 1280x800, the control API and backups.
func sizeHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, func(o *harnessOpts) {
		dir := t.TempDir()
		o.gateway = func(c *Config) {
			c.ControlKey, c.BackupDir, c.MaxRunning = testControlKey, dir, 0
			c.Policies["default"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Desktop: true, DesktopSizeChoice: true}
			c.Policies["tmp"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Desktop: true, Storage: "ephemeral"}
		}
	})
}

func (h *harness) size(t *testing.T, method, ws, user, body string) (int, desktopSizeInfo, string) {
	t.Helper()
	code, raw := h.control(t, method, "workspaces/"+ws+"/desktop-size", testControlKey, user, body)
	var info desktopSizeInfo
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(raw), &info); err != nil {
			t.Fatal(err)
		}
	}
	return code, info, raw
}

func (h *harness) startDesktop(t *testing.T, user string) {
	t.Helper()
	if code, b := h.get(t, "/files/cwd", user, testAPIKey); code != 200 {
		t.Fatalf("start %s: %d %s", user, code, b)
	}
}

func (h *harness) assertSize(t *testing.T, user, size string) {
	t.Helper()
	env := h.env(t, naming.Container(user, "default"))
	if !slices.Contains(env, "OPEN_TERMINAL_DESKTOP_SIZE="+size) {
		t.Fatalf("%s: want %s, env %v", user, size, env)
	}
}

func (h *harness) configLabel(user string) string {
	c := h.ctr(naming.Container(user, "default"))
	v, _ := c.body["Labels"].(map[string]any)[naming.LabelConfig].(string)
	return v
}

func TestUserSizeRestartAndOtherUsers(t *testing.T) {
	h := sizeHarness(t)
	h.startDesktop(t, "alice")
	h.startDesktop(t, "bob")
	// Without a choice the hash is the one of the plain policy.
	plain := h.g.mgr.configHash(h.g.cfg.Policies["default"], "default")
	if got := h.configLabel("alice"); got != plain {
		t.Fatalf("hash changed without a choice: %s, want %s", got, plain)
	}
	creates := h.docker.creates

	// The same size changes nothing.
	code, info, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1280x800"}`)
	if code != 200 || info.Restarted || info.Chosen != "" || h.docker.creates != creates {
		t.Fatalf("same size: %d %s, creates %d", code, raw, h.docker.creates)
	}

	code, info, raw = h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`)
	want := desktopSizeInfo{Workspace: "default", Chosen: "1920x1080", Default: "1280x800", Size: "1920x1080", Restarted: true}
	if code != 200 || info != want || h.docker.creates != creates+1 {
		t.Fatalf("change: %d %s, creates %d", code, raw, h.docker.creates)
	}
	h.assertSize(t, "alice", "1920x1080")
	if !h.ctr(naming.Container("alice", "default")).running {
		t.Fatal("not restarted")
	}
	// The next request keeps the container, and bob is not touched.
	h.startDesktop(t, "alice")
	h.startDesktop(t, "bob")
	h.assertSize(t, "bob", "1280x800")
	if h.docker.creates != creates+1 || h.configLabel("bob") != plain {
		t.Fatalf("other user affected or recreated again: creates %d", h.docker.creates)
	}
	if _, info, _ := h.size(t, http.MethodGet, "default", "bob", ""); info.Chosen != "" || info.Size != "1280x800" {
		t.Fatalf("bob: %+v", info)
	}

	// Back to the default removes the entry and gives the old hash.
	code, info, raw = h.size(t, http.MethodPost, "default", "alice", `{"size":"1280x800"}`)
	if code != 200 || info.Chosen != "" || !info.Restarted || h.configLabel("alice") != plain {
		t.Fatalf("default: %d %s", code, raw)
	}
}

func TestUserSizeStoppedWorkspaceIsOnlyStored(t *testing.T) {
	h := sizeHarness(t)
	// No container at all.
	if code, info, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`); code != 200 || info.Restarted || h.docker.creates != 0 {
		t.Fatalf("%d %s, creates %d", code, raw, h.docker.creates)
	}
	h.startDesktop(t, "alice")
	h.assertSize(t, "alice", "1920x1080")
	h.stopBehindGateway(naming.Container("alice", "default"))
	starts := h.docker.starts
	code, info, raw := h.size(t, http.MethodDelete, "default", "alice", "")
	if code != 200 || info.Restarted || info.Chosen != "" || h.docker.starts != starts {
		t.Fatalf("%d %s, starts %d", code, raw, h.docker.starts)
	}
	h.startDesktop(t, "alice")
	h.assertSize(t, "alice", "1280x800")
}

func TestUserSizeFailedRestartKeepsSetting(t *testing.T) {
	h := sizeHarness(t)
	h.startDesktop(t, "alice")
	h.failNext("POST /containers/create", 1)
	code, _, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"2560x1440"}`)
	if code != http.StatusBadGateway || !strings.Contains(raw, "the new size is saved") {
		t.Fatalf("%d %s", code, raw)
	}
	if got := h.g.mgr.sizes.get("alice", "default"); got != "2560x1440" {
		t.Fatalf("stored %q", got)
	}
	h.startDesktop(t, "alice")
	h.assertSize(t, "alice", "2560x1440")
}

func TestUserSizeRefusals(t *testing.T) {
	h := sizeHarness(t)
	for _, c := range []struct {
		method, ws, key, user, body string
		want                        int
	}{
		{http.MethodPost, "default", "", "alice", `{"size":"1920x1080"}`, 401},
		{http.MethodPost, "default", testAPIKey, "alice", `{"size":"1920x1080"}`, 401},
		{http.MethodPost, "default", testControlKey, "", `{"size":"1920x1080"}`, 400},
		{http.MethodPost, "default", testControlKey, specUser, `{"size":"1920x1080"}`, 400},
		{http.MethodPost, "nope", testControlKey, "alice", `{"size":"1920x1080"}`, 404},
		{http.MethodPost, "tmp", testControlKey, "alice", `{"size":"1920x1080"}`, 400},
		{http.MethodGet, "tmp", testControlKey, "alice", "", 400},
		{http.MethodPost, "scratch", testControlKey, "alice", `{"size":"1920x1080"}`, 400},
		{http.MethodPost, "sysbox", testControlKey, "alice", `{"size":"1920x1080"}`, 400},
		{http.MethodPost, "default", testControlKey, "alice", `{"size":""}`, 400},
		{http.MethodPost, "default", testControlKey, "alice", `{}`, 400},
		{http.MethodPost, "default", testControlKey, "alice", `{"size":"800x600"}`, 400},
		{http.MethodPost, "default", testControlKey, "alice", `{"size":"1921x1080"}`, 400},
		{http.MethodPost, "default", testControlKey, "alice", `{"size":"1920x1080","user":"bob"}`, 400},
		{http.MethodPost, "default", testControlKey, "alice", `{"size":"1920x1080"} {}`, 400},
		{http.MethodPut, "default", testControlKey, "alice", `{"size":"1920x1080"}`, 405},
	} {
		if code, b := h.control(t, c.method, "workspaces/"+c.ws+"/desktop-size", c.key, c.user, c.body); code != c.want {
			t.Errorf("%+v: %d %s", c, code, b)
		}
	}
	if len(h.g.mgr.sizes.users) != 0 || h.docker.creates != 0 {
		t.Fatalf("refused requests changed something: %v", h.g.mgr.sizes.users)
	}
}

func TestUserSizeNeverForTemporaryOrSpec(t *testing.T) {
	h := sizeHarness(t)
	for _, c := range []struct{ user, policy string }{{"alice", "tmp"}, {specUser, "default"}} {
		h.g.mgr.sizes.users[c.user] = map[string]string{c.policy: "1920x1080"}
		pol := h.g.cfg.Policies[c.policy]
		pol.DesktopSizeChoice = true
		if got := h.g.mgr.userPolicy(c.user, c.policy, pol); got != pol {
			t.Errorf("%+v: %+v", c, got)
		}
	}
}

func TestUserSizeWithoutBackupDir(t *testing.T) {
	h := newHarness(t, func(o *harnessOpts) {
		o.gateway = func(c *Config) {
			c.ControlKey = testControlKey
			c.Policies["default"] = Policy{Runtime: "runsc", MemoryMB: 1, CPUs: 1, Pids: 1, Desktop: true, DesktopSizeChoice: true}
		}
	})
	if code, _, raw := h.size(t, http.MethodGet, "default", "alice", ""); code != 404 {
		t.Fatalf("%d %s", code, raw)
	}
	if _, body := h.get(t, "/openapi.json", "alice", testAPIKey); !strings.Contains(body, "returns 1280x800 screenshots") {
		t.Fatalf("schema: %s", body)
	}
}

func TestUserSizeArchiveRemovesEntries(t *testing.T) {
	h := sizeHarness(t)
	for _, user := range []string{"alice", "bob"} {
		if code, _, raw := h.size(t, http.MethodPost, "default", user, `{"size":"1920x1080"}`); code != 200 {
			t.Fatal(raw)
		}
	}
	if code, b := h.control(t, http.MethodPost, "user/archive", testControlKey, "alice", ""); code != 200 {
		t.Fatalf("archive: %d %s", code, b)
	}
	if h.g.mgr.sizes.get("alice", "default") != "" || h.g.mgr.sizes.get("bob", "default") != "1920x1080" {
		t.Fatalf("entries: %v", h.g.mgr.sizes.users)
	}
}

func TestUserSizeSchemaAndPrompt(t *testing.T) {
	h := sizeHarness(t)
	if code, _, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`); code != 200 {
		t.Fatal(raw)
	}
	// Users choose the size of "default": its schema names none, although it
	// comes from the spec container.
	code, body := h.get(t, "/openapi.json", "alice", testAPIKey)
	if code != 200 || !strings.Contains(body, "Use the pixel size of the latest screenshot; the system prompt names the size of this desktop") || !strings.Contains(body, "Example only, for a 1600x900 screenshot") {
		t.Fatalf("schema: %d %s", code, body)
	}
	if strings.Contains(body, "1280") || strings.Contains(body, "1920") {
		t.Fatalf("schema names a size: %s", body)
	}
	// A temporary desktop keeps the fixed numbers, also with a shared spec
	// container.
	if _, body := h.get(t, "/p/tmp/openapi.json", "alice", testAPIKey); !strings.Contains(body, "returns 1280x800 screenshots") {
		t.Fatalf("tmp schema: %s", body)
	}

	for user, size := range map[string]string{"alice": "1920x1080", "bob": "1280x800"} {
		code, body := h.get(t, "/system", user, testAPIKey)
		var out struct {
			Prompt string
			Kept   json.Number
		}
		if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil {
			t.Fatalf("%s: %d %s", user, code, body)
		}
		w, _, _ := strings.Cut(size, "x")
		n, _ := strconv.Atoi(w)
		if !strings.HasPrefix(out.Prompt, "base prompt\n\n") || !strings.Contains(out.Prompt, size+" pixels") ||
			!strings.Contains(out.Prompt, "x=0.."+strconv.Itoa(n-1)) || !strings.Contains(out.Prompt, "round(u*"+w+"/1000)") ||
			out.Kept != "12345678901234567" {
			t.Errorf("%s: %s", user, body)
		}
	}
	// The spec user's answer is untouched.
	if _, body := h.get(t, "/system", "", testAPIKey); strings.Contains(body, "pixels") {
		t.Fatalf("spec: %s", body)
	}
}

func TestDesktopScreenPassesUnexpectedBodies(t *testing.T) {
	big := `{"prompt":"` + strings.Repeat("a", schemaLimit) + `"}`
	for name, c := range map[string]struct {
		status         int
		encoding, body string
	}{
		"not JSON":   {200, "", "hello"},
		"array":      {200, "", `["prompt"]`},
		"null":       {200, "", `null`},
		"no prompt":  {200, "", `{"other":"x"}`},
		"null value": {200, "", `{"prompt":null}`},
		"number":     {200, "", `{"prompt":5}`},
		"trailing":   {200, "", `{"prompt":"a"}{}`},
		"too large":  {200, "", big},
		"compressed": {200, "gzip", `{"prompt":"a"}`},
		"error":      {500, "", `{"prompt":"a"}`},
	} {
		r := &http.Response{StatusCode: c.status, Header: http.Header{"Etag": {"old"}, "Content-Length": {strconv.Itoa(len(c.body))}}, Body: io.NopCloser(strings.NewReader(c.body))}
		if c.encoding != "" {
			r.Header.Set("Content-Encoding", c.encoding)
		}
		if err := describeDesktopScreen(r, "1920x1080"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if string(got) != c.body || r.Header.Get("Etag") != "old" || r.Header.Get("Content-Length") != strconv.Itoa(len(c.body)) {
			t.Errorf("%s: altered", name)
		}
	}
	r := &http.Response{StatusCode: 200, Header: http.Header{"Etag": {"old"}}, Body: io.NopCloser(strings.NewReader(`{"prompt":""}`))}
	if err := describeDesktopScreen(r, "1920x1080"); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r.Body)
	if !bytes.HasPrefix(got, []byte(`{"prompt":"The screen`)) || r.Header.Get("Etag") != "" || r.Header.Get("Content-Length") != strconv.Itoa(len(got)) {
		t.Fatalf("%s %v", got, r.Header)
	}
}

func TestDesktopSizeStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, settingsDirName, desktopSizesName)
	s := openDesktopSizes(dir)
	for _, c := range []struct{ user, size string }{{"alice", "1920x1080"}, {"bob", "2560x1440"}} {
		if err := s.set(c.user, "default", c.size); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", info, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
		t.Fatalf("temp files left: %v", left)
	}
	again := openDesktopSizes(dir)
	if again.get("alice", "default") != "1920x1080" || again.get("bob", "default") != "2560x1440" || again.get("alice", "other") != "" {
		t.Fatalf("reload: %v", again.users)
	}
	if err := again.removeUser("alice"); err != nil || openDesktopSizes(dir).get("alice", "default") != "" {
		t.Fatalf("remove: %v", err)
	}
	for _, bad := range []struct{ user, policy, size string }{
		{"alice", "default", "800x600"}, {"a/b", "default", "1920x1080"}, {specUser, "default", "1920x1080"}, {"alice", "../x", "1920x1080"},
	} {
		if err := again.set(bad.user, bad.policy, bad.size); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}

	for i := len(again.users); i < maxDesktopSizeEntries; i++ {
		again.users["u"+strconv.Itoa(i)] = map[string]string{"default": "1920x1080"}
	}
	if err := again.set("one-more", "default", "1920x1080"); err != errSizesFull || again.get("one-more", "default") != "" {
		t.Fatalf("bound: %v", err)
	}
}

func TestDesktopSizeStoreBrokenFile(t *testing.T) {
	for name, content := range map[string]string{
		"not JSON":      "nonsense",
		"unknown field": `{"version":1,"users":{},"x":1}`,
		"version":       `{"version":2,"users":{}}`,
		"trailing":      `{"version":1,"users":{}}{}`,
		"size":          `{"version":1,"users":{"alice":{"default":"1x1"}}}`,
		"empty size":    `{"version":1,"users":{"alice":{"default":""}}}`,
		"user":          `{"version":1,"users":{"a/b":{"default":"1920x1080"}}}`,
		"policy":        `{"version":1,"users":{"alice":{"A":"1920x1080"}}}`,
		"too large":     `{"version":1,"users":{}}` + strings.Repeat(" ", maxDesktopSizeFile),
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, settingsDirName, desktopSizesName)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		s := openDesktopSizes(dir)
		if !s.broken || s.get("alice", "default") != "" {
			t.Errorf("%s: accepted", name)
		}
		if err := s.set("alice", "default", "1920x1080"); err != errSizesBroken {
			t.Errorf("%s: set: %v", name, err)
		}
		_ = s.removeUser("alice")
		if got, _ := os.ReadFile(path); string(got) != content {
			t.Errorf("%s: file overwritten", name)
		}
	}
}

// The gateway starts with a damaged file, and the backup store does not see
// the settings directory.
func TestDesktopSizeBrokenFileKeepsGatewayRunning(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, settingsDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, settingsDirName, desktopSizesName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(o *harnessOpts) {
		o.gateway = func(c *Config) {
			c.ControlKey, c.BackupDir = testControlKey, dir
			c.Policies["default"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Desktop: true, DesktopSizeChoice: true}
		}
	})
	h.startDesktop(t, "alice")
	h.assertSize(t, "alice", "1280x800")
	if code, _, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`); code != http.StatusConflict {
		t.Fatalf("%d %s", code, raw)
	}
	if _, err := h.g.backups.list(settingsDirName, naming.Volume("alice", "default")); err == nil {
		t.Fatal("settings listed as a backup kind")
	}
}

func TestDesktopSizeChoiceNeedsPersistentDesktop(t *testing.T) {
	for name, pol := range map[string]Policy{
		"no desktop": {DesktopSizeChoice: true},
		"temporary":  {Desktop: true, DesktopSizeChoice: true, Storage: "ephemeral"},
	} {
		pol.Runtime, pol.MemoryMB, pol.CPUs, pol.Pids = "runsc", 1, 1, 1
		_, err := New(Config{APIKey: testAPIKey, KeySecret: testKeySecret, Policies: map[string]Policy{"default": pol}})
		if err == nil || !strings.Contains(err.Error(), "desktop_size_choice needs a persistent desktop") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Switching the field off ignores the stored choice and keeps the config hash
// of a workspace without one; switching it on applies the choice again.
func TestUserSizeChoiceSwitchedOff(t *testing.T) {
	h := sizeHarness(t)
	h.startDesktop(t, "bob")
	if code, _, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`); code != 200 {
		t.Fatal(raw)
	}
	on := h.g.cfg.Policies["default"]
	off := on
	off.DesktopSizeChoice = false
	if h.g.mgr.configHash(on, "default") != h.g.mgr.configHash(off, "default") {
		t.Fatal("the field is part of the config hash")
	}
	set := func(pol Policy) { h.g.cfg.Policies["default"] = pol } // same map as the manager's

	set(off)
	h.startDesktop(t, "alice")
	h.assertSize(t, "alice", "1280x800")
	code, _, raw := h.size(t, http.MethodGet, "default", "alice", "")
	if code != http.StatusBadRequest || !strings.Contains(raw, "desktop_size_choice") {
		t.Fatalf("%d %s", code, raw)
	}
	if _, body := h.get(t, "/openapi.json", "alice", testAPIKey); !strings.Contains(body, "returns 1280x800 screenshots") {
		t.Fatalf("schema: %s", body)
	}

	set(on)
	h.g.mgr.invalidate(naming.Container("alice", "default"))
	h.startDesktop(t, "alice")
	h.assertSize(t, "alice", "1920x1080")
}

// A removal or archive that arrives between the decision to restart and the
// restart waits for it, so the restart cannot bring anything back.
func TestUserSizeRestartDoesNotUndoRemoval(t *testing.T) {
	for _, c := range []struct {
		name, method, path string
		status             int
		homeGone           bool
	}{
		{"remove", http.MethodDelete, "sessions/" + naming.Container("alice", "default"), http.StatusNoContent, false},
		{"archive", http.MethodPost, "user/archive", http.StatusOK, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := archiveSizeHarness(t)
			h.startDesktop(t, "alice")
			done := make(chan int, 1)
			early := false
			sizeRestartHook = func() {
				go func() {
					// t.Fatal in control ends this goroutine: still report.
					code := 0
					defer func() { done <- code }()
					code, _ = h.control(t, c.method, c.path, testControlKey, "alice", "")
				}()
				select {
				case code := <-done:
					early = true
					done <- code
				case <-time.After(300 * time.Millisecond):
				}
			}
			defer func() { sizeRestartHook = nil }()
			if code, _, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`); code != 200 {
				t.Fatal(raw)
			}
			select {
			case code := <-done:
				if code != c.status || early {
					t.Fatalf("status %d, ran before the restart: %t", code, early)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the removal did not finish")
			}
			if h.ctr(naming.Container("alice", "default")) != nil {
				t.Fatal("the workspace came back")
			}
			h.docker.mu.Lock()
			defer h.docker.mu.Unlock()
			if _, ok := h.docker.volumes[naming.Volume("alice", "default")]; ok == c.homeGone {
				t.Fatalf("home volume exists: %t", ok)
			}
		})
	}
}

// While a container is recreated it does not exist for a moment. A removal then
// waits for the lock and removes the new one.
func TestRemoveDuringRecreate(t *testing.T) {
	h := sizeHarness(t)
	h.startDesktop(t, "alice")
	name := naming.Container("alice", "default")
	l := h.g.mgr.lockFor(name)
	l.Lock()
	h.docker.mu.Lock()
	ct := h.docker.ctrs[name]
	delete(h.docker.ctrs, name)
	h.docker.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- h.g.mgr.remove(context.Background(), "alice", name) }()
	select {
	case err := <-done:
		l.Unlock()
		t.Fatalf("did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	h.docker.mu.Lock()
	h.docker.ctrs[name] = ct
	h.docker.mu.Unlock()
	l.Unlock()
	if err := <-done; err != nil || h.ctr(name) != nil {
		t.Fatalf("not removed: %v", err)
	}
}

func archiveSizeHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, func(o *harnessOpts) {
		dir := t.TempDir()
		o.rules = func(r *sockproxy.Rules) { r.AllowHomeRemove = true }
		o.gateway = func(c *Config) {
			c.ControlKey, c.BackupDir, c.AllowHomeRemove, c.MaxRunning = testControlKey, dir, true, 0
			c.Policies = map[string]Policy{"default": {Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256, Desktop: true, DesktopSizeChoice: true}}
		}
	})
}

// An archive whose sizes cannot be removed is incomplete; the retry succeeds,
// although the homes are gone by then.
func TestUserSizeArchiveFailsUntilSizesAreRemoved(t *testing.T) {
	h := archiveSizeHarness(t)
	h.startDesktop(t, "alice")
	if code, _, raw := h.size(t, http.MethodPost, "default", "alice", `{"size":"1920x1080"}`); code != 200 {
		t.Fatal(raw)
	}
	// A file where the directory was: nothing can be written there.
	dir := filepath.Dir(h.g.mgr.sizes.path)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, raw := h.control(t, http.MethodPost, "user/archive", testControlKey, "alice", "")
	var out struct {
		Detail string
		Homes  []ArchivedHome
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || code != http.StatusBadGateway ||
		!strings.Contains(out.Detail, "desktop sizes") || len(out.Homes) != 0 || strings.Contains(raw, dir) {
		t.Fatalf("%d %s", code, raw)
	}
	// Nothing was archived, so retries cannot fill the backup directory.
	if list, err := h.g.backups.list(kindArchived, naming.Volume("alice", "default")); err != nil || len(list) != 0 {
		t.Fatalf("archived: %v %v", list, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, raw := h.control(t, http.MethodPost, "user/archive", testControlKey, "alice", ""); code != http.StatusOK {
		t.Fatalf("retry: %d %s", code, raw)
	}
	if got := h.g.mgr.sizes.get("alice", "default"); got != "" {
		t.Fatalf("kept %q", got)
	}
}
