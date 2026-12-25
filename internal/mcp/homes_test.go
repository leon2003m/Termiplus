package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// scriptHomes lets a test choose the answers of the home calls. A nil hook
// falls back to the stub backend.
type scriptHomes struct {
	*StubDevBackend
	mu        sync.Mutex
	wipe      func() (json.RawMessage, error)
	reset     func() (json.RawMessage, error)
	snapshots func(action string, prune bool) (json.RawMessage, error)
	snapCalls []string // "<action> prune=<bool>"
}

func (b *scriptHomes) WipeHome(ctx context.Context, p Principal, id string) (json.RawMessage, error) {
	if b.wipe != nil {
		return b.wipe()
	}
	return b.StubDevBackend.WipeHome(ctx, p, id)
}

func (b *scriptHomes) ResetSession(ctx context.Context, p Principal, id string) (json.RawMessage, error) {
	if b.reset != nil {
		return b.reset()
	}
	return b.StubDevBackend.ResetSession(ctx, p, id)
}

func (b *scriptHomes) Snapshots(ctx context.Context, p Principal, ws, action, id string, prune bool) (json.RawMessage, error) {
	b.mu.Lock()
	b.snapCalls = append(b.snapCalls, action+" prune="+map[bool]string{true: "true", false: "false"}[prune])
	b.mu.Unlock()
	if b.snapshots != nil {
		return b.snapshots(action, prune)
	}
	return b.StubDevBackend.Snapshots(ctx, p, ws, action, id, prune)
}

// creates are the recorded create calls (the panel also lists snapshots).
func (b *scriptHomes) creates() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, c := range b.snapCalls {
		if strings.HasPrefix(c, "create") {
			out = append(out, c)
		}
	}
	return out
}

func newScriptServer() (*Server, *scriptHomes) {
	b := &scriptHomes{StubDevBackend: NewStubDevBackend("https://gw.example")}
	auth := NewStaticAuthenticator(map[string]Principal{
		"user-tok":    {UserID: "alice"},
		"persist-tok": {UserID: "bob", Roles: []string{RolePersist}},
		"admin-tok":   {UserID: "carol", Roles: []string{RoleAdmin, RolePersist}},
	})
	return NewServer(auth, b, "test"), b
}

// listOf answers "list" with n snapshots and a keep limit.
func listOf(n, keep int) func(string, bool) (json.RawMessage, error) {
	return func(action string, _ bool) (json.RawMessage, error) {
		if action != "list" {
			return json.RawMessage(`{"id":"20261101T120000Z"}`), nil
		}
		snaps := make([]map[string]any, n)
		for i := range snaps {
			snaps[i] = map[string]any{"id": "x"}
		}
		return json.Marshal(map[string]any{"snapshots": snaps, "keep": keep})
	}
}

func sessionsOf(t *testing.T, s *Server, tok string) (desk, scratch Session) {
	t.Helper()
	return seededSessions(t, s, tok)
}

func TestResetAndWipeNeedConfirmationForEveryRole(t *testing.T) {
	s, b := newScriptServer()
	for _, tok := range []string{"user-tok", "persist-tok", "admin-tok"} {
		desk, _ := sessionsOf(t, s, tok)
		for _, name := range []string{"reset_workspace", "wipe_home"} {
			resp := consoleToolCall(t, s, tok, name, map[string]any{"session_id": desk.ID})
			wantConfirmRequired(t, tok+" "+name, resp)
		}
	}
	if len(b.creates()) != 0 {
		t.Fatalf("unconfirmed calls reached the backend: %v", b.snapCalls)
	}
}

func TestResetWorkspaceOwnAndForeignSessions(t *testing.T) {
	s, _ := newScriptServer()
	_, scratch := sessionsOf(t, s, "persist-tok")
	adminDesk, _ := sessionsOf(t, s, "admin-tok")

	var out struct {
		Note string `json:"note"`
	}
	result(t, consoleToolCall(t, s, "persist-tok", "reset_workspace", map[string]any{"session_id": scratch.ID, "_confirmed": true}), &out)
	if !strings.Contains(out.Note, "Restarted") {
		t.Fatalf("note: %q", out.Note)
	}
	// Bob cannot reset carol's session, and an admin cannot reset bob's.
	for _, c := range []struct{ tok, id string }{{"persist-tok", adminDesk.ID}, {"admin-tok", scratch.ID}, {"persist-tok", "no-such-session"}, {"persist-tok", ""}} {
		text, isErr := toolText(t, consoleToolCall(t, s, c.tok, "reset_workspace", map[string]any{"session_id": c.id, "_confirmed": true}))
		if !isErr || !strings.Contains(text, "not found") && !strings.Contains(text, "no such") {
			t.Errorf("%s resets %q: want a not-found error, got %q", c.tok, c.id, text)
		}
	}
}

