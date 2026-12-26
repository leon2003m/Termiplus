package gateway

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"termiplus/internal/mcp"
	"termiplus/internal/naming"
	"termiplus/internal/sockproxy"
)

// End to end through MCP server -> gateway control API -> socket proxy ->
// fake dockerd: workspace reset, snapshots, and the
// departed-user cleanup.

func withBackups(t *testing.T, keep int, allowRemove bool) func(*harnessOpts) {
	dir := t.TempDir()
	return func(o *harnessOpts) {
		o.gateway = func(c *Config) {
			c.ControlKey = testControlKey
			c.BackupDir = dir
			c.SnapshotKeep = keep
			c.AllowHomeRemove = allowRemove
		}
		o.rules = func(r *sockproxy.Rules) { r.AllowHomeRemove = allowRemove }
	}
}

func newHomesChain(t *testing.T, opt func(*harnessOpts)) *mcpChain {
	t.Helper()
	h := newHarness(t, opt)
	auth := mcp.NewStaticAuthenticator(map[string]mcp.Principal{
		"alice-tok": {UserID: "alice"},
		"bob-tok":   {UserID: "bob", Roles: []string{mcp.RolePersist}},
		"root-tok":  {UserID: "root", Subject: "kc-root", Roles: []string{mcp.RoleAdmin}},
	})
	backend := mcp.NewGatewayBackend(h.gw.URL, "https://terminals.example", testControlKey, "")
	srv := mcp.NewServer(auth, backend, "test").WithUIBase("https://desk.example")
	return &mcpChain{h: h, srv: srv}
}

func (c *mcpChain) files(vol string) map[string]string {
	c.h.docker.mu.Lock()
	defer c.h.docker.mu.Unlock()
	out := map[string]string{}
	for k, v := range c.h.docker.files[vol] {
		out[k] = v
	}
	return out
}

func (c *mcpChain) setFiles(vol string, files map[string]string) {
	c.h.docker.mu.Lock()
	defer c.h.docker.mu.Unlock()
	c.h.docker.files[vol] = files
}

func (c *mcpChain) code(t *testing.T, token, tool string, args map[string]any) int {
	t.Helper()
	out := c.call(t, token, tool, args)
	if out.Error != nil {
		return out.Error.Code
	}
	if out.Result.IsError {
		return 1
	}
	return 0
}

func TestMCPResetWorkspace(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, false))
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"keep.txt": "1"})
	firstID := c.h.ctr(s.ID).id

	if code := c.code(t, "bob-tok", "reset_workspace", map[string]any{"session_id": s.ID}); code != -32010 {
		t.Fatalf("reset without confirmation: %d", code)
	}
	if code := c.code(t, "alice-tok", "reset_workspace", map[string]any{"session_id": s.ID, "_confirmed": true}); code != 1 {
		t.Fatalf("alice resetting bob's workspace: %d", code)
	}
	if c.h.ctr(s.ID).id != firstID {
		t.Fatal("container replaced without a valid reset")
	}
	var after map[string]any
	c.ok(t, "bob-tok", "reset_workspace", map[string]any{"session_id": s.ID, "_confirmed": true}, &after)
	ct := c.h.ctr(s.ID)
	if ct == nil || ct.id == firstID || !ct.running || after["running"] != true {
		t.Fatalf("reset should give a fresh running container: %+v %v", ct, after)
	}
	if c.files(vol)["keep.txt"] != "1" {
		t.Fatal("reset lost the home")
	}

	// A temporary sandbox is just removed.
	var e mcp.Session
	c.ok(t, "alice-tok", "request_session", map[string]any{"workspace": "scratch"}, &e)
	c.ok(t, "alice-tok", "reset_workspace", map[string]any{"session_id": e.ID, "_confirmed": true}, &after)
	if c.h.ctr(e.ID) != nil {
		t.Fatal("sandbox still there after reset")
	}
}

