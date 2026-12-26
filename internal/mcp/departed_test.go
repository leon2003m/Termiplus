package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHomes is a HomeBackend that records the user-home calls and can fail
// them. By default it archives and removes the one home "default" and restores
// what it is asked to. It reuses the stub backend for everything else.
type fakeHomes struct {
	*StubDevBackend
	mu    sync.Mutex
	calls []string        // "<user id>:<action>"
	fail  map[string]bool // user ids whose UserHomes call fails
	// answer, when set, replaces the default behaviour.
	answer func(userID, action string, refs []ArchiveRef) (json.RawMessage, error)
	refs   [][]ArchiveRef // of the restore calls
}

func newFakeHomes() *fakeHomes {
	return &fakeHomes{StubDevBackend: NewStubDevBackend("https://gw.example"), fail: map[string]bool{}}
}

func (f *fakeHomes) UserHomes(_ context.Context, userID, action string, refs ...ArchiveRef) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, userID+":"+action)
	if f.fail[userID] {
		return nil, errors.New("gateway refused " + userID)
	}
	if action == "restore" {
		f.refs = append(f.refs, refs)
	}
	if f.answer != nil {
		return f.answer(userID, action, refs)
	}
	if action == "restore" {
		return restoreAnswer("restored", refs...), nil
	}
	return json.RawMessage(`{"homes":[{"home":"default","backup":"20261101T120000Z","removed":true}]}`), nil
}

func restoreAnswer(status string, refs ...ArchiveRef) json.RawMessage {
	homes := []map[string]string{}
	for _, r := range refs {
		homes = append(homes, map[string]string{"home": r.Home, "backup": r.Backup, "status": status})
	}
	raw, _ := json.Marshal(map[string]any{"homes": homes})
	return raw
}

func (f *fakeHomes) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeHomes) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// fakeDir is a Directory with a fixed user list.
type fakeDir struct {
	users    []DirUser
	usersErr error
	unlisted []DirUser        // exist, but are missing in the listing
	userErr  map[string]error // of the direct lookup, by id
}

func (d *fakeDir) Groups(context.Context) ([]DirGroup, error)             { return nil, nil }
func (d *fakeDir) Members(context.Context, string) ([]DirUser, error)     { return nil, nil }
func (d *fakeDir) UserGroups(context.Context, string) ([]DirGroup, error) { return nil, nil }
func (d *fakeDir) AddToGroup(context.Context, string, string) error       { return nil }
func (d *fakeDir) RemoveFromGroup(context.Context, string, string) error  { return nil }
func (d *fakeDir) Users(context.Context) ([]DirUser, error)               { return d.users, d.usersErr }
func (d *fakeDir) User(_ context.Context, id string) (*DirUser, error) {
	for _, u := range append(append([]DirUser{}, d.users...), d.unlisted...) {
		if u.ID == id {
			return &u, nil
		}
	}
	return nil, d.userErr[id]
}
func (d *fakeDir) FindUser(_ context.Context, name string) (*DirUser, error) {
	for _, u := range d.users {
		if strings.EqualFold(u.Username, name) {
			u := u
			return &u, nil
		}
	}
	return nil, nil
}

type departedFixture struct {
	s     *Server
	hb    *fakeHomes
	dir   *fakeDir
	store *DepartedStore
	path  string
	ids   *IdentityStore
	clock *time.Time
}

const departedAfter = 24 * time.Hour

func newDepartedFixture(t *testing.T) *departedFixture {
	t.Helper()
	hb := newFakeHomes()
	auth := NewStaticAuthenticator(map[string]Principal{
		"user-tok":  {UserID: "alice"},
		"admin-tok": {UserID: "carol", Roles: []string{RoleAdmin}},
	})
	dir := &fakeDir{users: []DirUser{
		{ID: "u-dave", Username: "dave", Enabled: true},
		{ID: "u-erin", Username: "erin", Enabled: false},
	}}
	path := filepath.Join(t.TempDir(), "departed.json")
	store, err := OpenDepartedStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	alog, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"), 0)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(auth, hb, "test").WithDirectory(dir, "").WithIdentities(ids).WithAuditLog(alog).WithDeparted(store, departedAfter)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s.departed.now = func() time.Time { return now }
	return &departedFixture{s: s, hb: hb, dir: dir, store: store, path: path, ids: ids, clock: &now}
}