func TestResetWorkspaceErrors(t *testing.T) {
	s, b := newScriptServer()
	_, scratch := sessionsOf(t, s, "persist-tok")
	args := map[string]any{"session_id": scratch.ID, "_confirmed": true}

	b.reset = func() (json.RawMessage, error) { return nil, errors.New("gateway says no") }
	if text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "reset_workspace", args)); !isErr || !strings.Contains(text, "gateway says no") {
		t.Fatalf("got %q", text)
	}
	b.reset = func() (json.RawMessage, error) { return json.RawMessage(`[1]`), nil }
	if text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "reset_workspace", args)); !isErr || !strings.Contains(text, "unexpected answer") {
		t.Fatalf("got %q", text)
	}
}

func TestResetAndWipeNeedHomeBackend(t *testing.T) {
	s := newTestServer() // StubBackend has no home support
	for _, name := range []string{"reset_workspace", "wipe_home", "manage_snapshots"} {
		args := map[string]any{"session_id": "x", "workspace": "desk", "action": "list", "_confirmed": true}
		text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", name, args))
		if !isErr || !strings.Contains(text, "not available") {
			t.Errorf("%s: got %q", name, text)
		}
	}
}

func TestWipeHomeRules(t *testing.T) {
	s, b := newScriptServer()
	desk, scratch := sessionsOf(t, s, "persist-tok")
	adminDesk, _ := sessionsOf(t, s, "admin-tok")

	// A temporary sandbox has no home to wipe.
	text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "wipe_home", map[string]any{"session_id": scratch.ID, "_confirmed": true}))
	if !isErr || !strings.Contains(text, "no home") {
		t.Fatalf("temporary: %q", text)
	}
	// Someone else's session is refused before the backend is asked.
	if text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "wipe_home", map[string]any{"session_id": adminDesk.ID, "_confirmed": true})); !isErr || !strings.Contains(text, "not found") {
		t.Fatalf("foreign: %q", text)
	}
	if len(b.creates()) != 0 {
		t.Fatalf("a refused wipe took a snapshot: %v", b.snapCalls)
	}
	// Own persistent session: a snapshot is taken first and named in the note.
	var out struct {
		Note     string         `json:"note"`
		Snapshot map[string]any `json:"snapshot"`
	}
	result(t, consoleToolCall(t, s, "persist-tok", "wipe_home", map[string]any{"session_id": desk.ID, "_confirmed": true}), &out)
	id, _ := out.Snapshot["id"].(string)
	if id == "" || !strings.Contains(out.Note, id) || !strings.Contains(out.Note, "Factory reset") {
		t.Fatalf("wipe result: %+v", out)
	}
}

func TestWipeHomeGatewayAnswers(t *testing.T) {
	s, b := newScriptServer()
	desk, _ := sessionsOf(t, s, "persist-tok")
	args := map[string]any{"session_id": desk.ID, "_confirmed": true}
	for _, c := range []struct {
		name string
		err  error
		raw  string
		want string
	}{
		{"403 shows the gateway text", &gatewayError{method: "POST", status: http.StatusForbidden, detail: "factory reset is disabled"}, "", "factory reset is disabled"},
		{"other gateway errors keep their text", &gatewayError{method: "POST", status: http.StatusConflict, detail: "snapshot limit reached"}, "", "snapshot limit reached"},
		{"plain error", errors.New("boom"), "", "boom"},
		{"no snapshot id", nil, `{"snapshot":{}}`, "unexpected answer"},
		{"not json", nil, `nope`, "unexpected answer"},
	} {
		b.wipe = func() (json.RawMessage, error) { return json.RawMessage(c.raw), c.err }
		text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "wipe_home", args))
		if !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s: got %q", c.name, text)
		}
	}
}

