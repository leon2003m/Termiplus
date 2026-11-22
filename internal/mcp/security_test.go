package mcp

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// MCP-08: identity and groups come only from the exact proxy header names.
// Underscore look-alikes (which some proxies pass through while stripping the
// real header) name nobody, and with a role map a literal termiplus-admin
// group grants nothing unless listed.
func TestProxyIdentityHeaderLookalikes(t *testing.T) {
	m, err := NewRoleMap([]string{"ki-nutzer"}, []string{"ki-admin"})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		user  string
		roles []string
		err   bool
	}
	got := make(chan result, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := ProxyHeaderAuthenticator{Roles: m}.Authenticate(r)
		got <- result{p.UserID, p.Roles, err != nil}
	}))
	defer srv.Close()
	send := func(headers string) result {
		t.Helper()
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"+headers+"\r\n"); err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, c)
		select {
		case res := <-got:
			return res
		case <-time.After(5 * time.Second):
			t.Fatal("handler not reached")
		}
		return result{}
	}
	if r := send("X_Forwarded_User: alice\r\n"); !r.err {
		t.Errorf("underscore user header accepted as %q", r.user)
	}
	if r := send("X-Forwarded-User: alice\r\nX_Forwarded_Groups: ki-admin\r\nx_forwarded_groups: ki-admin\r\n"); r.err || len(r.roles) != 0 {
		t.Errorf("underscore groups header: %+v", r)
	}
	if r := send("X-Forwarded-User: alice\r\nX-Forwarded-Groups: " + RoleAdmin + "," + RolePersist + ",unmapped\r\n"); r.err || !reflect.DeepEqual(r.roles, []string{"unmapped"}) {
		t.Errorf("literal default role names granted with a custom map: %+v", r)
	}
	if r := send("X-Forwarded-User: alice\r\nX-Forwarded-Groups: /ki-admin\r\n"); r.err || !reflect.DeepEqual(r.roles, []string{"ki-admin", RoleAdmin}) {
		t.Errorf("mapped admin group: %+v", r)
	}
}

// MCP-07: in the console, the user is the signed-in subject's linked Open
// WebUI id and nothing else. Whatever bob adds (gateway, plugin or proxy
// look-alike headers, query parameters, alice's session id), every call the
// MCP server makes to the gateway names only bob.
func TestUIForgedIdentityNeverReachesGateway(t *testing.T) {
	var mu sync.Mutex
	var users []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		users = append(users, r.Method+" "+r.URL.Path+" as "+strings.Join(r.Header.Values("X-User-Id"), ","))
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/home/archive"):
			w.Header().Set("Content-Type", "application/x-tar")
			_, _ = w.Write(make([]byte, 1024))
		case r.URL.Path == "/control/v1/workspaces":
			_, _ = io.WriteString(w, `[{"name":"default","runtime":"runsc","persistent":true,"desktop":true}]`)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `[]`)
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	defer gw.Close()
	ids, err := OpenIdentityStore(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = ids.Record("kc-alice", "owui-alice")
	_ = ids.Record("kc-bob", "owui-bob")
	srv := NewServer(ProxyHeaderAuthenticator{}, NewGatewayBackend(gw.URL, "", "control-key", ""), "test").WithIdentities(ids)
	f := uiFixture{ui: NewUI(srv, ids)}

	forged := map[string]string{
		"X-User-Id":                      "owui-alice",
		owuiUserHeader:                   "owui-alice",
		owuiKeyHeader:                    "guess",
		"X-Forwarded-Email":              "alice@example.invalid",
		"X-Forwarded-Preferred-Username": "alice",
		"X-Auth-Request-User":            "kc-alice",
		"X_Forwarded_User":               "kc-alice",
	}
	const q = "?user=owui-alice&user_id=owui-alice&sub=kc-alice&as=alice"
	alice := "ot-u-" + strings.Repeat("a", 16) + "-default"
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/ui/api/me" + q, ""},
		{http.MethodGet, "/ui/api/sessions" + q, ""},
		{http.MethodPost, "/ui/api/sessions" + q, `{"workspace":"default","user":"owui-alice","user_id":"owui-alice"}`},
		{http.MethodDelete, "/ui/api/sessions/" + alice + q, ""},
		{http.MethodPost, "/ui/api/sessions/" + alice + "/reset" + q, ""},
		{http.MethodGet, "/ui/api/workspaces/default/home/archive" + q, ""},
		{http.MethodGet, "/ui/api/snapshots/default" + q, ""},
		{http.MethodGet, "/ui/api/desktops/" + alice + "/preview" + q, ""},
	} {
		code, body, _ := f.do(t, c.method, c.path, "kc-bob", "", c.body, forged)
		if strings.Contains(body, "owui-alice") || strings.Contains(body, "kc-alice") {
			t.Errorf("%s %s: response mentions alice (%d): %.200s", c.method, c.path, code, body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	asBob := 0
	for _, u := range users {
		if strings.HasSuffix(u, " as owui-bob") {
			asBob++
		} else if !strings.HasPrefix(u, "GET /control/v1/workspaces as ") || !strings.HasSuffix(u, " as ") {
			t.Errorf("gateway call not as bob: %q", u)
		}
	}
	t.Logf("gateway calls: %q", users)
	if asBob < 4 {
		t.Errorf("too few calls as bob to judge: %q", users)
	}
}