func TestMCPSnapshots(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, false))
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"a": "1"})

	var snap struct {
		ID          string `json:"id"`
		DownloadURL string `json:"download_url"`
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": "default"}, &snap)
	if snap.ID == "" || snap.DownloadURL != "https://desk.example/ui/api/workspaces/default/home/snapshots/"+snap.ID {
		t.Fatalf("snapshot: %+v", snap)
	}
	c.setFiles(vol, map[string]string{"a": "2", "b": "new"})

	for _, confirm := range []bool{false, true} {
		if code := c.code(t, "bob-tok", "manage_snapshots", map[string]any{"action": "restore", "workspace": "default", "snapshot_id": snap.ID, "_confirmed": confirm}); code != -32003 {
			t.Fatalf("model restore: %d", code)
		}
	}
	if code, body := c.console(t, "bob", "POST", "snapshots/default/"+snap.ID+"/restore", "", false); code != 200 {
		t.Fatalf("human restore: %d %s", code, body)
	}

	if f := c.files(vol); f["a"] != "1" || f["b"] != "new" {
		t.Fatalf("after restore: %v", f)
	}
	if !c.h.ctr(s.ID).running {
		t.Fatal("the workspace must run again after a restore")
	}

	// The download is the gzip'd tar of the home at snapshot time.
	hb := mcp.NewGatewayBackend(c.h.gw.URL, "", testControlKey, "")
	resp, err := hb.HomeDownload(context.Background(), mcp.Principal{UserID: "bob"}, "default", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	got := map[string]string{}
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		got[h.Name] = string(b)
	}
	resp.Body.Close()
	if got["user/a"] != "1" || got["user/b"] != "" {
		t.Fatalf("snapshot content: %v", got)
	}
	// Alice has no home there, and cannot reach bob's snapshot.
	if _, err := hb.HomeDownload(context.Background(), mcp.Principal{UserID: "alice"}, "default", snap.ID); err == nil {
		t.Fatal("alice downloaded bob's snapshot")
	}

	// A model create must never prune, even with a forged confirmation flag.
	for i := 0; i < 2; i++ {
		c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": "default"}, nil)
	}
	if code := c.code(t, "bob-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": "default", "_confirmed": true, "_prune": true, "prune": true}); code != 1 {
		t.Fatalf("model pruning not refused: %d", code)
	}

	var list struct {
		Snapshots []struct{ ID string } `json:"snapshots"`
		Current   string                `json:"current_home_download_url"`
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	if len(list.Snapshots) != 3 || list.Current != "https://desk.example/ui/api/workspaces/default/home/archive" {
		t.Fatalf("list: %+v", list)
	}
	found := false
	for _, x := range list.Snapshots {
		found = found || x.ID == snap.ID
	}
	if !found {
		t.Fatal("model create pruned the oldest snapshot")
	}
	if code := c.code(t, "bob-tok", "manage_snapshots", map[string]any{"action": "delete", "workspace": "default", "snapshot_id": snap.ID, "_confirmed": true}); code != -32003 {
		t.Fatalf("model delete: %d", code)
	}
	// The console without ?prune=<id> is refused with a 409 the page can act on.
	if code, body := c.console(t, "bob", "POST", "snapshots/default", "", false); code != 409 || !strings.Contains(body, "the backup limit is reached") {
		t.Fatalf("human create at the limit: %d %s", code, body)
	}
	oldest := list.Snapshots[len(list.Snapshots)-1].ID
	if oldest != snap.ID {
		t.Fatalf("oldest: %+v", list)
	}
	if code, body := c.console(t, "bob", "POST", "snapshots/default?prune=1", "", false); code != 409 {
		t.Fatalf("prune=1: %d %s", code, body)
	}
	if code, body := c.console(t, "bob", "POST", "snapshots/default?prune="+oldest, "", false); code != 200 {
		t.Fatalf("human prune: %d %s", code, body)
	}
	// A second yes for the same backup deletes nothing more.
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	before := fmt.Sprint(list.Snapshots)
	if code, body := c.console(t, "bob", "POST", "snapshots/default?prune="+oldest, "", false); code != 409 {
		t.Fatalf("second prune: %d %s", code, body)
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	if after := fmt.Sprint(list.Snapshots); after != before {
		t.Fatalf("second prune changed the list: %s -> %s", before, after)
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	for _, x := range list.Snapshots {
		if x.ID == snap.ID {
			t.Fatal("human confirmed create did not prune")
		}
	}
	if code, body := c.console(t, "bob", "DELETE", "snapshots/default/"+list.Snapshots[0].ID, "", false); code != 200 {
		t.Fatalf("human delete: %d %s", code, body)
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	if len(list.Snapshots) != 2 {
		t.Fatalf("after delete: %+v", list)
	}

	for _, bad := range []map[string]any{
		{"action": "create", "workspace": "scratch"},                                                // no home
		{"action": "restore", "workspace": "default", "snapshot_id": "../../x", "_confirmed": true}, // bad id
		{"action": "create", "workspace": "nope"},
	} {
		if code := c.code(t, "bob-tok", "manage_snapshots", bad); code == 0 {
			t.Errorf("%v accepted", bad)
		}
	}
}

// fakeDir is a Directory for the departed-user tests.
type fakeDir struct {
	mu    sync.Mutex
	users []mcp.DirUser
	fail  bool
}

func (f *fakeDir) set(id string, enabled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.users {
		if f.users[i].ID == id {
			f.users[i].Enabled = enabled
		}
	}
}

func (f *fakeDir) Groups(context.Context) ([]mcp.DirGroup, error)             { return nil, nil }
func (f *fakeDir) Members(context.Context, string) ([]mcp.DirUser, error)     { return nil, nil }
func (f *fakeDir) UserGroups(context.Context, string) ([]mcp.DirGroup, error) { return nil, nil }
func (f *fakeDir) AddToGroup(context.Context, string, string) error           { return nil }
func (f *fakeDir) RemoveFromGroup(context.Context, string, string) error      { return nil }
func (f *fakeDir) FindUser(_ context.Context, name string) (*mcp.DirUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.Username == name {
			u := u
			return &u, nil
		}
	}
	return nil, nil
}
func (f *fakeDir) User(_ context.Context, id string) (*mcp.DirUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == id {
			return &u, nil
		}
	}
	return nil, nil
}
func (f *fakeDir) Users(context.Context) ([]mcp.DirUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("keycloak down")
	}
	return append([]mcp.DirUser(nil), f.users...), nil
}

