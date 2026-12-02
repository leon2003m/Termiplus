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

// seenRequest is what the fake gateway recorded for one call.
type seenRequest struct {
	Method string
	Path   string // escaped path as sent on the wire (RawPath when set)
	Query  string
	Header http.Header
	Body   string
}

// recordingGateway answers every call with reply(r) and records the requests.
type recordingGateway struct {
	*httptest.Server
	mu   sync.Mutex
	seen []seenRequest
}

func newRecordingGateway(t *testing.T, reply func(w http.ResponseWriter, r *http.Request)) *recordingGateway {
	t.Helper()
	g := &recordingGateway{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.seen = append(g.seen, seenRequest{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Clone(), string(body)})
		g.mu.Unlock()
		reply(w, r)
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *recordingGateway) requests() []seenRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]seenRequest(nil), g.seen...)
}

func (g *recordingGateway) last(t *testing.T) seenRequest {
	t.Helper()
	r := g.requests()
	if len(r) == 0 {
		t.Fatal("the gateway saw no request")
	}
	return r[len(r)-1]
}

func replyJSON(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// assertControlHeaders checks the identity headers every control call carries.
func assertControlHeaders(t *testing.T, r seenRequest, key, user string) {
	t.Helper()
	if got := r.Header.Get("X-Control-Key"); got != key {
		t.Fatalf("X-Control-Key = %q, want %q", got, key)
	}
	if got := r.Header.Get("X-User-Id"); got != user {
		t.Fatalf("X-User-Id = %q, want %q", got, user)
	}
}

func TestRequestSessionSendsIdentityAndBuildsHandle(t *testing.T) {
	g := newRecordingGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/control/v1/workspaces":
			replyJSON(200, `[{"name":"dev","persistent":true},{"name":"tmp","persistent":false}]`)(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/control/v1/sessions":
			replyJSON(200, `{"session_id":"s1","workspace":"dev","persistent":true,"running":true,"terminal_path":"/p/dev/s1/","terminal_session":"ts"}`)(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	b := NewGatewayBackend(g.URL+"/", "https://public.example/", "ck", "")
	s, err := b.RequestSession(context.Background(), Principal{UserID: "alice"}, "dev", true, "my label")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "s1" || s.UserID != "alice" || s.Label != "my label" || !s.Running || s.TerminalSession != "ts" ||
		s.TerminalURL != "https://public.example/p/dev/s1/" {
		t.Fatalf("session: %+v", s)
	}
	reqs := g.requests()
	if len(reqs) != 2 {
		t.Fatalf("want 2 calls, got %d", len(reqs))
	}
	post := reqs[1]
	if post.Method != http.MethodPost || post.Path != "/control/v1/sessions" {
		t.Fatalf("create call: %s %s", post.Method, post.Path)
	}
	assertControlHeaders(t, post, "ck", "alice")
	if post.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", post.Header.Get("Content-Type"))
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(post.Body), &body); err != nil || len(body) != 1 || body["workspace"] != "dev" {
		t.Fatalf("body %q (%v)", post.Body, err)
	}
	// The workspace list is not user scoped.
	if reqs[0].Header.Get("X-User-Id") != "" {
		t.Fatalf("workspace list must not carry a user id")
	}
}

func TestRequestSessionRefusesBeforeCreating(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `[{"name":"dev","persistent":true}]`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	_, err := b.RequestSession(context.Background(), Principal{UserID: "alice"}, "dev", false, "")
	if !errors.Is(err, ErrPersistenceMismatch) {
		t.Fatalf("persistence mismatch: got %v", err)
	}
	_, err = b.RequestSession(context.Background(), Principal{UserID: "alice"}, "nope", true, "")
	if err == nil || !strings.Contains(err.Error(), "unknown workspace") {
		t.Fatalf("unknown workspace: got %v", err)
	}
	for _, r := range g.requests() {
		if r.Method == http.MethodPost {
			t.Fatal("a refused request must not create a session")
		}
	}
}

func TestRequestSessionGatewayErrors(t *testing.T) {
	var fail string
	g := newRecordingGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			replyJSON(200, `[{"name":"dev","persistent":true}]`)(w, r)
			return
		}
		replyJSON(503, fail)(w, r)
	})
	b := NewGatewayBackend(g.URL, "", "ck", "")
	fail = `{"detail":"no capacity"}`
	_, err := b.RequestSession(context.Background(), Principal{UserID: "alice"}, "dev", true, "")
	var ge *gatewayError
	if !errors.As(err, &ge) || ge.status != 503 || ge.detail != "no capacity" {
		t.Fatalf("got %v", err)
	}
	fail = `{not json`
	if _, err = b.RequestSession(context.Background(), Principal{UserID: "alice"}, "dev", true, ""); err == nil {
		t.Fatal("a 503 with a malformed body must fail")
	}
}