func TestSnapshotsGate(t *testing.T) {
	s, _ := newScriptServer()
	s.WithEntitlements(&Entitlements{Default: "allow", Workspaces: map[string][]string{"desk": {RoleAdmin}}})
	bob := Principal{UserID: "bob", Roles: []string{RolePersist}}
	carol := Principal{UserID: "carol", Roles: []string{RoleAdmin}}
	cases := []struct {
		name    string
		p       Principal
		args    map[string]any
		confirm bool
		wantErr bool
	}{
		{"list", carol, map[string]any{"action": "list", "workspace": "desk"}, false, false},
		{"create", carol, map[string]any{"action": "create", "workspace": "desk"}, false, false},
		{"restore", carol, map[string]any{"action": "restore", "workspace": "desk"}, true, false},
		{"delete", carol, map[string]any{"action": "delete", "workspace": "desk"}, true, false},
		{"unknown action", carol, map[string]any{"action": "purge", "workspace": "desk"}, false, true},
		{"missing action", carol, map[string]any{"workspace": "desk"}, false, true},
		{"not entitled list", bob, map[string]any{"action": "list", "workspace": "desk"}, false, true},
		{"not entitled delete", bob, map[string]any{"action": "delete", "workspace": "desk"}, false, true},
		{"entitled elsewhere", bob, map[string]any{"action": "delete", "workspace": "other"}, true, false},
	}
	for _, c := range cases {
		confirm, err := s.snapshotsGate(c.p, c.args)
		if (err != nil) != c.wantErr || confirm != c.confirm {
			t.Errorf("%s: confirm=%v err=%v", c.name, confirm, err)
		}
	}
}

func TestManageSnapshotsRules(t *testing.T) {
	s, b := newScriptServer()
	// bob: list and create work on the persistent desk, with download links.
	var list struct {
		Snapshots []map[string]any `json:"snapshots"`
		Current   string           `json:"current_home_download_url"`
	}
	s.WithUIBase("https://ui.example")
	result(t, consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "desk"}), &list)
	if list.Current != "https://ui.example/ui/api/workspaces/desk/home/archive" {
		t.Fatalf("list: %+v", list)
	}
	var made struct {
		Note string `json:"note"`
		ID   string `json:"id"`
	}
	result(t, consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": "desk"}), &made)
	if made.ID == "" || !strings.Contains(made.Note, "Backup created for desk") {
		t.Fatalf("create: %+v", made)
	}
	// A temporary or unknown workspace is refused.
	for ws, want := range map[string]string{"default": "temporary", "nope": "unknown workspace"} {
		text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": ws}))
		if !isErr || !strings.Contains(text, want) {
			t.Errorf("%s: got %q", ws, text)
		}
	}
	// Restore and delete need confirmation; the stub then refuses them.
	for _, a := range []string{"restore", "delete"} {
		wantConfirmRequired(t, a, consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": a, "workspace": "desk", "snapshot_id": "20261101T120000Z"}))
	}
	// An answer that is not an object is an error.
	b.snapshots = func(string, bool) (json.RawMessage, error) { return json.RawMessage(`[]`), nil }
	if text, isErr := toolText(t, consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "desk"})); !isErr || !strings.Contains(text, "unexpected answer") {
		t.Fatalf("got %q", text)
	}
	// A denied workspace never reaches the backend.
	s.WithEntitlements(&Entitlements{Default: "allow", Workspaces: map[string][]string{"desk": {RoleAdmin}}})
	b.snapCalls = nil
	resp := consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": "desk"})
	if resp.Error == nil || resp.Error.Code != codeForbidden || len(b.snapCalls) != 0 {
		t.Fatalf("entitlement: %+v calls %v", resp.Error, b.snapCalls)
	}
}

func TestManageSnapshotsRestoreNote(t *testing.T) {
	for _, c := range []struct{ answer, want string }{
		{`{"restored":"x","restarted":true}`, "run again"},
		{`{"restored":"x","restarted":false}`, "could not be started again"},
		{`{"restored":"x"}`, "none was started"},
	} {
		s, b := newScriptServer()
		b.snapshots = func(string, bool) (json.RawMessage, error) { return json.RawMessage(c.answer), nil }
		var out struct {
			Note string `json:"note"`
		}
		result(t, consoleToolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "restore", "workspace": "desk", "snapshot_id": "20261101T120000Z", "_confirmed": true}), &out)
		if !strings.Contains(out.Note, c.want) {
			t.Errorf("%s: restore note %q lacks %q", c.answer, out.Note, c.want)
		}
	}
}

