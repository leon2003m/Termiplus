package gateway

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"termiplus/internal/naming"
	"termiplus/internal/netpolicy"
)

func terminalDumps() []string {
	terminalSeen.mu.Lock()
	defer terminalSeen.mu.Unlock()
	return append([]string(nil), terminalSeen.dumps...)
}

func resetTerminalDumps() {
	terminalSeen.mu.Lock()
	terminalSeen.dumps = nil
	terminalSeen.mu.Unlock()
}

// GW-03: with the control key, bob cannot act on alice's sessions by id. Each
// route answers 404 as for an unknown id, alice's containers, home and
// snapshot stay, and none of bob's requests reaches her terminals.
func TestControlCrossUserSessionOps(t *testing.T) {
	backups := withBackups(t, 3, true)
	h := newHarness(t, func(o *harnessOpts) {
		backups(o)
		base := o.gateway
		o.gateway = func(c *Config) {
			base(c)
			// desktop sessions, so preview and screen reach the owner check
			for _, ws := range []string{"default", "scratch"} {
				p := c.Policies[ws]
				p.Desktop = true
				c.Policies[ws] = p
			}
		}
	})
	var ids []string
	for _, ws := range []string{"default", "scratch"} {
		code, b := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"`+ws+`"}`)
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", ws, code, b)
		}
		var s sessionInfo
		if err := json.Unmarshal([]byte(b), &s); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	vol := naming.Volume("alice", "default")
	h.docker.mu.Lock()
	h.docker.files[vol] = map[string]string{"precious.txt": "1"}
	h.docker.mu.Unlock()
	if code, b := h.control(t, http.MethodPost, "workspaces/default/home/snapshots", testControlKey, "alice", ""); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("alice snapshot: %d %s", code, b)
	}
	_, snapsBefore := h.control(t, http.MethodGet, "workspaces/default/home/snapshots", testControlKey, "alice", "")
	ctrIDs := map[string]string{}
	for _, id := range ids {
		ctrIDs[id] = h.ctr(id).id
	}
	frame := nativeScreen(t)
	var screenHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		screenHits.Add(1)
		_, _ = w.Write(frame)
	}))
	defer up.Close()
	original := h.g.mgr.addrFor
	h.g.mgr.addrFor = func(name string, port int) string {
		if _, ok := ctrIDs[name]; ok {
			return strings.TrimPrefix(up.URL, "http://")
		}
		return original(name, port)
	}
	// alice herself reaches both image routes, so bob's 404 below is the
	// owner check and not a missing desktop
	for _, id := range ids {
		for _, path := range []string{"preview/" + id, "screen/" + id} {
			if code, b := h.control(t, http.MethodGet, path, testControlKey, "alice", ""); code != http.StatusOK {
				t.Fatalf("alice %s: %d %s", path, code, b)
			}
		}
	}
	screenHits.Store(0)

	resetTerminalDumps()
	for _, id := range ids {
		for _, op := range []struct{ method, path string }{
			{http.MethodDelete, "sessions/" + id},
			{http.MethodPost, "sessions/" + id + "/reset"},
			{http.MethodPost, "sessions/" + id + "/wipe-home"},
			{http.MethodGet, "preview/" + id},
			{http.MethodGet, "screen/" + id},
		} {
			if code, b := h.control(t, op.method, op.path, testControlKey, "bob", ""); code != http.StatusNotFound {
				t.Errorf("bob %s %s: want 404, got %d (%d bytes)", op.method, op.path, code, len(b))
			}
		}
	}
	if d := terminalDumps(); len(d) != 0 || screenHits.Load() != 0 {
		t.Errorf("bob's requests reached alice's terminal: %q, %d screenshots", d, screenHits.Load())
	}
	for id, want := range ctrIDs {
		if c := h.ctr(id); c == nil || c.id != want || !c.running {
			t.Errorf("alice's session %s was changed by bob", id)
		}
	}
	h.docker.mu.Lock()
	_, haveVol := h.docker.volumes[vol]
	precious := h.docker.files[vol]["precious.txt"]
	h.docker.mu.Unlock()
	if !haveVol || precious != "1" {
		t.Error("alice's home was changed by bob")
	}
	if _, after := h.control(t, http.MethodGet, "workspaces/default/home/snapshots", testControlKey, "alice", ""); after != snapsBefore {
		t.Errorf("alice's snapshots changed: %s -> %s", snapsBefore, after)
	}
}

// GW-06: what the workspace receives carries no gateway key, no cookie and
// no proxy token, over HTTP and over a WebSocket (key in the first frame).
// The query string passes through as the client sent it; the gateway never
// reads a key from it.
func TestConnectionSecretsNeverReachWorkspace(t *testing.T) {
	h := newHarness(t)
	resetTerminalDumps()

	req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/files/cwd", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	req.Header.Set("X-User-Id", "alice")
	req.Header.Set("Cookie", "_oauth2_proxy=cookie-secret")
	req.Header.Set("X-Proxy-Token", "proxy-token-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("files/cwd: %d", resp.StatusCode)
	}

	addr := strings.TrimPrefix(h.gw.URL, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	wsKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	fmt.Fprintf(c, "GET /api/terminals/s1 HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\nX-User-Id: alice\r\nCookie: sid=cookie-secret\r\nX-Proxy-Token: proxy-token-secret\r\n\r\n", addr, wsKey)
	br := bufio.NewReader(c)
	if r, err := http.ReadResponse(br, nil); err != nil || r.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake: %v %v", err, r)
	}
	auth, _ := json.Marshal(map[string]string{"type": "auth", "token": testAPIKey})
	if err := writeMaskedText(c, auth); err != nil {
		t.Fatal(err)
	}
	if err := writeMaskedText(c, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if op, p := readServerFrame(t, br); op != 0x2 || string(p) != "alice:hi" {
		t.Fatalf("echo: op=%d %q", op, p)
	}

	dumps := terminalDumps()
	sawFrame := false
	for _, d := range dumps {
		sawFrame = sawFrame || strings.HasPrefix(d, "frame ")
		for _, bad := range []string{testAPIKey, "cookie-secret", "proxy-token-secret", "\nCookie:", "\nX-Proxy-Token:"} {
			if strings.Contains("\n"+d, bad) {
				t.Errorf("workspace received %q in %q", bad, d)
			}
		}
	}
	if len(dumps) < 3 || !sawFrame {
		t.Fatalf("recorder saw too little: %q", dumps)
	}
}

// GW-07: each key opens only its own API, and only in its own header.
func TestKeyMatrix(t *testing.T) {
	adminOpt, _ := withAdmin(t)
	h := newHarness(t, func(o *harnessOpts) {
		adminOpt(o)
		admin := o.gateway
		o.gateway = func(c *Config) { admin(c); c.ControlKey = testControlKey }
	})
	keys := map[string]string{"gateway": testAPIKey, "control": testControlKey, "admin": testAdminKey}
	headers := map[string]func(string) (string, string){
		"gateway": func(k string) (string, string) { return "Authorization", "Bearer " + k },
		"control": func(k string) (string, string) { return controlKeyHeader, k },
		"admin":   func(k string) (string, string) { return adminKeyHeader, k },
	}
	paths := map[string]string{"gateway": "/files/cwd", "control": "/control/v1/workspaces", "admin": "/admin/netpolicy"}
	for api, path := range paths {
		for kn, key := range keys {
			for hn, header := range headers {
				req, _ := http.NewRequest(http.MethodGet, h.gw.URL+path, nil)
				req.Header.Set("X-User-Id", "alice")
				name, val := header(key)
				req.Header.Set(name, val)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				ok := resp.StatusCode == http.StatusOK
				if want := api == kn && kn == hn; ok != want {
					t.Errorf("%s key in %s header on %s: status %d", kn, hn, path, resp.StatusCode)
				}
			}
		}
	}
}

func TestKeysMustDiffer(t *testing.T) {
	dir := t.TempDir()
	store, err := netpolicy.NewStore(filepath.Join(dir, "p.json"), filepath.Join(dir, "h"), filepath.Join(dir, "r"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ control, admin string }{
		{testControlKey, testControlKey},
		{testControlKey, testAPIKey},
		{testAPIKey, testAdminKey},
	} {
		cfg := Config{
			APIKey: testAPIKey, KeySecret: testKeySecret,
			Policies:   map[string]Policy{"default": {Runtime: "runsc", MemoryMB: 1, CPUs: 1, Pids: 1}},
			ControlKey: c.control, AdminKey: c.admin, NetPolicy: store,
		}
		if _, err := New(cfg); err == nil {
			t.Errorf("control %q / admin %q accepted", c.control[:5], c.admin[:5])
		}
	}
}
