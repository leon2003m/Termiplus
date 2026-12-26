package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPathSegRefusesHostileNames(t *testing.T) {
	for _, s := range []string{"", ".", "..", "a/b", "../x", "a?b", "a#b", "%2e", "a%2fb", `a\b`} {
		if _, err := pathSeg(s); err == nil {
			t.Fatalf("pathSeg(%q) must fail", s)
		}
	}
	got, err := pathSeg("my dev&x")
	if err != nil || got != "my%20dev&x" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestResetSessionRequest(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{"session_id":"s2"}`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	out, err := b.ResetSession(context.Background(), Principal{UserID: "alice"}, "s 1")
	if err != nil || string(out) != `{"session_id":"s2"}` {
		t.Fatalf("got %s, %v", out, err)
	}
	r := g.last(t)
	if r.Method != http.MethodPost || r.Path != "/control/v1/sessions/s%201/reset" {
		t.Fatalf("got %s %s", r.Method, r.Path)
	}
	assertControlHeaders(t, r, "ck", "alice")
	n := len(g.requests())
	for _, id := range []string{"../x", "a/b", "%2e", ""} {
		if _, err := b.ResetSession(context.Background(), Principal{UserID: "alice"}, id); err == nil {
			t.Fatalf("id %q must be refused", id)
		}
	}
	if len(g.requests()) != n {
		t.Fatal("hostile session id reached the gateway")
	}
}

func TestWipeHomeRequestAndGatewayRefusal(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{"snapshot":{"id":"20261016T221500Z"}}`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	out, err := b.WipeHome(context.Background(), Principal{UserID: "alice"}, "s1")
	if err != nil || !strings.Contains(string(out), "20261016T221500Z") {
		t.Fatalf("got %s, %v", out, err)
	}
	r := g.last(t)
	if r.Method != http.MethodPost || r.Path != "/control/v1/sessions/s1/wipe-home" {
		t.Fatalf("got %s %s", r.Method, r.Path)
	}
	assertControlHeaders(t, r, "ck", "alice")
	if _, err := b.WipeHome(context.Background(), Principal{UserID: "alice"}, "a/b"); err == nil {
		t.Fatal("hostile id must be refused")
	}
	g2 := newRecordingGateway(t, replyJSON(403, `{"detail":"wipe is disabled"}`))
	_, err = NewGatewayBackend(g2.URL, "", "ck", "").WipeHome(context.Background(), Principal{UserID: "alice"}, "s1")
	var ge *gatewayError
	if !errors.As(err, &ge) || ge.status != 403 || ge.detail != "wipe is disabled" {
		t.Fatalf("got %v", err)
	}
}

func TestSnapshotsRequests(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{"ok":true}`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	ctx := context.Background()
	p := Principal{UserID: "alice"}
	const id = "20261016T221500Z"
	cases := []struct {
		name, action, id string
		prune            string
		method, path     string
		query            string
	}{
		{"list", "list", "", "", http.MethodGet, "/control/v1/workspaces/my%20ws/home/snapshots", ""},
		{"create", "create", "", "", http.MethodPost, "/control/v1/workspaces/my%20ws/home/snapshots", ""},
		{"create with prune", "create", "", id, http.MethodPost, "/control/v1/workspaces/my%20ws/home/snapshots", "prune=" + id},
		{"restore", "restore", id, "", http.MethodPost, "/control/v1/workspaces/my%20ws/home/snapshots/" + id + "/restore", ""},
		{"delete", "delete", id, "", http.MethodDelete, "/control/v1/workspaces/my%20ws/home/snapshots/" + id, ""},
	}
	for _, c := range cases {
		out, err := b.Snapshots(ctx, p, "my ws", c.action, c.id, c.prune)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		r := g.last(t)
		if r.Method != c.method || r.Path != c.path || r.Query != c.query {
			t.Fatalf("%s: got %s %s ?%s", c.name, r.Method, r.Path, r.Query)
		}
		assertControlHeaders(t, r, "ck", "alice")
		if c.action == "delete" {
			if string(out) != `{"deleted":"`+id+`"}` {
				t.Fatalf("delete answer %s", out)
			}
		} else if string(out) != `{"ok":true}` {
			t.Fatalf("%s answer %s", c.name, out)
		}
	}
	// Without a backup id a create never asks for pruning.
	for _, prune := range []string{"", "1", "true", id + "&x=1"} {
		b.Snapshots(ctx, p, "ws", "create", "", prune)
		if g.last(t).Query != "" {
			t.Fatalf("create with prune %q must not carry prune", prune)
		}
	}
}

func TestSnapshotsRefuseBadInputBeforeTheGateway(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{}`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	ctx := context.Background()
	p := Principal{UserID: "alice"}
	bad := []struct{ ws, action, id string }{
		{"../x", "list", ""},
		{"a/b", "create", ""},
		{"%2e", "list", ""},
		{"ws", "restore", "../../x"},
		{"ws", "delete", "20261016T221500Z/../x"},
		{"ws", "restore", ""},
		{"ws", "delete", "latest"},
		{"ws", "explode", ""},
		{"ws", "explode", "20261016T221500Z"},
	}
	for _, c := range bad {
		if _, err := b.Snapshots(ctx, p, c.ws, c.action, c.id, ""); err == nil {
			t.Fatalf("%+v must be refused", c)
		}
	}
	if n := len(g.requests()); n != 0 {
		t.Fatalf("%d refused calls reached the gateway", n)
	}
	// A failed delete is an error, not a "deleted" answer.
	g2 := newRecordingGateway(t, replyJSON(404, `{"detail":"gone"}`))
	if _, err := NewGatewayBackend(g2.URL, "", "ck", "").Snapshots(ctx, p, "ws", "delete", "20261016T221500Z", ""); err == nil {
		t.Fatal("failed delete must return an error")
	}
}

func TestHomeDownloadRequests(t *testing.T) {
	g := newRecordingGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = io.WriteString(w, "TARBYTES")
	})
	b := NewGatewayBackend(g.URL, "", "ck", "")
	ctx := context.Background()
	p := Principal{UserID: "alice"}
	resp, err := b.HomeDownload(ctx, p, "my ws", "")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(data) != "TARBYTES" {
		t.Fatalf("body %q", data)
	}
	r := g.last(t)
	if r.Method != http.MethodGet || r.Path != "/control/v1/workspaces/my%20ws/home/archive" {
		t.Fatalf("got %s %s", r.Method, r.Path)
	}
	assertControlHeaders(t, r, "ck", "alice")

	resp, err = b.HomeDownload(ctx, p, "ws", "20261016T221500Z-001")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if g.last(t).Path != "/control/v1/workspaces/ws/home/snapshots/20261016T221500Z-001" {
		t.Fatalf("snapshot path %s", g.last(t).Path)
	}
	n := len(g.requests())
	for _, c := range [][2]string{{"../x", ""}, {"a/b", ""}, {"ws", "../x"}, {"ws", "latest"}, {"ws", "20261016T221500Z/x"}} {
		if _, err := b.HomeDownload(ctx, p, c[0], c[1]); err == nil {
			t.Fatalf("%v must be refused", c)
		}
	}
	if len(g.requests()) != n {
		t.Fatal("hostile download reached the gateway")
	}
}