func TestSnapshotWouldPrune(t *testing.T) {
	s, b := newScriptServer()
	p := Principal{UserID: "bob"}
	create := map[string]any{"action": "create", "workspace": "desk"}
	for _, c := range []struct {
		name string
		snap func(string, bool) (json.RawMessage, error)
		args map[string]any
		want bool
	}{
		{"room left", listOf(2, 5), create, false},
		{"one below the limit", listOf(4, 5), create, false},
		{"at the limit", listOf(5, 5), create, true},
		{"over the limit", listOf(7, 5), create, true},
		{"limit unknown", listOf(1, 0), create, true},
		{"list fails", func(string, bool) (json.RawMessage, error) { return nil, errors.New("down") }, create, true},
		{"list is not json", func(string, bool) (json.RawMessage, error) { return json.RawMessage(`x`), nil }, create, true},
		{"list action never prunes", listOf(9, 5), map[string]any{"action": "list", "workspace": "desk"}, false},
		{"delete is gated elsewhere", listOf(9, 5), map[string]any{"action": "delete", "workspace": "desk"}, false},
	} {
		b.snapshots = c.snap
		if got := s.snapshotWouldPrune(context.Background(), p, c.args); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// Without a home backend the handler reports it; no confirmation is asked.
	if newTestServer().snapshotWouldPrune(context.Background(), p, create) {
		t.Error("a backend without homes must not ask for confirmation")
	}
}

// A create that would delete the oldest snapshot needs the human confirmation,
// and only then reaches the backend with prune set.
func TestSnapshotCreateAtLimitNeedsConfirmation(t *testing.T) {
	s, b := newScriptServer()
	b.snapshots = listOf(5, 5)
	args := map[string]any{"action": "create", "workspace": "desk"}
	wantConfirmRequired(t, "create at the limit", consoleToolCall(t, s, "persist-tok", "manage_snapshots", args))
	if len(b.creates()) != 0 {
		t.Fatalf("an unconfirmed create reached the backend: %v", b.snapCalls)
	}
	args["_confirmed"] = true
	consoleToolCall(t, s, "persist-tok", "manage_snapshots", args)
	if got := b.creates()[len(b.creates())-1]; got != "create prune=false" {
		t.Fatalf("confirmed create without _prune: %v", b.snapCalls)
	}
	args["_prune"] = true
	consoleToolCall(t, s, "persist-tok", "manage_snapshots", args)
	if got := b.creates()[len(b.creates())-1]; got != "create prune=true" {
		t.Fatalf("confirmed create with _prune: %v", b.snapCalls)
	}
	delete(args, "_prune")
	// With room left, create runs without confirmation and without prune.
	b.snapshots, b.snapCalls = listOf(1, 5), nil
	delete(args, "_confirmed")
	consoleToolCall(t, s, "persist-tok", "manage_snapshots", args)
	if got := b.creates()[len(b.creates())-1]; got != "create prune=false" {
		t.Fatalf("unconfirmed create: %v", b.snapCalls)
	}
	// A model call (_model) is never asked by confirmIf: the create runs unpruned.
	b.snapshots, b.snapCalls = listOf(5, 5), nil
	args["_model"] = true
	consoleToolCall(t, s, "persist-tok", "manage_snapshots", args)
	if got := b.creates()[len(b.creates())-1]; got != "create prune=false" {
		t.Fatalf("model create: %v", b.snapCalls)
	}
}

// gwRecord is one request the fake gateway saw.
type gwRecord struct{ method, uri, user, key string }

func fakeGateway(t *testing.T, status int, body string) (*GatewayBackend, *[]gwRecord) {
	t.Helper()
	var mu sync.Mutex
	var seen []gwRecord
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, gwRecord{r.Method, r.URL.RequestURI(), r.Header.Get("X-User-Id"), r.Header.Get("X-Control-Key")})
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(gw.Close)
	return NewGatewayBackend(gw.URL, "", "ctl-key", ""), &seen
}