func TestDestroySessionEscapesAndRefusesHostileIDs(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, ``))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	ctx := context.Background()
	for _, id := range []string{"", "a/b", "../x", "x?y", "x#y", "%2e%2e"} {
		if err := b.DestroySession(ctx, Principal{UserID: "alice"}, id); err == nil {
			t.Fatalf("id %q must be refused", id)
		}
	}
	if n := len(g.requests()); n != 0 {
		t.Fatalf("hostile ids reached the gateway: %d calls", n)
	}
	if err := b.DestroySession(ctx, Principal{UserID: "alice"}, "s 1"); err != nil {
		t.Fatal(err)
	}
	r := g.last(t)
	if r.Method != http.MethodDelete || r.Path != "/control/v1/sessions/s%201" {
		t.Fatalf("got %s %s", r.Method, r.Path)
	}
	assertControlHeaders(t, r, "ck", "alice")
	if r.Header.Get("Content-Type") != "" || r.Body != "" {
		t.Fatalf("delete must have no body: %q", r.Body)
	}
}

func TestDestroySessionReportsGatewayRefusal(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(404, `{"detail":"no such session"}`))
	err := NewGatewayBackend(g.URL, "", "ck", "").DestroySession(context.Background(), Principal{UserID: "alice"}, "s1")
	var ge *gatewayError
	if !errors.As(err, &ge) || ge.status != 404 || !strings.Contains(err.Error(), "no such session") {
		t.Fatalf("got %v", err)
	}
}

