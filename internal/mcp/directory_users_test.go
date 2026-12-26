package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// keycloakFake serves the token endpoint and a /users list of n users.
type keycloakFake struct {
	*httptest.Server
	mu    sync.Mutex
	pages []string // raw query of each /users call
	auth  []string
}

func newKeycloakFake(t *testing.T, total int, usersStatus int) *keycloakFake {
	t.Helper()
	k := &keycloakFake{}
	k.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/realms/termiplus/protocol/openid-connect/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":300}`))
		case "/admin/realms/termiplus/users":
			k.mu.Lock()
			k.pages = append(k.pages, r.URL.RawQuery)
			k.auth = append(k.auth, r.Header.Get("Authorization"))
			k.mu.Unlock()
			if usersStatus != 200 {
				http.Error(w, "secret backend text", usersStatus)
				return
			}
			first, _ := strconv.Atoi(r.URL.Query().Get("first"))
			max, _ := strconv.Atoi(r.URL.Query().Get("max"))
			var parts []string
			for i := first; i < first+max && i < total; i++ {
				parts = append(parts, fmt.Sprintf(`{"id":"id%d","username":"u%d","enabled":true}`, i, i))
			}
			_, _ = w.Write([]byte("[" + strings.Join(parts, ",") + "]"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(k.Close)
	return k
}

func TestKeycloakUsersPagesThroughRealm(t *testing.T) {
	k := newKeycloakFake(t, 1001, 200)
	dir, err := NewKeycloakDirectory(k.URL, "termiplus", "c", "s")
	if err != nil {
		t.Fatal(err)
	}
	users, err := dir.Users(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1001 || users[0].Username != "u0" || users[1000].ID != "id1000" {
		t.Fatalf("got %d users", len(users))
	}
	if len(k.pages) != 3 {
		t.Fatalf("want 3 pages, got %v", k.pages)
	}
	for i, q := range k.pages {
		if !strings.Contains(q, "first="+strconv.Itoa(i*500)) || !strings.Contains(q, "max=500") || !strings.Contains(q, "briefRepresentation=true") {
			t.Fatalf("page %d query %q", i, q)
		}
		if k.auth[i] != "Bearer tok" {
			t.Fatalf("page %d auth %q", i, k.auth[i])
		}
	}
}

func TestKeycloakUsersExactPageBoundaryAndEmpty(t *testing.T) {
	// 500 users exactly: one full page, then an empty page ends the loop.
	k := newKeycloakFake(t, 500, 200)
	dir, _ := NewKeycloakDirectory(k.URL, "termiplus", "c", "s")
	users, err := dir.Users(context.Background())
	if err != nil || len(users) != 500 || len(k.pages) != 2 {
		t.Fatalf("got %d users, %d pages, %v", len(users), len(k.pages), err)
	}
	k0 := newKeycloakFake(t, 0, 200)
	dir0, _ := NewKeycloakDirectory(k0.URL, "termiplus", "c", "s")
	users, err = dir0.Users(context.Background())
	if err != nil || len(users) != 0 {
		t.Fatalf("empty realm: %d, %v", len(users), err)
	}
}

func TestKeycloakUsersErrorHidesBackendText(t *testing.T) {
	k := newKeycloakFake(t, 3, 500)
	dir, _ := NewKeycloakDirectory(k.URL, "termiplus", "c", "s")
	users, err := dir.Users(context.Background())
	if err == nil || users != nil {
		t.Fatalf("got %v, %v", users, err)
	}
	if strings.Contains(err.Error(), "secret backend text") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("error should carry the status only: %q", err)
	}
}

// Only a 404 says that a user does not exist.
func TestKeycloakUser(t *testing.T) {
	status, body := 200, `{"id":"u-1","username":"erin","enabled":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":300}`))
			return
		}
		if r.URL.Path != "/admin/realms/termiplus/users/u-1" {
			t.Errorf("path %q", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	dir, _ := NewKeycloakDirectory(srv.URL, "termiplus", "c", "s")
	if u, err := dir.User(context.Background(), "u-1"); err != nil || u == nil || !u.Enabled || u.Username != "erin" {
		t.Fatalf("%+v %v", u, err)
	}
	status = 404
	if u, err := dir.User(context.Background(), "u-1"); err != nil || u != nil {
		t.Fatalf("404: %+v %v", u, err)
	}
	for _, status = range []int{401, 403, 500, 503} {
		if _, err := dir.User(context.Background(), "u-1"); err == nil {
			t.Errorf("%d must be an error", status)
		}
	}
	status = 200
	for _, body = range []string{"{}", "<html>", `{"id":"u-2"}`} {
		if _, err := dir.User(context.Background(), "u-1"); err == nil {
			t.Errorf("answer %q must be an error", body)
		}
	}
}

func TestKeycloakUsersMalformedAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":300}`))
			return
		}
		_, _ = w.Write([]byte(`{"not":"a list"`))
	}))
	defer srv.Close()
	dir, _ := NewKeycloakDirectory(srv.URL, "termiplus", "c", "s")
	if _, err := dir.Users(context.Background()); err == nil {
		t.Fatal("malformed user list must fail")
	}
}