func TestGatewayHomeCallsPathsAndIdentity(t *testing.T) {
	b, seen := fakeGateway(t, 200, `{"ok":true}`)
	ctx := context.Background()
	p := Principal{UserID: "bob"}
	if _, err := b.ResetSession(ctx, p, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.WipeHome(ctx, p, "s1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		action, id string
		prune      bool
	}{{"list", "", false}, {"create", "", false}, {"create", "", true}, {"restore", "20261101T120000Z", false}, {"delete", "20261101T120000Z-001", false}} {
		if _, err := b.Snapshots(ctx, p, "desk", c.action, c.id, c.prune); err != nil {
			t.Fatalf("%s: %v", c.action, err)
		}
	}
	for _, a := range []string{"archive", "restore", "list"} {
		if _, err := b.UserHomes(ctx, "u-1", a); err != nil {
			t.Fatalf("%s: %v", a, err)
		}
	}
	want := []string{
		"POST /control/v1/sessions/s1/reset",
		"POST /control/v1/sessions/s1/wipe-home",
		"GET /control/v1/workspaces/desk/home/snapshots",
		"POST /control/v1/workspaces/desk/home/snapshots",
		"POST /control/v1/workspaces/desk/home/snapshots?prune=1",
		"POST /control/v1/workspaces/desk/home/snapshots/20261101T120000Z/restore",
		"DELETE /control/v1/workspaces/desk/home/snapshots/20261101T120000Z-001",
		"POST /control/v1/user/archive",
		"POST /control/v1/user/restore",
		"GET /control/v1/user/archives",
	}
	if len(*seen) != len(want) {
		t.Fatalf("requests: %+v", *seen)
	}
	for i, r := range *seen {
		if r.method+" "+r.uri != want[i] || r.key != "ctl-key" {
			t.Errorf("request %d: %+v, want %s", i, r, want[i])
		}
		wantUser := "bob"
		if i >= 7 {
			wantUser = "u-1" // user-home calls act as the departed user
		}
		if r.user != wantUser {
			t.Errorf("request %d acts as %q, want %q", i, r.user, wantUser)
		}
	}
}

func TestGatewayHomeCallsValidateArguments(t *testing.T) {
	b, seen := fakeGateway(t, 200, `{}`)
	ctx := context.Background()
	p := Principal{UserID: "bob"}
	for _, bad := range []string{"", ".", "..", "a/b", "a?b", "a#b", "a%2fb", `a\b`} {
		if _, err := b.ResetSession(ctx, p, bad); err == nil {
			t.Errorf("ResetSession(%q) must fail", bad)
		}
		if _, err := b.WipeHome(ctx, p, bad); err == nil {
			t.Errorf("WipeHome(%q) must fail", bad)
		}
		if _, err := b.Snapshots(ctx, p, bad, "list", "", false); err == nil {
			t.Errorf("Snapshots workspace %q must fail", bad)
		}
	}
	for _, id := range []string{"", "x", "../etc", "20261101T120000Z/..", "20261101T120000Z-1", "2026110T120000Z"} {
		for _, action := range []string{"restore", "delete"} {
			if _, err := b.Snapshots(ctx, p, "desk", action, id, false); err == nil {
				t.Errorf("%s with id %q must fail", action, id)
			}
		}
	}
	if _, err := b.Snapshots(ctx, p, "desk", "purge", "", false); err == nil {
		t.Error("unknown snapshot action must fail")
	}
	if _, err := b.UserHomes(ctx, "u-1", "purge"); err == nil {
		t.Error("unknown user-home action must fail")
	}
	if len(*seen) != 0 {
		t.Fatalf("invalid calls reached the gateway: %+v", *seen)
	}
}

func TestGatewayHomeCallsReportErrors(t *testing.T) {
	b, _ := fakeGateway(t, http.StatusForbidden, `{"detail":"factory reset is disabled"}`)
	_, err := b.WipeHome(context.Background(), Principal{UserID: "bob"}, "s1")
	var ge *gatewayError
	if !errors.As(err, &ge) || ge.status != http.StatusForbidden || ge.detail != "factory reset is disabled" {
		t.Fatalf("got %v", err)
	}
	if _, err := b.Snapshots(context.Background(), Principal{UserID: "bob"}, "desk", "delete", "20261101T120000Z", false); err == nil {
		t.Fatal("a failed delete must be an error")
	}
	if _, err := b.UserHomes(context.Background(), "u-1", "archive"); err == nil {
		t.Fatal("a failed archive must be an error")
	}
}

func TestGatewayDeleteSnapshotAnswer(t *testing.T) {
	b, _ := fakeGateway(t, http.StatusNoContent, ``)
	raw, err := b.Snapshots(context.Background(), Principal{UserID: "bob"}, "desk", "delete", "20261101T120000Z", false)
	if err != nil || string(raw) != `{"deleted":"20261101T120000Z"}` {
		t.Fatalf("got %s %v", raw, err)
	}
}

func TestGatewayHomeDownload(t *testing.T) {
	b, seen := fakeGateway(t, 200, "tar-data")
	ctx := context.Background()
	p := Principal{UserID: "bob"}
	resp, err := b.HomeDownload(ctx, p, "desk", "")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = b.HomeDownload(ctx, p, "desk", "20261101T120000Z")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := (*seen)[0].uri + " " + (*seen)[1].uri; got != "/control/v1/workspaces/desk/home/archive /control/v1/workspaces/desk/home/snapshots/20261101T120000Z" {
		t.Fatalf("paths: %s", got)
	}
	if _, err := b.HomeDownload(ctx, p, "desk", "../x"); err == nil {
		t.Error("a bad snapshot id must fail")
	}
	if _, err := b.HomeDownload(ctx, p, "a/b", ""); err == nil {
		t.Error("a bad workspace must fail")
	}
	bad, _ := fakeGateway(t, http.StatusNotFound, `{"detail":"no home"}`)
	if _, err := bad.HomeDownload(ctx, p, "desk", ""); err == nil || !strings.Contains(err.Error(), "no home") {
		t.Fatalf("got %v", err)
	}
}
