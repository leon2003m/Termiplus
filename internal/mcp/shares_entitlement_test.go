//go:build !noshare

package mcp

import (
	"strings"
	"testing"
)

// A desktop session outlives a change of entitlements. Once its owner has
// lost the workspace, share_desktop must refuse to create a new link to it.
func TestShareCreateNeedsCurrentEntitlement(t *testing.T) {
	auth := NewStaticAuthenticator(map[string]Principal{
		"before": {UserID: "alice", Roles: []string{RolePersist, "desk-group"}},
		"after":  {UserID: "alice", Roles: []string{RolePersist}},
	})
	s := NewServer(auth, NewStubDevBackend("https://gw.example"), "test")
	if err := ConfigureStubServer(s); err != nil {
		t.Fatal(err)
	}
	s.WithEntitlements(&Entitlements{Default: "allow", Workspaces: map[string][]string{"desk": {"desk-group"}}})

	var state struct {
		Sessions []Session `json:"sessions"`
	}
	result(t, toolCall(t, s, "before", appToolName, nil), &state)
	var desk Session
	for _, x := range state.Sessions {
		if x.Desktop {
			desk = x
		}
	}
	if desk.ID == "" || desk.Workspace != "desk" {
		t.Fatalf("stub should seed a desk session: %+v", state.Sessions)
	}
	create := map[string]any{"action": "create", "session_id": desk.ID, "_confirmed": true}

	// Entitled: the link is created.
	var ok struct {
		ShareID string `json:"share_id"`
	}
	result(t, toolCall(t, s, "before", "share_desktop", create), &ok)
	if ok.ShareID == "" {
		t.Fatal("entitled owner could not share")
	}

	// Demoted: the same session can no longer be shared.
	resp := toolCall(t, s, "after", "share_desktop", create)
	if text, isErr := toolText(t, resp); !isErr || !strings.Contains(text, "no longer entitled") {
		t.Fatalf("demoted owner created a share: %s", text)
	}
	if n := len(s.shares.List("alice")); n != 1 {
		t.Fatalf("shares after refused create = %d, want 1", n)
	}
}