func TestDepartedUsers(t *testing.T) {
	opt := withBackups(t, 3, true)
	c := newHomesChain(t, opt)
	dir := &fakeDir{users: []mcp.DirUser{
		{ID: "kc-bob", Username: "bob", Enabled: true},
		{ID: "kc-dave", Username: "dave", Enabled: true},
		{ID: "kc-root", Username: "root", Enabled: true}, // the admin calling manage_departed
	}}
	ids, _ := mcp.OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
	_ = ids.Record("kc-bob", "bob")   // bob's workspaces belong to Open WebUI user "bob"
	_ = ids.Record("kc-erin", "erin") // erin was deleted from the directory
	store, err := mcp.OpenDepartedStore(filepath.Join(t.TempDir(), "departed.json"))
	if err != nil {
		t.Fatal(err)
	}
	audit, _ := mcp.OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"), 0)
	c.srv.WithDirectory(dir, "").WithIdentities(ids).WithDeparted(store, 20*time.Millisecond).WithAuditLog(audit)

	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"thesis.tex": "chapter 1"})

	ctx := context.Background()
	// A failing directory changes nothing.
	dir.fail = true
	if err := c.srv.CheckDeparted(ctx); err == nil {
		t.Fatal("directory error ignored")
	}
	dir.fail = false
	// Neither does an empty one (a misconfigured realm is not everyone leaving).
	saved := dir.users
	dir.users = nil
	if err := c.srv.CheckDeparted(ctx); err == nil {
		t.Fatal("empty listing accepted")
	}
	var none struct {
		Departed []mcp.DepartedEntry `json:"departed"`
	}
	if code, body := c.console(t, "root", "GET", "admin/departed", "", true); code != 200 {
		t.Fatalf("human departed list: %d %s", code, body)
	} else if err := json.Unmarshal([]byte(body), &none); err != nil {
		t.Fatal(err)
	}
	if len(none.Departed) != 0 {
		t.Fatalf("empty listing marked users departed: %+v", none.Departed)
	}
	dir.users = saved

	dir.set("kc-bob", false)
	if err := c.srv.CheckDeparted(ctx); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Departed []mcp.DepartedEntry `json:"departed"`
	}
	if code, body := c.console(t, "root", "GET", "admin/departed", "", true); code != 200 {
		t.Fatalf("human departed list: %d %s", code, body)
	} else if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, e := range list.Departed {
		reasons[e.Subject] = e.Reason
		if e.ArchivedAt != nil {
			t.Fatalf("archived before the grace period: %+v", e)
		}
	}
	if reasons["kc-bob"] != "disabled" || reasons["kc-erin"] != "deleted" || len(reasons) != 2 {
		t.Fatalf("departed: %v", reasons)
	}
	if c.h.ctr(s.ID) == nil {
		t.Fatal("workspace removed before the grace period")
	}

	time.Sleep(30 * time.Millisecond)
	// Bob is overdue now. An empty listing must not archive him: it would also
	// hide that he is enabled again.
	dir.users = nil
	if err := c.srv.CheckDeparted(ctx); err == nil {
		t.Fatal("empty listing accepted")
	}
	if c.h.ctr(s.ID) == nil || c.files(vol)["thesis.tex"] != "chapter 1" {
		t.Fatal("an empty listing archived an overdue user")
	}
	dir.users = saved
	if err := c.srv.CheckDeparted(ctx); err != nil {
		t.Fatal(err)
	}
	if c.h.ctr(s.ID) != nil || c.h.docker.volumes[vol] != nil {
		t.Fatal("bob's workspace and home should be archived away")
	}
	if code, body := c.console(t, "root", "GET", "admin/departed", "", true); code != 200 {
		t.Fatalf("human departed list: %d %s", code, body)
	} else if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	for _, e := range list.Departed {
		if e.Subject == "kc-bob" && (e.ArchivedAt == nil || e.Error != "") {
			t.Fatalf("bob: %+v", e)
		}
	}
	entries, _ := audit.Read(mcp.AuditFilter{Tool: "manage_departed"})
	if len(entries) == 0 || entries[0].Actor != "termiplus" {
		t.Fatalf("archiving must be in the audit log: %+v", entries)
	}

	// Bob comes back: his home is restored.
	dir.set("kc-bob", true)
	if err := c.srv.CheckDeparted(ctx); err != nil {
		t.Fatal(err)
	}
	if c.files(vol)["thesis.tex"] != "chapter 1" {
		t.Fatalf("home not restored: %v", c.files(vol))
	}

	// Admin tool: enabled users cannot be archived; non-admins see nothing.
	if code := c.code(t, "root-tok", "manage_departed", map[string]any{"action": "archive", "username": "dave", "_confirmed": true}); code != -32003 {
		t.Fatalf("model archiving an enabled user: %d", code)
	}
	if code := c.code(t, "bob-tok", "manage_departed", map[string]any{"action": "list"}); code != -32003 {
		t.Fatalf("non-admin: %d", code)
	}
	if code := c.code(t, "root-tok", "manage_departed", map[string]any{"action": "restore", "username": "bob"}); code != -32003 {
		t.Fatalf("model restore: %d", code)
	}

	// The archive file is a gzip'd tar of the home.
	var found bool
	_ = filepath.Walk(c.h.g.cfg.BackupDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && strings.Contains(p, "/archived/"+vol+"/") && strings.HasSuffix(p, ".tar.gz") {
			found = true
		}
		return nil
	})
	if !found {
		t.Fatal("no archive file")
	}
}