func TestHomeDownloadGatewayRefusal(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(404, `{"detail":"no such snapshot"}`))
	resp, err := NewGatewayBackend(g.URL, "", "ck", "").HomeDownload(context.Background(), Principal{UserID: "a"}, "ws", "")
	if resp != nil || err == nil || !strings.Contains(err.Error(), "no such snapshot") {
		t.Fatalf("got %v, %v", resp, err)
	}
}

func TestUserHomesRequests(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{"archives":[]}`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	ctx := context.Background()
	for action, want := range map[string][2]string{
		"archive": {http.MethodPost, "/control/v1/user/archive"},
		"restore": {http.MethodPost, "/control/v1/user/restore"},
		"list":    {http.MethodGet, "/control/v1/user/archives"},
	} {
		out, err := b.UserHomes(ctx, "bob", action)
		if err != nil || string(out) != `{"archives":[]}` {
			t.Fatalf("%s: %s, %v", action, out, err)
		}
		r := g.last(t)
		if r.Method != want[0] || r.Path != want[1] {
			t.Fatalf("%s: got %s %s", action, r.Method, r.Path)
		}
		// The target user travels in the identity header, not in the path.
		assertControlHeaders(t, r, "ck", "bob")
	}
	n := len(g.requests())
	if _, err := b.UserHomes(ctx, "bob", "purge"); err == nil || len(g.requests()) != n {
		t.Fatal("unknown action must fail without a call")
	}
	g2 := newRecordingGateway(t, replyJSON(500, `{"detail":"disk full"}`))
	if _, err := NewGatewayBackend(g2.URL, "", "ck", "").UserHomes(ctx, "bob", "archive"); err == nil {
		t.Fatal("gateway failure must be returned")
	}
}

func TestRawRejectsMalformedAnswer(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{broken`))
	if _, err := NewGatewayBackend(g.URL, "", "ck", "").ResetSession(context.Background(), Principal{UserID: "a"}, "s1"); err == nil {
		t.Fatal("malformed answer must fail")
	}
}

