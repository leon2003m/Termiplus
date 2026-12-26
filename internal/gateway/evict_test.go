package gateway

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"termiplus/internal/naming"
)

// sandbox opens alice's or bob's temporary workspace for one chat.
func (h *harness) sandbox(t *testing.T, user, chat string, want int) {
	t.Helper()
	if code, b := h.getChat(t, "/p/scratch/files/cwd", user, chat, testAPIKey); code != want {
		t.Fatalf("%s/%s: %d %s, want %d", user, chat, code, b, want)
	}
	h.settle(t, naming.Ephemeral(user, chat, "scratch"))
	time.Sleep(2 * time.Millisecond) // distinct last-used times
}

func (h *harness) wantSandboxes(t *testing.T, user string, chats map[string]bool) {
	t.Helper()
	for chat, want := range chats {
		if got := h.ctr(naming.Ephemeral(user, chat, "scratch")) != nil; got != want {
			t.Errorf("sandbox %s/%s exists: %t, want %t", user, chat, got, want)
		}
	}
}

// The policy "scratch" of the harness allows two sandboxes per user.

func TestEvictionFreesTheGlobalSlotToo(t *testing.T) {
	h := newHarness(t)
	h.g.mgr.maxRunning = 2
	h.sandbox(t, "alice", "c1", 200)
	h.sandbox(t, "alice", "c2", 200)
	h.sandbox(t, "alice", "c3", 200)
	h.wantSandboxes(t, "alice", map[string]bool{"c1": false, "c2": true, "c3": true})
}

func TestRefusedStartDeletesNothing(t *testing.T) {
	t.Run("a stopped victim frees no slot", func(t *testing.T) {
		h := newHarness(t)
		h.g.mgr.maxRunning = 2
		h.sandbox(t, "alice", "c1", 200)
		h.sandbox(t, "alice", "c2", 200)
		h.stopBehindGateway(naming.Ephemeral("alice", "c1", "scratch"))
		h.sandbox(t, "bob", "c1", 200)
		h.sandbox(t, "alice", "c3", http.StatusServiceUnavailable)
		h.wantSandboxes(t, "alice", map[string]bool{"c1": true, "c2": true, "c3": false})
	})
	t.Run("already over the limit", func(t *testing.T) {
		h := newHarness(t)
		h.sandbox(t, "alice", "c1", 200)
		h.sandbox(t, "alice", "c2", 200)
		h.sandbox(t, "bob", "c1", 200)
		h.g.mgr.maxRunning = 2
		h.sandbox(t, "alice", "c3", http.StatusServiceUnavailable)
		h.wantSandboxes(t, "alice", map[string]bool{"c1": true, "c2": true, "c3": false})
	})
	t.Run("not enough idle victims", func(t *testing.T) {
		h := newHarness(t)
		h.g.mgr.maxRunning = 0
		h.sandbox(t, "alice", "c1", 200)
		h.hold(t, "/p/scratch", "alice", "c2")
		pol := h.g.cfg.Policies["scratch"]
		pol.MaxPerUser = 1
		h.g.cfg.Policies["scratch"] = pol
		h.sandbox(t, "alice", "c3", http.StatusTooManyRequests)
		h.wantSandboxes(t, "alice", map[string]bool{"c1": true, "c2": true, "c3": false})
	})
}

// A sandbox whose lock is held (it is being started, removed or checked) is
// never a victim, and nobody waits for that lock.
func TestEvictionSkipsLockedSandboxes(t *testing.T) {
	h := newHarness(t)
	h.g.mgr.maxRunning = 0
	h.sandbox(t, "alice", "c1", 200)
	h.sandbox(t, "alice", "c2", 200)
	l1 := h.g.mgr.lockFor(naming.Ephemeral("alice", "c1", "scratch"))
	l1.Lock()
	defer l1.Unlock()
	h.sandbox(t, "alice", "c3", 200)
	h.wantSandboxes(t, "alice", map[string]bool{"c1": true, "c2": false, "c3": true})

	l3 := h.g.mgr.lockFor(naming.Ephemeral("alice", "c3", "scratch"))
	l3.Lock()
	defer l3.Unlock()
	h.sandbox(t, "alice", "c4", http.StatusTooManyRequests)
	h.wantSandboxes(t, "alice", map[string]bool{"c1": true, "c3": true, "c4": false})
}

// Docker answers 409 when a removal is already in progress. The sandbox may
// still exist, so the start fails instead of counting its slot as free.
func TestEvictionConflictIsAnError(t *testing.T) {
	h := newHarness(t)
	h.g.mgr.maxRunning = 0
	h.sandbox(t, "alice", "c1", 200)
	h.sandbox(t, "alice", "c2", 200)
	name := naming.Ephemeral("alice", "c1", "scratch")
	h.docker.mu.Lock()
	h.docker.failCode = http.StatusConflict
	h.docker.mu.Unlock()
	h.failNext("DELETE /containers/"+name, 1)
	deleted := h.g.mgr.stats.sandboxesDeleted.Load()
	h.sandbox(t, "alice", "c3", http.StatusBadGateway)
	h.wantSandboxes(t, "alice", map[string]bool{"c1": true, "c2": true, "c3": false})
	if n := h.g.mgr.stats.sandboxesDeleted.Load(); n != deleted {
		t.Errorf("the failed removal was counted as a deletion")
	}
	h.g.mgr.mu.Lock()
	known := h.g.mgr.instances[name] != nil
	h.g.mgr.mu.Unlock()
	if !known {
		t.Error("the gateway forgot a sandbox that still exists")
	}
	// The locks are free again, so the next try succeeds.
	h.sandbox(t, "alice", "c3", 200)
	h.wantSandboxes(t, "alice", map[string]bool{"c1": false, "c2": true, "c3": true})
}

// Requests to sandboxes that other requests want to evict either work or are
// refused with 429. No request loses its container while it runs.
func TestConcurrentUseAndEviction(t *testing.T) {
	h := newHarness(t)
	h.g.mgr.maxRunning = 0
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				code, b := h.getChat(t, "/p/scratch/files/cwd", "alice", fmt.Sprintf("c%d", i%4), testAPIKey)
				if code != 200 && code != http.StatusTooManyRequests {
					t.Errorf("c%d: %d %s", i%4, code, b)
				}
			}
		}()
	}
	wg.Wait()
	h.g.mgr.mu.Lock()
	defer h.g.mgr.mu.Unlock()
	for name, l := range h.g.mgr.locks {
		if !l.TryLock() {
			t.Errorf("the lock of %s is still held", name)
		}
	}
}