func TestMCPWipeHome(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, true))
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"precious.txt": "1"})
	firstID := c.h.ctr(s.ID).id

	if code := c.code(t, "bob-tok", "wipe_home", map[string]any{"session_id": s.ID}); code != -32010 {
		t.Fatalf("wipe without confirmation: %d", code)
	}
	if code := c.code(t, "alice-tok", "wipe_home", map[string]any{"session_id": s.ID, "_confirmed": true}); code != 1 {
		t.Fatalf("alice wiping bob's home: %d", code)
	}
	if c.files(vol)["precious.txt"] != "1" || c.h.ctr(s.ID).id != firstID {
		t.Fatal("refused wipe changed state")
	}

	var after map[string]any
	c.ok(t, "bob-tok", "wipe_home", map[string]any{"session_id": s.ID, "_confirmed": true}, &after)
	snap, _ := after["snapshot"].(map[string]any)
	snapID, _ := snap["id"].(string)
	if snapID == "" {
		t.Fatalf("no snapshot id in answer: %v", after)
	}
	ct := c.h.ctr(s.ID)
	if ct == nil || ct.id == firstID || !ct.running {
		t.Fatalf("wipe should give a fresh running container: %+v", ct)
	}
	if len(c.files(vol)) != 0 {
		t.Fatalf("home not empty after wipe: %v", c.files(vol))
	}
	// The snapshot taken first still holds the old home.
	var list struct {
		Snapshots []struct {
			ID string `json:"id"`
		} `json:"snapshots"`
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	if len(list.Snapshots) != 1 || list.Snapshots[0].ID != snapID {
		t.Fatalf("snapshots after wipe: %+v (want %s)", list.Snapshots, snapID)
	}
	c.h.docker.mu.Lock()
	_, haveVol := c.h.docker.volumes[vol]
	c.h.docker.mu.Unlock()
	if !haveVol {
		t.Fatal("fresh home volume was not recreated")
	}
}

