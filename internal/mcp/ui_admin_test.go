package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// homeRecorder is a StubBackend that also implements HomeBackend and records
// the calls the console API must (or must not) make.
type homeRecorder struct {
	*StubBackend
	mu      sync.Mutex
	polSets [][]byte
	dlCalls []string // "workspace|id"
	dlResp  *http.Response
	dlErr   error
	dlPrinc []string
}

func (h *homeRecorder) SetNetworkPolicy(ctx context.Context, p Principal, pol []byte) error {
	h.mu.Lock()
	h.polSets = append(h.polSets, append([]byte(nil), pol...))
	h.mu.Unlock()
	return h.StubBackend.SetNetworkPolicy(ctx, p, pol)
}

func (h *homeRecorder) ResetSession(context.Context, Principal, string) (json.RawMessage, error) {
	return nil, errors.New("not used")
}
func (h *homeRecorder) WipeHome(context.Context, Principal, string) (json.RawMessage, error) {
	return nil, errors.New("not used")
}
func (h *homeRecorder) Snapshots(context.Context, Principal, string, string, string, string) (json.RawMessage, error) {
	return nil, errors.New("not used")
}
func (h *homeRecorder) UserHomes(context.Context, string, string, ...ArchiveRef) (json.RawMessage, error) {
	return nil, errors.New("not used")
}
func (h *homeRecorder) HomeDownload(_ context.Context, p Principal, ws, id string) (*http.Response, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dlCalls = append(h.dlCalls, ws+"|"+id)
	h.dlPrinc = append(h.dlPrinc, p.UserID)
	return h.dlResp, h.dlErr
}

func (h *homeRecorder) downloads() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.dlCalls...)
}

func (h *homeRecorder) policies() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]byte(nil), h.polSets...)
}