func TestListSessionsDecodesAndStampsUser(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `[{"session_id":"a","workspace":"dev","terminal_path":"/p/dev/a/","desktop":true,"idle_seconds":5}]`))
	got, err := NewGatewayBackend(g.URL, "https://pub", "ck", "").ListSessions(context.Background(), Principal{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UserID != "alice" || !got[0].Desktop || got[0].IdleSeconds != 5 || got[0].TerminalURL != "https://pub/p/dev/a/" {
		t.Fatalf("got %+v", got)
	}
	assertControlHeaders(t, g.last(t), "ck", "alice")
}

func TestNetworkPolicyNeedsAdminKey(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{}`))
	b := NewGatewayBackend(g.URL, "", "ck", "")
	if err := b.SetNetworkPolicy(context.Background(), Principal{}, []byte(`{}`)); err == nil {
		t.Fatal("set without an admin key must fail")
	}
	if _, err := b.GetNetworkPolicy(context.Background(), Principal{}); err == nil {
		t.Fatal("get without an admin key must fail")
	}
	if n := len(g.requests()); n != 0 {
		t.Fatalf("no admin key: %d calls reached the gateway", n)
	}
}

func TestSetNetworkPolicySendsAdminKeyAndBody(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, ``))
	b := NewGatewayBackend(g.URL, "", "ck", "ak")
	policy := `{"default":"deny"}`
	if err := b.SetNetworkPolicy(context.Background(), Principal{UserID: "admin"}, []byte(policy)); err != nil {
		t.Fatal(err)
	}
	r := g.last(t)
	if r.Method != http.MethodPut || r.Path != "/admin/netpolicy" || r.Body != policy {
		t.Fatalf("got %s %s %q", r.Method, r.Path, r.Body)
	}
	if r.Header.Get("X-Admin-Key") != "ak" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", r.Header)
	}
	// The admin API takes the admin key only, not the control key or a user.
	if r.Header.Get("X-Control-Key") != "" || r.Header.Get("X-User-Id") != "" {
		t.Fatalf("admin call leaks control credentials: %v", r.Header)
	}
}

func TestSetNetworkPolicyRejectedByGateway(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(400, `{"detail":"bad policy"}`))
	err := NewGatewayBackend(g.URL, "", "ck", "ak").SetNetworkPolicy(context.Background(), Principal{}, []byte(`x`))
	var ge *gatewayError
	if !errors.As(err, &ge) || ge.status != 400 || ge.detail != "bad policy" {
		t.Fatalf("got %v", err)
	}
}

func TestGetNetworkPolicyReturnsRawJSON(t *testing.T) {
	g := newRecordingGateway(t, replyJSON(200, `{"default":"deny","rules":[1,2]}`))
	b := NewGatewayBackend(g.URL, "", "ck", "ak")
	out, err := b.GetNetworkPolicy(context.Background(), Principal{})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"default":"deny","rules":[1,2]}` {
		t.Fatalf("got %s", out)
	}
	r := g.last(t)
	if r.Method != http.MethodGet || r.Path != "/admin/netpolicy" || r.Header.Get("X-Admin-Key") != "ak" || r.Body != "" {
		t.Fatalf("got %+v", r)
	}
	g2 := newRecordingGateway(t, replyJSON(403, `{"detail":"nope"}`))
	if _, err := NewGatewayBackend(g2.URL, "", "ck", "bad").GetNetworkPolicy(context.Background(), Principal{}); err == nil {
		t.Fatal("a 403 must fail")
	}
}

func TestDecodeGatewayBoundsAndMalformedBodies(t *testing.T) {
	// A success body that is not JSON is an error, not a silent empty result.
	g := newRecordingGateway(t, replyJSON(200, `<html>oops</html>`))
	if _, err := NewGatewayBackend(g.URL, "", "ck", "").ListSessions(context.Background(), Principal{UserID: "a"}); err == nil {
		t.Fatal("malformed success body must fail")
	}
	// An oversized success body is cut at 1 MiB, so the JSON is incomplete.
	big := `[{"session_id":"` + strings.Repeat("a", 2<<20) + `"}]`
	g2 := newRecordingGateway(t, replyJSON(200, big))
	if _, err := NewGatewayBackend(g2.URL, "", "ck", "").ListSessions(context.Background(), Principal{UserID: "a"}); err == nil {
		t.Fatal("oversized body must not decode")
	}
	// An oversized error body is cut too.
	g3 := newRecordingGateway(t, replyJSON(500, strings.Repeat("x", 3<<20)))
	err := NewGatewayBackend(g3.URL, "", "ck", "").DestroySession(context.Background(), Principal{UserID: "a"}, "s")
	if err == nil || len(err.Error()) > (1<<20)+100 {
		t.Fatalf("error text is not bounded: %d bytes", len(err.Error()))
	}
}

// The tool caller must not see the internal gateway address when the gateway
// is down, for every client call in this file.
func TestClientErrorsHideGatewayAddress(t *testing.T) {
	addr := closedAddr(t)
	b := NewGatewayBackend("http://"+addr, "", "ck", "ak")
	ctx := context.Background()
	p := Principal{UserID: "alice"}
	calls := map[string]func() error{
		"request":  func() error { _, e := b.RequestSession(ctx, p, "dev", true, ""); return e },
		"destroy":  func() error { return b.DestroySession(ctx, p, "s1") },
		"setpol":   func() error { return b.SetNetworkPolicy(ctx, p, []byte(`{}`)) },
		"getpol":   func() error { _, e := b.GetNetworkPolicy(ctx, p); return e },
		"reset":    func() error { _, e := b.ResetSession(ctx, p, "s1"); return e },
		"wipe":     func() error { _, e := b.WipeHome(ctx, p, "s1"); return e },
		"snaps":    func() error { _, e := b.Snapshots(ctx, p, "dev", "list", "", false); return e },
		"download": func() error { _, e := b.HomeDownload(ctx, p, "dev", ""); return e },
		"homes":    func() error { _, e := b.UserHomes(ctx, "alice", "list"); return e },
	}
	for name, call := range calls {
		err := call()
		if err == nil {
			t.Fatalf("%s: want an error", name)
		}
		assertNoInternalAddress(t, name, clientError(name, "alice", err), addr)
	}
}

// A gateway that answers with a non-JSON body (a proxy page, a panic trace)
// must not have that text passed to MCP callers.
func TestClientErrorDoesNotEchoRawBackendBody(t *testing.T) {
	// A non-JSON error body (router or proxy page) never reaches the caller.
	g := newRecordingGateway(t, replyJSON(502, "goroutine 1 [running]: /srv/gateway/secret.go:42"))
	err := NewGatewayBackend(g.URL, "", "ck", "").DestroySession(context.Background(), Principal{UserID: "a"}, "s")
	if err == nil || strings.Contains(clientError("destroy", "a", err), "secret.go") {
		t.Fatalf("raw backend text leaked: %v", err)
	}
}

func TestAppResourceAndRoleMapString(t *testing.T) {
	r := appResource()
	if r["uri"] != appResourceURI || r["mimeType"] != appMIMEType || r["name"] == "" || r["description"] == "" {
		t.Fatalf("resource: %v", r)
	}
	var nilMap *RoleMap
	if s := nilMap.String(); !strings.Contains(s, RolePersist) || !strings.Contains(s, RoleAdmin) {
		t.Fatalf("default role text: %q", s)
	}
	m := &RoleMap{Persist: []string{"p1", "p2"}, Admin: []string{"a1"}}
	if s := m.String(); !strings.Contains(s, "p1,p2") || !strings.Contains(s, "a1") {
		t.Fatalf("mapped role text: %q", s)
	}
}