func wipeErrText(t *testing.T, c *mcpChain, id string) string {
	t.Helper()
	out := c.call(t, "bob-tok", "wipe_home", map[string]any{"session_id": id, "_confirmed": true})
	if out.Error != nil || !out.Result.IsError {
		t.Fatalf("wipe must fail with a tool error: %+v", out)
	}
	return out.Result.Content[0].Text
}

func snapshotCount(t *testing.T, c *mcpChain) int {
	t.Helper()
	var list struct {
		Snapshots []json.RawMessage `json:"snapshots"`
	}
	c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "default"}, &list)
	return len(list.Snapshots)
}

// Without ALLOW_HOME_REMOVE the factory reset is refused before anything is
// stopped or snapshotted, with a message that names the setting.
func TestMCPWipeHomeDisabledRefusesUpFront(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, false))
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"precious.txt": "1"})
	firstID := c.h.ctr(s.ID).id
	stops := c.h.docker.stops

	msg := wipeErrText(t, c, s.ID)
	if !strings.Contains(msg, "factory reset is disabled") || !strings.Contains(msg, "ALLOW_HOME_REMOVE") || strings.Contains(msg, "terminal unavailable") {
		t.Fatalf("unclear refusal: %q", msg)
	}
	if n := snapshotCount(t, c); n != 0 {
		t.Fatalf("a refused wipe took %d snapshot(s)", n)
	}
	if c.h.docker.stops != stops || c.h.ctr(s.ID).id != firstID {
		t.Fatal("a refused wipe stopped or replaced the workspace")
	}
	assertRunning(t, c, s.ID)
	if c.files(vol)["precious.txt"] != "1" {
		t.Fatal("home changed")
	}
	// Repeated attempts must not use up retention slots either.
	_ = wipeErrText(t, c, s.ID)
	if n := snapshotCount(t, c); n != 0 {
		t.Fatalf("snapshots after a second refusal: %d", n)
	}
}

// The gateway believes the reset is allowed but the proxy refuses the volume
// removal: the user gets the same clear error, the workspace is running again
// and the snapshot already taken is kept and named.
func TestMCPWipeHomeProxyMismatch(t *testing.T) {
	opt := withBackups(t, 3, false)
	base := opt
	opt = func(o *harnessOpts) {
		base(o)
		prev := o.gateway
		o.gateway = func(c *Config) { prev(c); c.AllowHomeRemove = true }
	}
	c := newHomesChain(t, opt)
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"precious.txt": "1"})

	msg := wipeErrText(t, c, s.ID)
	if !strings.Contains(msg, "factory reset is disabled") || !strings.Contains(msg, "ALLOW_HOME_REMOVE") || !strings.Contains(msg, "snapshot") || strings.Contains(msg, "terminal unavailable") {
		t.Fatalf("unclear refusal: %q", msg)
	}
	if n := snapshotCount(t, c); n != 1 {
		t.Fatalf("the snapshot taken before the refusal should be kept: %d", n)
	}
	c.h.docker.mu.Lock()
	_, haveVol := c.h.docker.volumes[vol]
	c.h.docker.mu.Unlock()
	if !haveVol || c.files(vol)["precious.txt"] != "1" {
		t.Fatal("home lost although the proxy refused the removal")
	}
	assertRunning(t, c, s.ID)
}

