package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerIdentityUsesRoleMap(t *testing.T) {
	var nilSrv *Server
	if got := nilSrv.identity(); got.Roles != nil || got.OWUIKey != "" {
		t.Fatalf("nil server: want zero authenticator, got %+v", got)
	}
	roles, err := NewRoleMap(nil, []string{"org-admins"})
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer().WithRoles(roles)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(proxyUserHeader, "alice")
	req.Header.Set(proxyGroupsHeader, "org-admins")
	p, err := s.identity().Authenticate(req)
	if err != nil || !p.HasRole(RoleAdmin) {
		t.Fatalf("mapped group should grant admin: %+v %v", p, err)
	}
	// an unmapped server must not grant the role from the same header
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set(proxyUserHeader, "alice")
	req2.Header.Set(proxyGroupsHeader, "org-admins")
	p, err = newTestServer().identity().Authenticate(req2)
	if err != nil || p.HasRole(RoleAdmin) {
		t.Fatalf("no role map: must not grant admin: %+v %v", p, err)
	}
}

func TestFindTool(t *testing.T) {
	s := newTestServer()
	if tl := s.findTool("list_workspaces"); tl == nil || tl.name != "list_workspaces" {
		t.Fatalf("known tool not found: %+v", tl)
	}
	for _, name := range []string{"", "nope", "LIST_WORKSPACES"} {
		if s.findTool(name) != nil {
			t.Errorf("findTool(%q) should be nil", name)
		}
	}
}

func TestAuditLogOpenAndRotateErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := OpenAuditLog(filepath.Join(dir, "missing", "audit.log"), 0); err == nil {
		t.Fatal("opening in a missing directory must fail")
	}
	path := filepath.Join(dir, "audit.log")
	a, err := OpenAuditLog(path, 50)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("audit log mode %v, want 0600", st.Mode().Perm())
	}
	if err := a.Append(AuditEntry{Actor: "a", Tool: "t", Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// make the rotation target unusable: a non-empty directory cannot be replaced
	if err := os.MkdirAll(filepath.Join(path+".1", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Append(AuditEntry{Actor: "a", Tool: "t", Time: time.Now()}); err == nil {
		t.Fatal("rotation onto a non-empty directory must surface an error")
	}
}

func TestAuditReadFilters(t *testing.T) {
	a, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"), 0)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, e := range []AuditEntry{
		{Actor: "a", Tool: "x", Time: base},
		{Actor: "b", Tool: "x", Time: base.Add(time.Hour)},
		{Actor: "a", Tool: "y", Time: base.Add(2 * time.Hour)},
	} {
		if err := a.Append(e); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	for _, c := range []struct {
		name string
		f    AuditFilter
		want []string // tools, newest first
	}{
		{"all", AuditFilter{}, []string{"y", "x", "x"}},
		{"actor", AuditFilter{Actor: "a"}, []string{"y", "x"}},
		{"tool", AuditFilter{Tool: "x"}, []string{"x", "x"}},
		{"since", AuditFilter{Since: base.Add(time.Hour)}, []string{"y", "x"}},
		{"limit", AuditFilter{Limit: 1}, []string{"y"}},
		{"no match", AuditFilter{Actor: "zzz"}, nil},
	} {
		got, err := a.Read(c.f)
		if err != nil {
			t.Fatal(err)
		}
		var tools []string
		for _, e := range got {
			tools = append(tools, e.Tool)
		}
		if strings.Join(tools, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: got %v, want %v", c.name, tools, c.want)
		}
	}
}

func TestKeycloakAccessTokenFailures(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"status", http.StatusForbidden, `{"access_token":"t"}`, "status 403"},
		{"empty token", http.StatusOK, `{"access_token":""}`, "no access token"},
		{"not json", http.StatusOK, `<html>`, "no access token"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		k, err := NewKeycloakDirectory(srv.URL, "r", "id", "secret")
		if err != nil {
			t.Fatal(err)
		}
		_, err = k.accessToken(context.Background())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: error leaks the secret: %v", c.name, err)
		}
	}
}

func TestKeycloakTokenLifetimeAndAdminReauth(t *testing.T) {
	var tokens atomic.Int32
	var adminStatus atomic.Int32
	adminStatus.Store(http.StatusUnauthorized)
	var sawAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			tokens.Add(1)
			// 40s lifetime: not above a minute, so it is cached for half of it
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":40}`))
			return
		}
		sawAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(int(adminStatus.Load()))
		_, _ = w.Write([]byte(`secret backend detail`))
	}))
	defer srv.Close()
	k, err := NewKeycloakDirectory(srv.URL, "r", "id", "secret")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = k.admin(ctx, http.MethodGet, "groups", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "status 401") || strings.Contains(err.Error(), "secret backend detail") {
		t.Fatalf("401 must surface as status only, got %v", err)
	}
	if sawAuth.Load() != "Bearer tok" {
		t.Fatalf("admin call sent %v", sawAuth.Load())
	}
	// 401 invalidates the cached token: the next call fetches a new one
	k.admin(ctx, http.MethodGet, "groups", nil, nil)
	if tokens.Load() != 2 {
		t.Fatalf("token fetched %d times, want 2 (refetch after 401)", tokens.Load())
	}
	k.mu.Lock()
	life := time.Until(k.expires)
	k.mu.Unlock()
	if life > 21*time.Second || life < 15*time.Second {
		t.Fatalf("short-lived token cached for %v, want about half of 40s", life)
	}
	adminStatus.Store(http.StatusOK)
	if err := k.admin(ctx, http.MethodPut, "users/x", nil, nil); err != nil {
		t.Fatalf("2xx without an output target: %v", err)
	}
}