func (f *departedFixture) advance(d time.Duration) { *f.clock = f.clock.Add(d) }

func (f *departedFixture) entry(sub string) *DepartedEntry {
	for _, e := range f.store.list() {
		if e.Subject == sub {
			e := e
			return &e
		}
	}
	return nil
}

func (f *departedFixture) check(t *testing.T) {
	t.Helper()
	if err := f.s.CheckDeparted(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCheckDepartedNotConfigured(t *testing.T) {
	if err := newTestServer().CheckDeparted(context.Background()); err == nil {
		t.Fatal("want an error when the cleanup is not configured")
	}
	// A server with a store but no directory is not configured either.
	s := newTestServer().WithDeparted(&DepartedStore{entries: map[string]*DepartedEntry{}}, time.Hour)
	if err := s.CheckDeparted(context.Background()); err == nil {
		t.Fatal("want an error without a directory")
	}
}

func TestCheckDepartedBackendWithoutHomes(t *testing.T) {
	store, _ := OpenDepartedStore(filepath.Join(t.TempDir(), "d.json"))
	s := newTestServer().WithDirectory(&fakeDir{}, "").WithDeparted(store, time.Hour)
	if err := s.CheckDeparted(context.Background()); err == nil {
		t.Fatal("want an error when the backend has no home support")
	}
}

func TestCheckDepartedDirectoryErrorChangesNothing(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t) // erin is recorded
	before := f.store.list()
	f.dir.usersErr = errors.New("keycloak down")
	f.dir.users = nil
	f.advance(2 * departedAfter)
	if err := f.s.CheckDeparted(context.Background()); err == nil {
		t.Fatal("want the directory error")
	}
	after := f.store.list()
	if len(after) != len(before) || after[0].ArchivedAt != nil {
		t.Fatalf("a failed listing must change nothing: %+v", after)
	}
	if len(f.hb.called()) != 0 {
		t.Fatalf("nothing may be archived: %v", f.hb.called())
	}
}

func TestCheckDepartedEmptyListingKeepsKnownSubjects(t *testing.T) {
	f := newDepartedFixture(t)
	if err := f.ids.Record("u-dave", "owui-dave"); err != nil {
		t.Fatal(err)
	}
	f.dir.users = nil
	if err := f.s.CheckDeparted(context.Background()); err == nil {
		t.Fatal("an empty listing must be an error")
	}
	if got := f.store.list(); len(got) != 0 {
		t.Fatalf("an empty listing must not mark anyone as deleted: %+v", got)
	}
}

func TestCheckDepartedDisabledWaitsThenArchives(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	e := f.entry("u-erin")
	if e == nil || e.Reason != "disabled" || e.Username != "erin" || !e.Since.Equal(*f.clock) {
		t.Fatalf("erin must be recorded as disabled: %+v", e)
	}
	if f.entry("u-dave") != nil {
		t.Fatal("an enabled user is not departed")
	}
	f.advance(departedAfter - time.Second)
	f.check(t)
	if e := f.entry("u-erin"); e.ArchivedAt != nil || len(f.hb.called()) != 0 {
		t.Fatalf("too early to archive: %+v %v", e, f.hb.called())
	}
	f.advance(time.Second)
	f.check(t)
	e = f.entry("u-erin")
	if e.ArchivedAt == nil || e.Error != "" || !e.ArchivedAt.Equal(*f.clock) {
		t.Fatalf("erin must be archived now: %+v", e)
	}
	if got := strings.Join(f.hb.called(), ","); got != "u-erin:archive" {
		t.Fatalf("calls: %s", got)
	}
	// An archived user is not archived again.
	f.hb.reset()
	f.advance(departedAfter)
	f.check(t)
	if len(f.hb.called()) != 0 {
		t.Fatalf("archived twice: %v", f.hb.called())
	}
}

func TestCheckDepartedDeletedSubject(t *testing.T) {
	f := newDepartedFixture(t)
	for sub, owui := range map[string]string{"u-dave": "owui-dave", "u-gone": "owui-gone"} {
		if err := f.ids.Record(sub, owui); err != nil {
			t.Fatal(err)
		}
	}
	f.check(t)
	e := f.entry("u-gone")
	if e == nil || e.Reason != "deleted" {
		t.Fatalf("a subject missing from the directory must be recorded as deleted: %+v", e)
	}
	if f.entry("u-dave") != nil {
		t.Fatal("dave is in the directory")
	}
	f.advance(departedAfter)
	f.check(t)
	// The archive goes to the Open WebUI id first, then to the subject.
	got := f.hb.called()
	want := "u-erin:archive,owui-gone:archive,u-gone:archive"
	if strings.Join(got, ",") != want {
		t.Fatalf("calls %v, want %s", got, want)
	}
}

func TestCheckDepartedArchiveFailureIsRetried(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	f.advance(departedAfter)
	f.hb.fail["u-erin"] = true
	f.check(t) // the round itself does not fail
	e := f.entry("u-erin")
	if e.ArchivedAt != nil || !strings.Contains(e.Error, "gateway refused") {
		t.Fatalf("a failed archive must record the error and stay open: %+v", e)
	}
	f.hb.fail["u-erin"] = false
	f.hb.reset()
	f.check(t)
	e = f.entry("u-erin")
	if e.ArchivedAt == nil || e.Error != "" {
		t.Fatalf("the retry must archive and clear the error: %+v", e)
	}
	if len(f.hb.called()) != 1 {
		t.Fatalf("calls: %v", f.hb.called())
	}
}

func TestCheckDepartedFailureOnOneIDStillTriesOthers(t *testing.T) {
	f := newDepartedFixture(t)
	if err := f.ids.Record("u-erin", "owui-erin"); err != nil {
		t.Fatal(err)
	}
	f.check(t)
	f.advance(departedAfter)
	f.hb.fail["owui-erin"] = true
	f.check(t)
	if got := strings.Join(f.hb.called(), ","); got != "owui-erin:archive,u-erin:archive" {
		t.Fatalf("both ids must be tried: %s", got)
	}
	if e := f.entry("u-erin"); e.ArchivedAt != nil || e.Error == "" {
		t.Fatalf("one failed id means not archived: %+v", e)
	}
}

func TestCheckDepartedReEnabledUser(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	// Enabled again before the archive: removed, no restore.
	f.dir.users[1].Enabled = true
	f.check(t)
	if f.entry("u-erin") != nil || len(f.hb.called()) != 0 {
		t.Fatalf("not archived yet: nothing to restore: %v", f.hb.called())
	}
	// Disabled, archived, enabled again: restore is called.
	f.dir.users[1].Enabled = false
	f.check(t)
	f.advance(departedAfter)
	f.check(t)
	f.hb.reset()
	f.dir.users[1].Enabled = true
	f.check(t)
	if f.entry("u-erin") != nil {
		t.Fatal("erin must leave the store")
	}
	if got := strings.Join(f.hb.called(), ","); got != "u-erin:restore" {
		t.Fatalf("calls: %s", got)
	}
	var rows []AuditEntry
	rows, err := f.s.auditLog.Read(AuditFilter{Tool: "manage_departed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 || rows[0].Actor != "termiplus" || rows[0].Args["action"] != "restore" || rows[0].Args["automatic"] != true {
		t.Fatalf("audit: %+v", rows)
	}
	if rows[1].Actor != "termiplus" || rows[1].Args["action"] != "archive" {
		t.Fatalf("audit: %+v", rows)
	}
}

func TestDepartedStorePersists(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	f.advance(departedAfter)
	f.check(t)
	again, err := OpenDepartedStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	got := again.list()
	if len(got) != 1 || got[0].Subject != "u-erin" || got[0].ArchivedAt == nil || got[0].Reason != "disabled" {
		t.Fatalf("reloaded: %+v", got)
	}
}

func TestDepartedStoreCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.json")
	if err := writeFileAtomic(path, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDepartedStore(path); err == nil || !strings.Contains(err.Error(), "departed store") {
		t.Fatalf("want a corrupt-store error, got %v", err)
	}
	// A path that cannot be read as a file is an error too.
	if _, err := OpenDepartedStore(t.TempDir()); err == nil {
		t.Fatal("a directory is not a store")
	}
}

func TestManageDepartedGates(t *testing.T) {
	f := newDepartedFixture(t)
	// Non-admin: denied for every action, nothing reaches the backend.
	for _, action := range []string{"list", "archive", "restore", "resolve"} {
		resp := consoleToolCall(t, f.s, "user-tok", "manage_departed", map[string]any{"action": action, "username": "erin", "_confirmed": true})
		if resp.Error == nil || resp.Error.Code != codeForbidden {
			t.Fatalf("%s as non-admin: %+v", action, resp.Error)
		}
	}
	// Admin: list needs no confirmation.
	var list struct {
		Departed     []DepartedEntry `json:"departed"`
		ArchiveAfter string          `json:"archive_after"`
	}
	result(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "list"}), &list)
	if list.ArchiveAfter != departedAfter.String() {
		t.Fatalf("archive_after = %q", list.ArchiveAfter)
	}
	// Archive and restore need confirmation.
	for _, action := range []string{"archive", "restore", "resolve"} {
		resp := consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": action, "username": "erin"})
		if resp.Error == nil || resp.Error.Code != codeConfirmRequired {
			t.Fatalf("%s without confirmation: %+v", action, resp.Error)
		}
	}
	// An unknown action is an error, also with confirmation.
	for _, a := range []map[string]any{{"action": "purge", "username": "erin", "_confirmed": true}, {"username": "erin"}} {
		if resp := consoleToolCall(t, f.s, "admin-tok", "manage_departed", a); resp.Error == nil || resp.Error.Code != codeForbidden {
			t.Fatalf("%v: %+v", a, resp.Error)
		}
	}
	if len(f.hb.called()) != 0 {
		t.Fatalf("refused calls reached the backend: %v", f.hb.called())
	}
}