// The wipe must never run without its snapshot: with backups unconfigured, or
// a snapshot that cannot be taken, nothing is removed.
func TestMCPWipeHomeFailsClosed(t *testing.T) {
	cases := map[string]func(*harnessOpts){
		"no backups": func(o *harnessOpts) {
			o.gateway = func(c *Config) { c.ControlKey = testControlKey; c.AllowHomeRemove = true }
			o.rules = func(r *sockproxy.Rules) { r.AllowHomeRemove = true }
		},
		"snapshot limit reached": nil,
	}
	for name, opt := range cases {
		t.Run(name, func(t *testing.T) {
			if opt == nil {
				opt = withBackups(t, 1, true)
			}
			c := newHomesChain(t, opt)
			var s mcp.Session
			c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
			vol := naming.Volume("bob", "default")
			c.setFiles(vol, map[string]string{"precious.txt": "1"})
			if name == "snapshot limit reached" {
				c.ok(t, "bob-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": "default"}, nil)
			}
			firstID := c.h.ctr(s.ID).id
			if code := c.code(t, "bob-tok", "wipe_home", map[string]any{"session_id": s.ID, "_confirmed": true}); code != 1 {
				t.Fatalf("wipe without a snapshot must fail: %d", code)
			}
			if name == "snapshot limit reached" {
				c.srv.WithHomeRemove(true)
				code, body := c.console(t, "bob", "POST", "sessions/"+s.ID+"/wipe-home", "", false)
				if code != 409 || !strings.Contains(body, "delete a backup first") {
					t.Fatalf("wipe at the limit: %d %s", code, body)
				}
			}
			if c.files(vol)["precious.txt"] != "1" {
				t.Fatal("home changed although the snapshot failed")
			}
			c.h.docker.mu.Lock()
			_, haveVol := c.h.docker.volumes[vol]
			c.h.docker.mu.Unlock()
			if !haveVol {
				t.Fatal("home volume deleted although the snapshot failed")
			}
			if ct := c.h.ctr(s.ID); ct == nil || ct.id != firstID {
				t.Fatal("container replaced although the snapshot failed")
			}
			assertRunning(t, c, s.ID)
		})
	}
}

// assertRunning checks that a refused wipe left the workspace running.
func assertRunning(t *testing.T, c *mcpChain, name string) {
	t.Helper()
	c.h.docker.mu.Lock()
	defer c.h.docker.mu.Unlock()
	if ct := c.h.docker.ctrs[name]; ct == nil || !ct.running {
		t.Fatalf("workspace %s left stopped by a refused wipe", name)
	}
}

// An export that fails after the workspaces were stopped must start them again.
func TestMCPWipeHomeExportFailureRestartsWorkspaces(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, true))
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	vol := naming.Volume("bob", "default")
	c.setFiles(vol, map[string]string{"precious.txt": "1"})
	c.h.failNext("GET /containers/"+naming.Archive("bob", "default")+"/archive", 1)
	if code := c.code(t, "bob-tok", "wipe_home", map[string]any{"session_id": s.ID, "_confirmed": true}); code != 1 {
		t.Fatalf("wipe with a failing export must fail: %d", code)
	}
	if c.files(vol)["precious.txt"] != "1" {
		t.Fatal("home changed although the export failed")
	}
	assertRunning(t, c, s.ID)
}

func TestMCPWipeHomeRejectsTemporary(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, true))
	var e mcp.Session
	c.ok(t, "alice-tok", "request_session", map[string]any{"workspace": "scratch"}, &e)
	if code := c.code(t, "alice-tok", "wipe_home", map[string]any{"session_id": e.ID, "_confirmed": true}); code != 1 {
		t.Fatalf("wipe of a temporary workspace: %d", code)
	}
	if c.h.ctr(e.ID) == nil {
		t.Fatal("temporary sandbox removed by a refused wipe")
	}
}

// The refusal that triggers recovery is often a cancelled request, so the
// restart must not reuse that context.
func TestRestartPoliciesSurvivesCancelledRequest(t *testing.T) {
	c := newHomesChain(t, withBackups(t, 3, true))
	var s mcp.Session
	c.ok(t, "bob-tok", "request_session", map[string]any{"workspace": "default", "persistent": true, "_confirmed": true}, &s)
	unlock, stopped, err := c.h.g.mgr.lockHomeTracked(context.Background(), "bob", "default")
	if err != nil || len(stopped) == 0 {
		t.Fatalf("lock: stopped=%v err=%v", stopped, err)
	}
	unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.h.g.mgr.restartPolicies(ctx, "bob", stopped)
	assertRunning(t, c, s.ID)
}

