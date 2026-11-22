//go:build !noshare

package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// share_desktop's for_user must not work as a directory oracle: a missing and a
// disabled account look the same, and an owner at the link cap gets the cap
// error before any directory lookup happens.
func TestShareRecipientLookupIsNotAnOracle(t *testing.T) {
	kc := newFakeKeycloak()
	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/realms/termiplus/users" && r.URL.Query().Get("exact") == "true" {
			lookups.Add(1)
		}
		kc.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dir, err := NewKeycloakDirectory(srv.URL, "termiplus", "termiplus-mcp-admin", "kc-secret")
	if err != nil {
		t.Fatal(err)
	}
	auth := NewStaticAuthenticator(map[string]Principal{"tok": {UserID: "alice", Roles: []string{RolePersist}}})
	s := NewServer(auth, NewStubDevBackend("https://gw.example"), "test").WithDirectory(dir, "")
	if err := ConfigureStubServer(s); err != nil {
		t.Fatal(err)
	}
	var state struct {
		Sessions []Session `json:"sessions"`
	}
	result(t, toolCall(t, s, "tok", appToolName, nil), &state)
	var desk Session
	for _, x := range state.Sessions {
		if x.Desktop {
			desk = x
		}
	}
	if desk.ID == "" {
		t.Fatalf("stub should seed a desktop session: %+v", state.Sessions)
	}
	share := func(forUser string) (string, bool) {
		args := map[string]any{"action": "create", "session_id": desk.ID, "_confirmed": true}
		if forUser != "" {
			args["for_user"] = forUser
		}
		return toolText(t, toolCall(t, s, "tok", "share_desktop", args))
	}

	disabled, isErr := share("erin")
	if !isErr {
		t.Fatalf("shared with a disabled account: %s", disabled)
	}
	missing, isErr := share("nosuch")
	if !isErr {
		t.Fatalf("shared with a missing account: %s", missing)
	}
	if strings.ReplaceAll(disabled, "erin", "X") != strings.ReplaceAll(missing, "nosuch", "X") {
		t.Fatalf("disabled and missing accounts are distinguishable:\n%s\n%s", disabled, missing)
	}
	if text, isErr := share("dave"); isErr {
		t.Fatalf("share with enabled user failed: %s", text)
	}

	for i := 1; i < shareMaxActive; i++ {
		if text, isErr := share(""); isErr {
			t.Fatalf("share %d: %s", i, text)
		}
	}
	before := lookups.Load()
	for _, who := range []string{"dave", "erin", "nosuch"} {
		text, isErr := share(who)
		if !isErr || !strings.Contains(text, "active share links") {
			t.Fatalf("for_user=%s at the cap: %s", who, text)
		}
	}
	if n := lookups.Load() - before; n != 0 {
		t.Fatalf("directory lookups at the cap = %d, want 0", n)
	}
}
