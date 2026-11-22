package mcp

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

// pruneRecorder records every prune flag a snapshot call reaches the backend with.
type pruneRecorder struct {
	*StubDevBackend
	mu     sync.Mutex
	prunes []bool
}

func (b *pruneRecorder) Snapshots(ctx context.Context, p Principal, workspace, action, id string, prune bool) (json.RawMessage, error) {
	if action == "create" {
		b.mu.Lock()
		b.prunes = append(b.prunes, prune)
		b.mu.Unlock()
	}
	return b.StubDevBackend.Snapshots(ctx, p, workspace, action, id, prune)
}

func newConfirmFixture(t *testing.T) (*Server, *pruneRecorder) {
	t.Helper()
	b := &pruneRecorder{StubDevBackend: NewStubDevBackend("https://gw.example")}
	auth := NewStaticAuthenticator(map[string]Principal{
		"persist-tok": {UserID: "bob", Roles: []string{RolePersist}},
		"admin-tok":   {UserID: "carol", Roles: []string{RoleAdmin, RolePersist}},
	})
	s := NewServer(auth, b, "test")
	if err := ConfigureStubServer(s); err != nil {
		t.Fatal(err)
	}
	return s, b
}

type confirmState struct {
	Sessions []Session        `json:"sessions"`
	Shares   []map[string]any `json:"shares"`
}

func panelState(t *testing.T, s *Server, tok string) confirmState {
	t.Helper()
	var st confirmState
	result(t, toolCall(t, s, tok, appToolName, nil), &st)
	return st
}

func seededSessions(t *testing.T, s *Server, tok string) (desk, scratch Session) {
	t.Helper()
	for _, x := range panelState(t, s, tok).Sessions {
		if x.Desktop {
			desk = x
		} else {
			scratch = x
		}
	}
	if desk.ID == "" || scratch.ID == "" {
		t.Fatal("stub should seed a desktop and a terminal session")
	}
	return desk, scratch
}

func wantConfirmRequired(t *testing.T, what string, resp rpcResp) {
	t.Helper()
	if resp.Error == nil || resp.Error.Code != codeConfirmRequired {
		t.Fatalf("%s: want %d, got %+v", what, codeConfirmRequired, resp.Error)
	}
}

// MCP-01: a model writes tool arguments, so "_confirmed": true in them is a
// forgery and must not run any gated action.
func TestForgedConfirmedArgumentIsIgnored(t *testing.T) {
	s, _ := newConfirmFixture(t)
	desk, scratch := seededSessions(t, s, "persist-tok")
	forged := map[string]map[string]any{
		"destroy_session": {"session_id": scratch.ID},
		"reset_workspace": {"session_id": scratch.ID},
		"wipe_home":       {"session_id": desk.ID},
		"request_session": {"workspace": "desk", "persistent": true},
	}
	if sharingCompiled {
		forged["share_desktop"] = map[string]any{"action": "create", "session_id": desk.ID}
	}
	before := panelState(t, s, "persist-tok")
	for name, args := range forged {
		for _, flag := range []any{true, "true", 1} {
			a := map[string]any{"_confirmed": flag, "_model": false}
			for k, v := range args {
				a[k] = v
			}
			wantConfirmRequired(t, name, toolCall(t, s, "persist-tok", name, a))
		}
	}
	after := panelState(t, s, "persist-tok")
	if len(after.Sessions) != len(before.Sessions) || len(after.Shares) != 0 {
		t.Fatalf("forged confirmation changed state: before %+v after %+v", before, after)
	}
	var snaps struct {
		Snapshots []any `json:"snapshots"`
	}
	result(t, toolCall(t, s, "persist-tok", "manage_snapshots", map[string]any{"action": "list", "workspace": desk.Workspace}), &snaps)
	if len(snaps.Snapshots) != 0 {
		t.Fatalf("forged wipe_home reached the backend: %+v", snaps)
	}
}