// A wipe that started finishes also when its client is gone: a browser on the
// Docker host loses its requests when the workspace stops.
func TestWipeFinishesAfterTheClientLeft(t *testing.T) {
	h := newHarness(t, withBackups(t, 3, true))
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != http.StatusOK {
		t.Fatalf("%d %s", code, b)
	}
	vol := naming.Volume("alice", "default")
	h.docker.mu.Lock()
	h.docker.files[vol] = map[string]string{"old": "file"}
	h.docker.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/control/v1/sessions/"+naming.Container("alice", "default")+"/wipe-home", nil).WithContext(ctx)
	r.Header.Set(controlKeyHeader, testControlKey)
	r.Header.Set("X-User-Id", "alice")
	w := httptest.NewRecorder()
	h.g.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("wipe: %d %s", w.Code, w.Body)
	}
	h.docker.mu.Lock()
	left := len(h.docker.files[vol])
	h.docker.mu.Unlock()
	if left != 0 {
		t.Errorf("%d files left after the wipe", left)
	}
	if _, list := h.control(t, http.MethodGet, "workspaces/default/home/snapshots", testControlKey, "alice", ""); !strings.Contains(list, `"id"`) {
		t.Errorf("no backup was made: %s", list)
	}
}

// A restore starts again what it stopped, and nothing else: a user without the
// persist role must not get a workspace from it.
func TestRestoreStartsOnlyWhatItStopped(t *testing.T) {
	const name = "default"
	for _, tc := range []struct {
		state, backup string
		code          int
		restarted     string // the JSON field, or "" when it must be absent
	}{
		{"running", "good", http.StatusOK, `"restarted":true`},
		{"stopped", "good", http.StatusOK, ""},
		{"absent", "good", http.StatusOK, ""},
		{"running", "not gzip", http.StatusBadGateway, ""},
		{"running", "broken tar", http.StatusBadGateway, ""},
		{"stopped", "broken tar", http.StatusBadGateway, ""},
		{"absent", "broken tar", http.StatusBadGateway, ""},
		{"running", "start fails", http.StatusOK, `"restarted":false`},
		{"running", "inspect fails", http.StatusBadGateway, ""},
	} {
		t.Run(tc.state+"/"+tc.backup, func(t *testing.T) {
			h := newHarness(t, withBackups(t, 3, false))
			if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != http.StatusOK {
				t.Fatalf("%d %s", code, b)
			}
			ctr, vol := naming.Container("alice", name), naming.Volume("alice", name)
			snaps := "workspaces/" + name + "/home/snapshots"
			code, body := h.control(t, http.MethodPost, snaps, testControlKey, "alice", "")
			var snap Backup
			if code != http.StatusCreated || json.Unmarshal([]byte(body), &snap) != nil {
				t.Fatalf("snapshot: %d %s", code, body)
			}
			if tc.backup == "not gzip" || tc.backup == "broken tar" {
				data := []byte("not gzip")
				if tc.backup == "broken tar" {
					var buf bytes.Buffer
					zw := gzip.NewWriter(&buf)
					_, _ = zw.Write(bytes.Repeat([]byte("x"), 1024))
					_ = zw.Close()
					data = buf.Bytes()
				}
				dir, err := h.g.backups.homeDir(kindSnapshot, vol)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, snap.ID+".tar.gz"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			h.docker.mu.Lock()
			switch tc.state {
			case "stopped":
				h.docker.ctrs[ctr].running = false
			case "absent":
				delete(h.docker.ctrs, ctr)
			}
			h.docker.files[vol] = map[string]string{"now": "1"}
			creates, starts := h.docker.creates, h.docker.starts
			h.docker.mu.Unlock()
			if tc.backup == "start fails" {
				h.failNext("POST /containers/"+ctr+"/start", 1)
			}
			if tc.backup == "inspect fails" {
				h.failNext("GET /containers/"+ctr+"/json", 1)
			}

			code, body = h.control(t, http.MethodPost, snaps+"/"+snap.ID+"/restore", testControlKey, "alice", "")
			if code != tc.code {
				t.Fatalf("restore: %d %s", code, body)
			}
			if tc.restarted == "" && strings.Contains(body, "restarted") || !strings.Contains(body, tc.restarted) {
				t.Errorf("answer %s, want %q", body, tc.restarted)
			}
			h.docker.mu.Lock()
			defer h.docker.mu.Unlock()
			ct := h.docker.ctrs[ctr]
			switch tc.state {
			case "running":
				if want := tc.backup != "start fails"; ct == nil || ct.running != want {
					t.Errorf("running after the restore must be %v", want)
				}
			case "stopped":
				if ct == nil || ct.running || h.docker.starts != starts {
					t.Error("a stopped workspace was started")
				}
			case "absent":
				// The archive helper is created, but never the workspace.
				if ct != nil || h.docker.starts != starts {
					t.Errorf("a workspace was created or started (creates %d -> %d)", creates, h.docker.creates)
				}
			}
			if code != http.StatusOK && h.docker.files[vol]["now"] != "1" {
				t.Errorf("home changed by a failed restore: %v", h.docker.files[vol])
			}
		})
	}
}

// The MCP server retries user/archive, so it stops with the client. Other
// changes finish, also user/restore, which is not retried.
func TestFinishPostSkipsUserArchive(t *testing.T) {
	for path, detached := range map[string]bool{
		"user/archive":                      false,
		"user/restore":                      true,
		"sessions/x/wipe-home":              true,
		"sessions/x/reset":                  true,
		"workspaces/default/home/snapshots": true,
	} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := httptest.NewRequest(http.MethodPost, controlPrefix+path, nil).WithContext(ctx)
		out, done := finishPost(r)
		if got := out.Context().Err() == nil; got != detached {
			t.Errorf("%s: detached %v, want %v", path, got, detached)
		}
		done()
	}
}