func TestManageDepartedOnTheWire(t *testing.T) {
	f := newDepartedFixture(t)
	args := map[string]any{"action": "archive", "username": "erin"}
	// The model wire never reaches this console tool, even for an admin.
	if resp := toolCall(t, f.s, "admin-tok", "manage_departed", args); resp.Error == nil || resp.Error.Code != codeForbidden {
		t.Fatalf("model call: %+v", resp.Error)
	}
	if len(f.hb.called()) != 0 {
		t.Fatalf("unconfirmed archive reached the backend: %v", f.hb.called())
	}
}

func TestManageDepartedNotConfigured(t *testing.T) {
	s := newTestServer()
	text, isErr := toolText(t, consoleToolCall(t, s, "admin-tok", "manage_departed", map[string]any{"action": "list"}))
	if !isErr || !strings.Contains(text, "not configured") {
		t.Fatalf("got %q", text)
	}
}

func TestManageDepartedArchive(t *testing.T) {
	f := newDepartedFixture(t)
	// An enabled user is refused and nothing is archived.
	text, isErr := toolText(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "archive", "username": "dave", "_confirmed": true}))
	if !isErr || !strings.Contains(text, "still enabled") {
		t.Fatalf("got %q", text)
	}
	if len(f.hb.called()) != 0 || f.entry("u-dave") != nil {
		t.Fatalf("an enabled user must stay untouched: %v", f.hb.called())
	}
	// An unknown user and a bad name are refused.
	for _, name := range []string{"nobody", "a/../b"} {
		if _, isErr := toolText(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "archive", "username": name, "_confirmed": true})); !isErr {
			t.Fatalf("%q must be refused", name)
		}
	}
	// A disabled user is archived at once, before `after` elapses.
	var e DepartedEntry
	result(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "archive", "username": "erin", "_confirmed": true}), &e)
	if e.ArchivedAt == nil || e.Subject != "u-erin" {
		t.Fatalf("entry: %+v", e)
	}
	if got := strings.Join(f.hb.called(), ","); got != "u-erin:archive" {
		t.Fatalf("calls: %s", got)
	}
	rows, _ := f.s.auditLog.Read(AuditFilter{Tool: "manage_departed"})
	var system, admin bool
	for _, r := range rows {
		if r.Actor == "termiplus" && r.Outcome == "ok" && r.Args["action"] == "archive" && r.Args["automatic"] == false {
			system = true
		}
		if r.Actor == "carol" && r.Outcome == "ok" {
			admin = true
		}
	}
	if !system || !admin {
		t.Fatalf("audit rows: %+v", rows)
	}
}