// Only exactly one header with the value "1", or the panel's _meta boolean,
// confirms.
func TestConfirmationHeaderMustBeExact(t *testing.T) {
	s, _ := newConfirmFixture(t)
	_, scratch := seededSessions(t, s, "persist-tok")
	args := map[string]any{"session_id": scratch.ID}
	params := map[string]any{"name": "destroy_session", "arguments": args}
	for _, vs := range [][]string{{"1", "1"}, {"1", "0"}, {"true"}, {"yes"}, {""}, {"0"}, {" 1"}} {
		resp := rpcWithHeaders(t, s, "persist-tok", "tools/call", params, map[string][]string{confirmHeader: vs})
		wantConfirmRequired(t, "header "+jsonString(vs), resp)
	}
	for _, meta := range []map[string]any{
		{confirmMetaKey: "true"},
		{confirmMetaKey: 1},
		{confirmMetaKey: false},
		{"confirmed": true},
		{"_confirmed": true},
	} {
		p := map[string]any{"name": "destroy_session", "arguments": args, "_meta": meta}
		wantConfirmRequired(t, "meta "+jsonString(meta), call(t, s, "persist-tok", "tools/call", p))
	}
	// Arguments cannot smuggle _meta either.
	p := map[string]any{"name": "destroy_session", "arguments": map[string]any{"session_id": scratch.ID, "_meta": map[string]any{confirmMetaKey: true}}}
	wantConfirmRequired(t, "_meta in arguments", call(t, s, "persist-tok", "tools/call", p))

	var out map[string]any
	result(t, confirmedToolCall(t, s, "persist-tok", "destroy_session", args), &out)
	if len(panelState(t, s, "persist-tok").Sessions) != 1 {
		t.Fatal("confirmed destroy did not run")
	}
}

func TestPanelMetaConfirms(t *testing.T) {
	s, _ := newConfirmFixture(t)
	_, scratch := seededSessions(t, s, "persist-tok")
	p := map[string]any{"name": "destroy_session", "arguments": map[string]any{"session_id": scratch.ID},
		"_meta": map[string]any{confirmMetaKey: true}}
	var out map[string]any
	result(t, call(t, s, "persist-tok", "tools/call", p), &out)
	if len(panelState(t, s, "persist-tok").Sessions) != 1 {
		t.Fatal("panel-confirmed destroy did not run")
	}
}

// A real confirmation still never opens console-only paths to the model.
func TestConfirmationNeverOpensConsolePaths(t *testing.T) {
	s, b := newConfirmFixture(t)
	desk, _ := seededSessions(t, s, "admin-tok")
	for _, action := range []string{"restore", "delete"} {
		resp := confirmedToolCall(t, s, "admin-tok", "manage_snapshots", map[string]any{"action": action, "workspace": desk.Workspace, "snapshot_id": "20260101T000000Z-001"})
		if resp.Error == nil || resp.Error.Code != codeForbidden {
			t.Fatalf("confirmed snapshot %s: want forbidden, got %+v", action, resp.Error)
		}
	}
	for _, name := range []string{"set_network_policy", "manage_user", "set_entitlements", "get_audit_log"} {
		resp := confirmedToolCall(t, s, "admin-tok", name, map[string]any{})
		if resp.Error == nil || resp.Error.Code != codeForbidden {
			t.Fatalf("confirmed %s: want forbidden, got %+v", name, resp.Error)
		}
	}
	// Fill the home to the keep limit, then a confirmed create must still not
	// prune: the model path never deletes snapshots.
	for i := 0; i < stubSnapshotKeep; i++ {
		var out map[string]any
		result(t, confirmedToolCall(t, s, "admin-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": desk.Workspace}), &out)
	}
	resp := confirmedToolCall(t, s, "admin-tok", "manage_snapshots", map[string]any{"action": "create", "workspace": desk.Workspace})
	if resp.Error != nil && resp.Error.Code != codeConfirmRequired {
		t.Fatalf("create at limit: %+v", resp.Error)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, prune := range b.prunes {
		if prune {
			t.Fatalf("model snapshot create %d asked the backend to prune", i)
		}
	}
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
