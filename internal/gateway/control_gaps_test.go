package gateway

import (
	"net/http"
	"strings"
	"testing"
)

// TestControlRoutingAndIdentityGaps covers control-plane requests that must be
// refused or routed to a specific error: identity validation, method checks,
// oversized bodies and acting on sessions the caller does not own.
func TestControlRoutingAndIdentityGaps(t *testing.T) {
	h := newHarness(t, withControl)
	cases := []struct {
		name, method, path, user, body string
		want                           int
	}{
		{"user id with slash", http.MethodGet, "sessions", "al/ice", "", http.StatusBadRequest},
		{"user id with space", http.MethodGet, "sessions", "al ice", "", http.StatusBadRequest},
		{"user id too long", http.MethodGet, "sessions", strings.Repeat("a", 129), "", http.StatusBadRequest},
		{"workspaces wrong method", http.MethodPost, "workspaces", "", "", http.StatusMethodNotAllowed},
		{"empty body", http.MethodPost, "sessions", "alice", "", http.StatusBadRequest},
		{"body is not an object", http.MethodPost, "sessions", "alice", `"default"`, http.StatusBadRequest},
		{"oversized body", http.MethodPost, "sessions", "alice", `{"workspace":"` + strings.Repeat("a", maxControlBody) + `"}`, http.StatusBadRequest},
		{"unknown user route", http.MethodPost, "user/nuke", "alice", "", http.StatusNotFound},
		{"user archives without backups", http.MethodGet, "user/archives", "alice", "", http.StatusNotFound},
		{"user archive wrong method", http.MethodGet, "user/archive", "alice", "", http.StatusNotFound},
		{"unknown route", http.MethodGet, "nothing", "alice", "", http.StatusNotFound},
		{"session item wrong method", http.MethodPost, "sessions/ot-u-x", "alice", "", http.StatusMethodNotAllowed},
		{"reset unknown session", http.MethodPost, "sessions/traefik/reset", "alice", "", http.StatusNotFound},
		{"wipe-home unknown session", http.MethodPost, "sessions/traefik/wipe-home", "alice", "", http.StatusNotFound},
		{"delete name with encoded slash", http.MethodDelete, "sessions/..%2f..%2fetc", "alice", "", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if code, b := h.control(t, c.method, c.path, testControlKey, c.user, c.body); code != c.want {
				t.Fatalf("want %d, got %d %s", c.want, code, b)
			}
		})
	}
}

// TestControlDuplicateUserHeaderRefused: two X-User-Id values must not let a
// caller pick which identity is used.
func TestControlDuplicateUserHeaderRefused(t *testing.T) {
	h := newHarness(t, withControl)
	req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/control/v1/sessions", nil)
	req.Header.Set(controlKeyHeader, testControlKey)
	req.Header.Add("X-User-Id", "alice")
	req.Header.Add("X-User-Id", "bob")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate X-User-Id: want 400, got %d", resp.StatusCode)
	}
}

// TestControlForeignSessionResetAndWipe: acting on another user's session is
// indistinguishable from acting on a missing one.
func TestControlForeignSessionResetAndWipe(t *testing.T) {
	h := newHarness(t, withControl)
	code, b := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"default"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, b)
	}
	_, list := h.control(t, http.MethodGet, "sessions", testControlKey, "alice", "")
	name := ""
	if i := strings.Index(list, `"session_id":"`); i >= 0 {
		name = strings.SplitN(list[i+len(`"session_id":"`):], `"`, 2)[0]
	}
	if name == "" {
		t.Fatalf("no session id in %s", list)
	}
	for _, action := range []string{"reset", "wipe-home"} {
		code, b := h.control(t, http.MethodPost, "sessions/"+name+"/"+action, testControlKey, "bob", "")
		if code != http.StatusNotFound || !strings.Contains(b, "no such session") {
			t.Errorf("bob %s on alice's session: want 404 no such session, got %d %s", action, code, b)
		}
	}
	if h.ctr(name) == nil {
		t.Fatal("alice's container disappeared")
	}
}