func TestManageDepartedArchiveFailure(t *testing.T) {
	f := newDepartedFixture(t)
	f.hb.fail["u-erin"] = true
	text, isErr := toolText(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "archive", "username": "erin", "_confirmed": true}))
	if !isErr || !strings.Contains(text, "gateway refused") {
		t.Fatalf("got %q", text)
	}
	e := f.entry("u-erin")
	if e == nil || e.ArchivedAt != nil || e.Error == "" || e.Reason != "admin" {
		t.Fatalf("entry: %+v", e)
	}
}

func TestManageDepartedRestore(t *testing.T) {
	f := newDepartedFixture(t)
	f.check(t)
	f.advance(departedAfter)
	f.check(t)
	if e := f.entry("u-erin"); e == nil || e.ArchivedAt == nil {
		t.Fatal("setup: erin must be archived")
	}
	var out struct {
		Username string `json:"username"`
	}
	result(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "restore", "username": "erin", "_confirmed": true}), &out)
	if out.Username != "erin" || f.entry("u-erin") != nil {
		t.Fatalf("restore must remove the archived entry: %+v", out)
	}
	// A restore that fails keeps the entry.
	f.check(t)
	f.advance(departedAfter)
	f.check(t)
	f.hb.fail["u-erin"] = true
	if _, isErr := toolText(t, consoleToolCall(t, f.s, "admin-tok", "manage_departed", map[string]any{"action": "restore", "username": "erin", "_confirmed": true})); !isErr {
		t.Fatal("a failed restore must be an error")
	}
	if e := f.entry("u-erin"); e == nil || e.ArchivedAt == nil {
		t.Fatalf("a failed restore must keep the entry: %+v", e)
	}
}

func TestRunDepartedStopsWithContext(t *testing.T) {
	f := newDepartedFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.s.RunDeparted(ctx, time.Hour)
		close(done)
	}()
	deadline := time.After(5 * time.Second)
	for f.entry("u-erin") == nil {
		select {
		case <-deadline:
			t.Fatal("the first round did not run")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunDeparted did not stop")
	}
}

func TestRunDepartedLogsAndContinuesOnError(t *testing.T) {
	f := newDepartedFixture(t)
	f.dir.usersErr = errors.New("keycloak down")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.s.RunDeparted(ctx, time.Millisecond)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunDeparted did not stop")
	}
	if len(f.store.list()) != 0 {
		t.Fatal("a failing directory must not record anyone")
	}
}
