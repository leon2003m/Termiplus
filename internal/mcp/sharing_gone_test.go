package mcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Screen sharing was removed. These checks keep it from coming back by
// accident: no payload key, no tool, no panel text and no console route.

func TestOpenWorkspacesPayloadHasNoSharingKeys(t *testing.T) {
	s := newTestServer()
	var raw map[string]json.RawMessage
	result(t, toolCall(t, s, "user-tok", appToolName, nil), &raw)
	if len(raw) == 0 {
		t.Fatal("empty open_workspaces payload")
	}
	for _, key := range []string{"shares", "sharing"} {
		if _, found := raw[key]; found {
			t.Errorf("open_workspaces payload still has %q", key)
		}
	}
}

func TestToolListHasNoSharingTool(t *testing.T) {
	s := newTestServer()
	resp := call(t, s, "user-tok", "tools/list", nil)
	if resp.Error != nil {
		t.Fatal(resp.Error)
	}
	if strings.Contains(strings.ToLower(string(resp.Result)), "share") {
		t.Fatalf("tools/list mentions sharing: %s", resp.Result)
	}
}

func TestPanelAndConsolePagesHaveNoSharingText(t *testing.T) {
	if strings.Contains(strings.ToLower(appHTML), "share") {
		t.Error("panel HTML still mentions sharing")
	}
	f := newUIFixture(t)
	for _, path := range []string{"/ui/", "/ui/app.js"} {
		code, body, _ := f.do(t, http.MethodGet, path, "kc-alice", "", "", nil)
		if code != http.StatusOK {
			t.Fatalf("%s: %d", path, code)
		}
		if strings.Contains(strings.ToLower(body), "share") {
			t.Errorf("%s still mentions sharing", path)
		}
	}
}

func TestFormerShareRoutesAreNotFound(t *testing.T) {
	f := newUIFixture(t)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/ui/api/shares", ""},
		{http.MethodPost, "/ui/api/shares", `{"session_id":"x","minutes":60}`},
		{http.MethodDelete, "/ui/api/shares/abc", ""},
		{http.MethodGet, "/ui/api/desktops/x/people?q=bob", ""},
		{http.MethodGet, "/share/" + strings.Repeat("0", 64) + "/", ""},
	} {
		if code, _, _ := f.do(t, tc.method, tc.path, "kc-alice", "", tc.body, nil); code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", tc.method, tc.path, code)
		}
	}
}