// homeStub answers Snapshots for snapshotWouldPrune.
type homeStub struct {
	*StubBackend
	answer json.RawMessage
	err    error
	calls  []string
}

func (h *homeStub) ResetSession(context.Context, Principal, string) (json.RawMessage, error) {
	return nil, nil
}
func (h *homeStub) WipeHome(context.Context, Principal, string) (json.RawMessage, error) {
	return nil, nil
}
func (h *homeStub) Snapshots(_ context.Context, _ Principal, _, action, _, prune string) (json.RawMessage, error) {
	h.calls = append(h.calls, action)
	if prune != "" {
		h.calls = append(h.calls, "prune")
	}
	return h.answer, h.err
}
func (h *homeStub) HomeDownload(context.Context, Principal, string, string) (*http.Response, error) {
	return nil, nil
}
func (h *homeStub) UserHomes(context.Context, string, string, ...ArchiveRef) (json.RawMessage, error) {
	return nil, nil
}

func TestSnapshotWouldPruneAnswers(t *testing.T) {
	ctx := context.Background()
	p := Principal{UserID: "alice"}
	create := map[string]any{"action": "create", "workspace": "dev"}
	cases := []struct {
		name   string
		args   map[string]any
		answer string
		err    error
		want   bool
	}{
		{"list never prunes", map[string]any{"action": "list", "workspace": "dev"}, ``, nil, false},
		{"room left", create, `{"snapshots":[{}],"keep":3}`, nil, false},
		{"at the limit", create, `{"snapshots":[{},{},{}],"keep":3}`, nil, true},
		{"over the limit", create, `{"snapshots":[{},{},{},{}],"keep":3}`, nil, true},
		{"limit unknown", create, `{"snapshots":[],"keep":0}`, nil, true},
		{"malformed answer", create, `{nope`, nil, true},
		{"list failed", create, ``, errors.New("down"), true},
	}
	for _, c := range cases {
		h := &homeStub{StubBackend: NewStubBackend("https://gw.example"), answer: json.RawMessage(c.answer), err: c.err}
		s := NewServer(NewStaticAuthenticator(nil), h, "test")
		if got := s.snapshotWouldPrune(ctx, p, c.args); got != c.want {
			t.Fatalf("%s: got %t, want %t", c.name, got, c.want)
		}
		for _, call := range h.calls {
			if call != "list" {
				t.Fatalf("%s: the check may only list, it called %v", c.name, h.calls)
			}
		}
	}
	// A backend without home support: the handler reports it, no confirmation.
	s := NewServer(NewStaticAuthenticator(nil), NewStubBackend("https://gw.example"), "test")
	if s.snapshotWouldPrune(ctx, p, create) {
		t.Fatal("backend without homes must not ask for confirmation")
	}
}
