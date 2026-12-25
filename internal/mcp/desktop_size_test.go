package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

type sizeRecorder struct {
	*StubBackend
	sets []string // "user|workspace|size"
	err  error
}

func (s *sizeRecorder) DesktopSize(context.Context, Principal, string) (json.RawMessage, error) {
	return json.RawMessage(`{"workspace":"desk","size":"1280x800","default":"1280x800"}`), nil
}

func (s *sizeRecorder) SetDesktopSize(_ context.Context, p Principal, ws, size string) (json.RawMessage, error) {
	s.sets = append(s.sets, p.UserID+"|"+ws+"|"+size)
	if s.err != nil {
		return nil, s.err
	}
	return json.RawMessage(`{"workspace":"desk","size":"` + size + `"}`), nil
}

func sizeFixture(t *testing.T) (uiFixture, *sizeRecorder, *Server) {
	t.Helper()
	ids, err := OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = ids.Record("kc-alice", "owui-alice")
	b := &sizeRecorder{StubBackend: NewStubBackend("https://gw.example")}
	audit, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"), 0)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ProxyHeaderAuthenticator{}, b, "test").WithIdentities(ids).WithAuditLog(audit)
	return uiFixture{ui: NewUI(srv, ids), backend: b.StubBackend}, b, srv
}

func TestUIDesktopSize(t *testing.T) {
	f, b, srv := sizeFixture(t)
	const path, body = "/ui/api/desktop-size/desk", `{"size":"1920x1080"}`
	if code, out, _ := f.do(t, http.MethodGet, path, "kc-alice", "", "", nil); code != http.StatusOK || !strings.Contains(out, `"size":"1280x800"`) {
		t.Fatalf("get: %d %s", code, out)
	}
	for name, hdr := range map[string]map[string]string{
		"no CSRF header": {uiCSRFHeader: ""},
		"foreign Origin": {"Origin": "https://evil.example"},
		"no Origin":      {"Origin": ""},
	} {
		if code, _, _ := f.do(t, http.MethodPost, path, "kc-alice", "", body, hdr); code != http.StatusForbidden {
			t.Errorf("%s: %d", name, code)
		}
	}
	for name, c := range map[string]struct {
		sub, path, body string
		want            int
	}{
		"not signed in": {"", path, body, 401},
		"not linked":    {"kc-eve", path, body, 409},
		"no size":       {"kc-alice", path, `{}`, 400},
		"other field":   {"kc-alice", path, `{"size":"1920x1080","user":"x"}`, 400},
		"temporary":     {"kc-alice", "/ui/api/desktop-size/default", body, 400},
		"unknown":       {"kc-alice", "/ui/api/desktop-size/nope", body, 400},
		"path":          {"kc-alice", "/ui/api/desktop-size/a/b", body, 404},
	} {
		if code, out, _ := f.do(t, http.MethodPost, c.path, c.sub, "", c.body, nil); code != c.want {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	// Entitlement, as for reset.
	e, err := ParseEntitlements([]byte(`{"default":"allow","workspaces":{"desk":["devs"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	srv.WithEntitlements(e)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if code, _, _ := f.do(t, method, path, "kc-alice", "", body, nil); code != http.StatusForbidden {
			t.Errorf("%s without entitlement: %d", method, code)
		}
	}
	if len(b.sets) != 0 {
		t.Fatalf("refused requests reached the backend: %v", b.sets)
	}
	if code, out, _ := f.do(t, http.MethodPost, path, "kc-alice", "devs", body, nil); code != http.StatusOK {
		t.Fatalf("set: %d %s", code, out)
	}
	if len(b.sets) != 1 || b.sets[0] != "owui-alice|desk|1920x1080" {
		t.Fatalf("sets: %v", b.sets)
	}
	// A failed restart: the gateway's text. The audit log records changes,
	// failures and the refusal.
	b.err = &gatewayError{method: "POST", status: 502, detail: "the new size is saved, but the workspace could not be restarted"}
	if code, out, _ := f.do(t, http.MethodPost, path, "kc-alice", "devs", body, nil); code != http.StatusBadRequest || !strings.HasPrefix(out, `{"error":"the new size is saved`) {
		t.Fatalf("failure: %d %s", code, out)
	}
	entries, err := srv.auditLog.Read(AuditFilter{Tool: "set_desktop_size"})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]int{}
	for _, a := range entries {
		outcomes[a.Outcome]++
	}
	// The errors: temporary and unknown workspace, and the failed restart.
	if outcomes["ok"] != 1 || outcomes["error"] != 3 || outcomes["denied"] != 1 {
		t.Fatalf("audit: %v", outcomes)
	}
}

func TestDesktopSizeIsNoModelTool(t *testing.T) {
	_, b, srv := sizeFixture(t)
	for _, spec := range srv.listTools() {
		if strings.Contains(spec.Name, "desktop_size") {
			t.Errorf("listed: %s", spec.Name)
		}
	}
	for _, name := range []string{"get_desktop_size", "set_desktop_size"} {
		raw, _ := json.Marshal(map[string]any{"name": name, "arguments": map[string]any{"workspace": "desk", "size": "1920x1080"}})
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set(proxyUserHeader, "kc-alice")
		req.Header.Set(confirmHeader, "1")
		if _, rerr := srv.callTool(req, raw); rerr == nil || rerr.Code != codeForbidden {
			t.Errorf("%s: %+v", name, rerr)
		}
	}
	if len(b.sets) != 0 {
		t.Fatalf("a model call reached the backend: %v", b.sets)
	}
}

func TestGatewayBackendDesktopSize(t *testing.T) {
	var seen []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-User-Id")+" "+r.Header.Get("X-Control-Key"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer gw.Close()
	b := NewGatewayBackend(gw.URL, "", "key", "")
	p := Principal{UserID: "alice"}
	if _, err := b.DesktopSize(context.Background(), p, "desk"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetDesktopSize(context.Background(), p, "desk", "1920x1080"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetDesktopSize(context.Background(), p, "a/b", "1920x1080"); err == nil {
		t.Fatal("hostile name accepted")
	}
	want := []string{"GET /control/v1/workspaces/desk/desktop-size alice key", "POST /control/v1/workspaces/desk/desktop-size alice key"}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%v", seen)
	}
}