// A departure that fails between two homes loses nothing: the first home is
// removed, the second fails, the next attempt finishes, and the return restores
// both from the archives recorded in the two attempts.
func TestDepartedPartialArchiveRestoresEverything(t *testing.T) {
	base := withBackups(t, 3, true)
	c := newHomesChain(t, func(o *harnessOpts) {
		base(o)
		inner := o.gateway
		o.gateway = func(c *Config) {
			inner(c)
			c.Policies["work"] = Policy{Runtime: "runsc", MemoryMB: 1024, CPUs: 1, Pids: 256}
		}
	})
	dir := &fakeDir{users: []mcp.DirUser{{ID: "kc-bob", Username: "bob"}, {ID: "kc-root", Username: "root", Enabled: true}}}
	ids, _ := mcp.OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
	_ = ids.Record("kc-bob", "bob")
	path := filepath.Join(t.TempDir(), "departed.json")
	open := func() { // an MCP restart: the state comes from the file
		store, err := mcp.OpenDepartedStore(path)
		if err != nil {
			t.Fatal(err)
		}
		c.srv.WithDirectory(dir, "").WithIdentities(ids).WithDeparted(store, 0)
	}
	open()
	vols := map[string]string{}
	for _, home := range []string{"default", "work"} {
		if code, b := c.h.get(t, "/p/"+home+"/files/cwd", "bob", testAPIKey); code != http.StatusOK {
			t.Fatalf("start %s: %d %s", home, code, b)
		}
		vols[home] = naming.Volume("bob", home)
		c.setFiles(vols[home], map[string]string{"file": home})
	}
	exists := func(home string) bool {
		c.h.docker.mu.Lock()
		defer c.h.docker.mu.Unlock()
		return c.h.docker.volumes[vols[home]] != nil
	}
	ctx := context.Background()
	c.h.failNext("GET /containers/"+naming.Archive("bob", "work")+"/archive", 1)
	if err := c.srv.CheckDeparted(ctx); err != nil {
		t.Fatal(err)
	}
	if exists("default") || !exists("work") {
		t.Fatalf("setup: default exists %v, work exists %v", exists("default"), exists("work"))
	}
	open()
	if err := c.srv.CheckDeparted(ctx); err != nil {
		t.Fatal(err)
	}
	if exists("work") {
		t.Fatal("the second attempt did not finish")
	}
	open()
	dir.set("kc-bob", true)
	if err := c.srv.CheckDeparted(ctx); err != nil {
		t.Fatal(err)
	}
	for home, vol := range vols {
		if got := c.files(vol)["file"]; got != home {
			t.Errorf("home %s after the return: %q", home, got)
		}
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "kc-bob") {
		t.Errorf("the record must be closed: %s", data)
	}
}
