package gateway

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"termiplus/internal/naming"
)

// hold opens a transfer that stays in progress until h.get(".../release").
// The returned function cancels it from the client's side.
func (h *harness) hold(t *testing.T, prefix, user, chat string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.gw.URL+prefix+"/hold", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	req.Header.Set("X-User-Id", user)
	if chat != "" {
		req.Header.Set("X-Session-Id", chat)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "start\n" {
		t.Fatalf("transfer did not start: %d %q %v", resp.StatusCode, line, err)
	}
	return resp, cancel
}

// settle waits until the gateway has finished every request on a container. A
// client can have the whole answer before the gateway counts the request as
// done, which also renews the last use.
func (h *harness) settle(t *testing.T, name string) {
	t.Helper()
	eventually(t, "no request in progress on "+name, func() bool {
		h.g.mgr.mu.Lock()
		defer h.g.mgr.mu.Unlock()
		inst := h.g.mgr.instances[name]
		return inst == nil || inst.requests == 0
	})
}

// makeIdle moves the last use of every instance far beyond its idle timeout.
func (h *harness) makeIdle() {
	h.g.mgr.mu.Lock()
	defer h.g.mgr.mu.Unlock()
	for _, inst := range h.g.mgr.instances {
		inst.lastUsed = time.Now().Add(-24 * time.Hour)
	}
}

func (h *harness) running(name string) bool {
	h.docker.mu.Lock()
	defer h.docker.mu.Unlock()
	c := h.docker.ctrs[name]
	return c != nil && c.running
}

func (h *harness) openSessions(t *testing.T) int {
	t.Helper()
	m, err := h.g.Metrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return m.OpenSessions
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not reached: %s", what)
		}
	}
}

// A transfer that takes longer than the idle time keeps its workspace. When
// it ends, or when the client gives up, the workspace becomes idle again.
func TestTransferBeyondIdleTimeKeepsWorkspace(t *testing.T) {
	for _, how := range []string{"completed", "cancelled"} {
		t.Run(how, func(t *testing.T) {
			h := newHarness(t)
			name := naming.Container("alice", "default")
			resp, cancel := h.hold(t, "", "alice", "")
			h.makeIdle()
			h.g.mgr.reap(t.Context())
			if !h.running(name) {
				t.Fatal("the reaper stopped a workspace with a transfer in progress")
			}
			if how == "completed" {
				h.get(t, "/release", "alice", testAPIKey)
				if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "end\n" {
					t.Fatalf("transfer was cut: %q %v", rest, err)
				}
			} else {
				cancel()
			}
			eventually(t, "the idle workspace is stopped after the transfer", func() bool {
				h.makeIdle()
				h.g.mgr.reap(t.Context())
				return !h.running(name)
			})
		})
	}
}

// A new sandbox must not delete one with a transfer in progress, even when
// that one was used least recently.
func TestTransferProtectsSandboxFromEviction(t *testing.T) {
	h := newHarness(t)
	h.g.mgr.maxRunning = 0
	h.hold(t, "/p/scratch", "alice", "c1")
	time.Sleep(2 * time.Millisecond)
	h.getChat(t, "/p/scratch/files/cwd", "alice", "c2", testAPIKey)
	h.settle(t, naming.Ephemeral("alice", "c2", "scratch"))
	if code, b := h.getChat(t, "/p/scratch/files/cwd", "alice", "c3", testAPIKey); code != 200 {
		t.Fatalf("c3: %d %s", code, b)
	}
	if !h.running(naming.Ephemeral("alice", "c1", "scratch")) {
		t.Fatal("the sandbox with a transfer in progress was deleted")
	}
	if h.running(naming.Ephemeral("alice", "c2", "scratch")) {
		t.Fatal("the idle sandbox should have been deleted")
	}
}

// Another request can refresh the cached instance while a WebSocket is open.
// The count must follow the running container: no leak after the close.
func TestRefreshKeepsWebSocketCount(t *testing.T) {
	h := newHarness(t)
	name := naming.Container("alice", "default")
	c := wsAuthEcho(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer c.Close()
	h.g.mgr.invalidate(name)
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("refresh: %d %s", code, b)
	}
	if n := h.openSessions(t); n != 1 {
		t.Fatalf("open sessions after the refresh: %d, want 1", n)
	}
	h.makeIdle()
	h.g.mgr.reap(t.Context())
	if !h.running(name) {
		t.Fatal("the reaper stopped a workspace with an open WebSocket")
	}
	c.Close()
	eventually(t, "no open session after the close", func() bool { return h.openSessions(t) == 0 })
	h.settle(t, name)
	h.makeIdle()
	h.g.mgr.reap(t.Context())
	if h.running(name) {
		t.Fatal("the idle workspace was not stopped")
	}
}

// A WebSocket of a stopped container does not count for the next start, and
// its late close must not make the new count negative.
func TestReplacementResetsWebSocketCount(t *testing.T) {
	h := newHarness(t)
	name := naming.Container("alice", "default")
	old := wsAuthEcho(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer old.Close()
	h.stopBehindGateway(name)
	if code, b := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("restart: %d %s", code, b)
	}
	if n := h.openSessions(t); n != 0 {
		t.Fatalf("open sessions after a restart: %d, want 0", n)
	}
	c := wsAuthEcho(t, h.gw.URL, "/api/terminals/sess1", "alice")
	defer c.Close()
	old.Close()
	time.Sleep(50 * time.Millisecond)
	if n := h.openSessions(t); n != 1 {
		t.Fatalf("open sessions after the old socket closed: %d, want 1", n)
	}
}

// A request reserves only a container that the gateway still keeps. A refresh
// of the cached instance keeps the reservation; a removal ends it.
func TestReserveNeedsTheCurrentContainer(t *testing.T) {
	h := newHarness(t)
	m := h.g.mgr
	pol := h.g.cfg.Policies["default"]
	ensure := func() *instance {
		t.Helper()
		inst, err := m.ensure(t.Context(), "alice", "", "default", pol)
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}
	old := ensure()
	m.invalidate(old.name)
	if ensure() == old {
		t.Fatal("the instance was not refreshed")
	}
	if !m.reserve(old) {
		t.Fatal("a refresh of the same running container lost it")
	}
	m.unreserve(old)
	if err := m.remove(t.Context(), "alice", old.name); err != nil {
		t.Fatal(err)
	}
	if m.reserve(old) {
		t.Fatal("reserved a removed container")
	}
	if ensure(); m.reserve(old) {
		t.Fatal("reserved the predecessor of the current container")
	}
}