func newHomeUIFixture(t *testing.T) (uiFixture, *homeRecorder, string) {
	t.Helper()
	f := newUIFixture(t)
	rec := &homeRecorder{StubBackend: f.backend}
	srv := NewServer(ProxyHeaderAuthenticator{}, rec, "test").WithIdentities(f.ui.ids)
	path := filepath.Join(t.TempDir(), "ent.json")
	if err := os.WriteFile(path, []byte(`{"default":"allow","workspaces":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.WithEntitlementsFile(path); err != nil {
		t.Fatal(err)
	}
	a, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"), 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithAuditLog(a)
	return uiFixture{ui: NewUI(srv, f.ui.ids), backend: f.backend}, rec, path
}

func adminResp(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestUIAdminRoutesRefuseNonAdmins(t *testing.T) {
	f, rec, path := newHomeUIFixture(t)
	before, _ := os.ReadFile(path)
	obj := `{"default":"deny","workspaces":{}}`
	cases := []struct{ method, what, body string }{
		{http.MethodGet, "netpolicy", ""},
		{http.MethodPut, "netpolicy", `{"dns_entries":[],"egress_allow":[]}`},
		{http.MethodGet, "entitlements", ""},
		{http.MethodPut, "entitlements", obj},
		{http.MethodGet, "audit", ""},
		{http.MethodGet, "departed", ""},
		{http.MethodPost, "departed", `{"action":"archive","username":"bob"}`},
	}
	// Signed in, linked, with every role except admin.
	for _, groups := range []string{"", RolePersist} {
		for _, c := range cases {
			code, body, _ := f.do(t, c.method, "/ui/api/admin/"+c.what, "kc-alice", groups, c.body, nil)
			if code != http.StatusForbidden {
				t.Errorf("%s %s (groups %q): want 403, got %d %s", c.method, c.what, groups, code, body)
			}
		}
	}
	// A subject without an Open WebUI link is refused the same way.
	if code, _, _ := f.do(t, http.MethodGet, "/ui/api/admin/netpolicy", "kc-carol", "", "", nil); code != http.StatusForbidden {
		t.Errorf("unlinked non-admin: %d", code)
	}
	if n := len(rec.policies()); n != 0 {
		t.Errorf("set_network_policy ran %d times for non-admins", n)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("entitlements changed: %s", after)
	}
	if _, body, _ := f.do(t, http.MethodGet, "/ui/api/admin/netpolicy", "kc-root", RoleAdmin, "", nil); strings.Contains(body, "dns_entries\":[{") {
		t.Errorf("policy changed: %s", body)
	}
}

func TestUIAdminRoutesAsAdmin(t *testing.T) {
	f, rec, path := newHomeUIFixture(t)
	for _, what := range []string{"netpolicy", "entitlements", "audit"} {
		if code, body, _ := f.do(t, http.MethodGet, "/ui/api/admin/"+what, "kc-root", RoleAdmin, "", nil); code != http.StatusOK {
			t.Errorf("GET %s: %d %s", what, code, body)
		}
	}
	// The departed cleanup is not configured here: a tool error, not a crash.
	if code, body, _ := f.do(t, http.MethodGet, "/ui/api/admin/departed", "kc-root", RoleAdmin, "", nil); code != http.StatusBadRequest || !strings.Contains(body, "not configured") {
		t.Errorf("GET departed: %d %s", code, body)
	}

	// netpolicy: the object reaches the backend under the policy argument.
	pol := `{"dns_entries":[{"name":"db.internal","ip":"10.0.0.5"}],"egress_allow":[]}`
	if code, body, _ := f.do(t, http.MethodPut, "/ui/api/admin/netpolicy", "kc-root", RoleAdmin, pol, nil); code != http.StatusOK {
		t.Fatalf("PUT netpolicy: %d %s", code, body)
	}
	got := rec.policies()
	if len(got) != 1 || !strings.Contains(string(got[0]), "db.internal") {
		t.Fatalf("backend policy: %q", got)
	}
	// entitlements: confirmed and applied under the entitlements argument.
	ent := `{"default":"allow","workspaces":{"desk":["desk-users"]}}`
	if code, body, _ := f.do(t, http.MethodPut, "/ui/api/admin/entitlements", "kc-root", RoleAdmin, ent, nil); code != http.StatusOK {
		t.Fatalf("PUT entitlements: %d %s", code, body)
	}
	if saved, _ := os.ReadFile(path); !strings.Contains(string(saved), "desk-users") {
		t.Fatalf("entitlements not saved: %s", saved)
	}

	// Wrong method or page.
	for _, c := range []struct {
		method, what string
		want         int
	}{
		{http.MethodPut, "audit", 405},
		{http.MethodDelete, "netpolicy", 405},
		{http.MethodPost, "netpolicy", 405},
		{http.MethodDelete, "entitlements", 405},
		{http.MethodPut, "departed", 405},
		{http.MethodDelete, "departed", 405},
		{http.MethodGet, "nothing", 404},
		{http.MethodPut, "nothing", 404},
	} {
		if code, _, _ := f.do(t, c.method, "/ui/api/admin/"+c.what, "kc-root", RoleAdmin, `{}`, nil); code != c.want {
			t.Errorf("%s %s: want %d, got %d", c.method, c.what, c.want, code)
		}
	}
	if n := len(rec.policies()); n != 1 {
		t.Errorf("refused requests reached the backend: %d policy writes", n)
	}
}

func TestUIAdminPutRejectsBadBodies(t *testing.T) {
	f, rec, path := newHomeUIFixture(t)
	before, _ := os.ReadFile(path)
	big := `{"a":"` + strings.Repeat("x", 64<<10) + `"}`
	for _, what := range []string{"netpolicy", "entitlements"} {
		for name, body := range map[string]string{
			"null": "null", "array": "[]", "string": `"x"`, "invalid": "{", "oversize": big,
		} {
			if code, _, _ := f.do(t, http.MethodPut, "/ui/api/admin/"+what, "kc-root", RoleAdmin, body, nil); code != http.StatusBadRequest {
				t.Errorf("%s %s: want 400, got %d", what, name, code)
			}
		}
	}
	// An empty body is also not an object.
	if code, _, _ := f.do(t, http.MethodPut, "/ui/api/admin/netpolicy", "kc-root", RoleAdmin, "", nil); code != http.StatusBadRequest {
		t.Errorf("empty body: %d", code)
	}
	if n := len(rec.policies()); n != 0 {
		t.Errorf("bad bodies reached set_network_policy: %d", n)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("entitlements changed: %s", after)
	}
}

func TestUIAdminDepartedPostBody(t *testing.T) {
	f, _, _ := newHomeUIFixture(t)
	post := func(body string) (int, string) {
		code, out, _ := f.do(t, http.MethodPost, "/ui/api/admin/departed", "kc-root", RoleAdmin, body, nil)
		return code, out
	}
	if code, _ := post(`{"action":"archive","username":"bob","extra":1}`); code != http.StatusBadRequest {
		t.Errorf("unknown field: %d", code)
	}
	if code, _ := post(`{"action":"archive","username":"` + strings.Repeat("u", 4<<10) + `"}`); code != http.StatusBadRequest {
		t.Errorf("oversize: %d", code)
	}
	if code, _ := post(`not json`); code != http.StatusBadRequest {
		t.Errorf("invalid json: %d", code)
	}
	// A valid body reaches the tool, which reports the missing configuration.
	if code, body := post(`{"action":"archive","username":"bob"}`); code != http.StatusBadRequest || !strings.Contains(body, "not configured") {
		t.Errorf("valid body: %d %s", code, body)
	}
	if code, _, _ := f.do(t, http.MethodPut, "/ui/api/admin/departed", "kc-root", RoleAdmin, `{}`, nil); code != http.StatusMethodNotAllowed {
		t.Errorf("PUT departed: %d", code)
	}
}

func TestUIRunMapsToolResults(t *testing.T) {
	f := newUIFixture(t)
	// A tool error result (entitlements are not editable without a file).
	code, body, _ := f.do(t, http.MethodPut, "/ui/api/admin/entitlements", "kc-root", RoleAdmin, `{"default":"allow","workspaces":{}}`, nil)
	if code != http.StatusBadRequest || !strings.Contains(body, "not editable") {
		t.Errorf("tool error: %d %s", code, body)
	}
	// A refusal by the role gate carries its message.
	code, body, _ = f.do(t, http.MethodGet, "/ui/api/admin/audit", "kc-alice", "", "", nil)
	if code != http.StatusForbidden || !strings.Contains(body, RoleAdmin) {
		t.Errorf("forbidden: %d %s", code, body)
	}
	// A JSON-RPC level failure (here: the persistent role is missing).
	code, _, _ = f.do(t, http.MethodPost, "/ui/api/sessions", "kc-alice", "", `{"workspace":"desk","persistent":true}`, nil)
	if code != http.StatusForbidden {
		t.Errorf("role gate: %d", code)
	}
}

func TestUIAdminWritesNeedSameOrigin(t *testing.T) {
	f, rec, path := newHomeUIFixture(t)
	before, _ := os.ReadFile(path)
	for name, hdr := range map[string]map[string]string{
		"no CSRF header": {uiCSRFHeader: ""},
		"no Origin":      {"Origin": ""},
		"foreign Origin": {"Origin": "https://evil.example"},
	} {
		for _, c := range []struct{ method, what, body string }{
			{http.MethodPut, "netpolicy", `{"dns_entries":[]}`},
			{http.MethodPut, "entitlements", `{"default":"deny","workspaces":{}}`},
			{http.MethodPost, "departed", `{"action":"restore","username":"bob"}`},
		} {
			if code, _, _ := f.do(t, c.method, "/ui/api/admin/"+c.what, "kc-root", RoleAdmin, c.body, hdr); code != http.StatusForbidden {
				t.Errorf("%s %s %s: want 403, got %d", name, c.method, c.what, code)
			}
		}
	}
	if n := len(rec.policies()); n != 0 {
		t.Errorf("a cross-site request set the policy: %d", n)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("entitlements changed: %s", after)
	}
	// Reads need no CSRF header.
	if code, _, _ := f.do(t, http.MethodGet, "/ui/api/admin/audit", "kc-root", RoleAdmin, "", map[string]string{"Origin": "https://evil.example"}); code != http.StatusOK {
		t.Errorf("GET: %d", code)
	}
}

const dlBase = "/ui/api/workspaces/desk/home/"

func TestUIDownloadReachesBackend(t *testing.T) {
	f, rec, _ := newHomeUIFixture(t)
	rec.dlResp = &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("TARDATA")), Header: http.Header{
		"Content-Type":        {"application/x-tar"},
		"Content-Disposition": {`attachment; filename="home.tar"`},
		"Set-Cookie":          {"session=evil"},
		"X-Evil":              {"1"},
		"Location":            {"http://evil.example/"},
	}}
	code, body, h := f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil)
	if code != http.StatusOK || body != "TARDATA" {
		t.Fatalf("archive: %d %q", code, body)
	}
	if h.Get("Content-Type") != "application/x-tar" || h.Get("Content-Disposition") != `attachment; filename="home.tar"` {
		t.Errorf("headers not copied: %v", h)
	}
	for _, bad := range []string{"Set-Cookie", "X-Evil", "Location"} {
		if v := h.Get(bad); v != "" {
			t.Errorf("backend header %s forwarded: %q", bad, v)
		}
	}
	rec.dlResp = adminResp("SNAP")
	for _, id := range []string{"20250101T120000Z", "20250101T120000Z-001"} {
		if code, body, _ := f.do(t, http.MethodGet, dlBase+"snapshots/"+id, "kc-alice", "", "", nil); code != http.StatusOK || body != "SNAP" {
			t.Fatalf("snapshot %s: %d %q", id, code, body)
		}
		rec.dlResp = adminResp("SNAP")
	}
	want := []string{"desk|", "desk|20250101T120000Z", "desk|20250101T120000Z-001"}
	got := rec.downloads()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("backend calls %q, want %q", got, want)
	}
	for _, u := range rec.dlPrinc {
		if u != "owui-alice" {
			t.Errorf("backend saw principal %q", u)
		}
	}
}

func TestUIDownloadRefusals(t *testing.T) {
	f, rec, _ := newHomeUIFixture(t)
	rec.dlResp = adminResp("x")
	ent, _ := ParseEntitlements([]byte(`{"default":"allow","workspaces":{"desk":["desk-users"]}}`))
	f.ui.srv.WithEntitlements(ent)

	// Not entitled, a temporary workspace, an unknown one: no backend call.
	for _, p := range []string{
		"/ui/api/workspaces/desk/home/archive",
		"/ui/api/workspaces/desk/home/snapshots/20250101T120000Z",
		"/ui/api/workspaces/default/home/archive",
		"/ui/api/workspaces/nowhere/home/archive",
	} {
		if code, _, _ := f.do(t, http.MethodGet, p, "kc-alice", "", "", nil); code != http.StatusForbidden {
			t.Errorf("%s: want 403, got %d", p, code)
		}
	}
	// Entitled by group: allowed, so the 403s above are the entitlement check.
	if code, _, _ := f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "desk-users", "", nil); code != http.StatusOK {
		t.Errorf("entitled: %d", code)
	}
	if n := len(rec.downloads()); n != 1 {
		t.Fatalf("backend calls after refusals: %d", n)
	}

	// Bad paths and ids: 404, no backend call.
	for _, p := range []string{
		"/ui/api/workspaces/desk/archive",
		"/ui/api/workspaces/desk/home/other",
		"/ui/api/workspaces/desk/home/",
		dlBase + "snapshots/",
		dlBase + "snapshots/..",
		dlBase + "snapshots/../x",
		dlBase + "snapshots/%2e%2e",
		dlBase + "snapshots/20250101T120000Z%2Fx",
		dlBase + "snapshots/20250101T120000Z/../archive",
		dlBase + "snapshots/20250101T120000Z-0001",
		dlBase + "snapshots/20250101T120000",
		dlBase + "snapshots/2025-01-01",
		dlBase + "snapshots/" + strings.Repeat("1", 300),
		dlBase + "archive/extra",
	} {
		if code, _, _ := f.do(t, http.MethodGet, p, "kc-alice", "desk-users", "", nil); code != http.StatusNotFound {
			t.Errorf("%s: want 404, got %d", p, code)
		}
	}
	if n := len(rec.downloads()); n != 1 {
		t.Errorf("backend calls after bad ids: %d", n)
	}
}

func TestUIDownloadBackendErrorsAreSanitized(t *testing.T) {
	f, rec, _ := newHomeUIFixture(t)
	rec.dlErr = errors.New("snapshot not found")
	code, body, _ := f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil)
	if code != http.StatusBadGateway || !strings.Contains(body, "snapshot not found") {
		t.Errorf("gateway answer: %d %s", code, body)
	}
	// A transport error names internal hosts: the caller must not see them.
	rec.dlErr = &url.Error{Op: "Get", URL: "http://gateway.internal:8080/control/v1/x", Err: errors.New("dial tcp 10.0.0.5:8080: connection refused")}
	code, body, _ = f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil)
	if code != http.StatusBadGateway || !strings.Contains(body, errBackendUnavailable) {
		t.Errorf("transport error: %d %s", code, body)
	}
	for _, leak := range []string{"gateway.internal", "10.0.0.5", "8080", "control/v1"} {
		if strings.Contains(body, leak) {
			t.Errorf("response leaks %q: %s", leak, body)
		}
	}
}

func TestUIDownloadWithoutHomeBackend(t *testing.T) {
	f := newUIFixture(t)
	code, body, _ := f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil)
	if code != http.StatusNotFound || !strings.Contains(body, "not available") {
		t.Errorf("no home backend: %d %s", code, body)
	}
	if code, _, _ := f.do(t, http.MethodGet, "/ui/api/workspaces/desk", "kc-alice", "", "", nil); code != http.StatusNotFound {
		t.Errorf("path without /home/: %d", code)
	}
}

// The console stops a download at maxDownloadBytes and aborts the connection,
// so the client cannot mistake the cut stream for a complete archive.
func TestUIDownloadCapAborts(t *testing.T) {
	old := maxDownloadBytes
	maxDownloadBytes = 4
	defer func() { maxDownloadBytes = old }()
	f, rec, _ := newHomeUIFixture(t)
	rec.dlResp = adminResp("TARDATA")
	func() {
		defer func() {
			if r := recover(); r != http.ErrAbortHandler {
				t.Fatalf("oversize download: recovered %v, want http.ErrAbortHandler", r)
			}
		}()
		f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil)
	}()
	rec.dlResp = adminResp("TAR")
	if code, body, _ := f.do(t, http.MethodGet, dlBase+"archive", "kc-alice", "", "", nil); code != http.StatusOK || body != "TAR" {
		t.Fatalf("download under the cap: %d %q", code, body)
	}
}
