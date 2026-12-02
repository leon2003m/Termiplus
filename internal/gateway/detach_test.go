package gateway

import (
	"context"
	"testing"
	"time"
)

// A client that disconnects while its workspace starts must not cancel the
// start: the container ends up ready and the next ensure reuses it.
func TestEnsureSurvivesClientCancel(t *testing.T) {
	h := newHarness(t)
	h.docker.gate = make(chan struct{})
	h.docker.inStart = make(chan struct{}, 4)
	m := h.g.mgr
	pol := m.policies["default"]

	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, err := m.ensure(ctx, "alice", "", "default", pol)
		errc <- err
	}()
	select {
	case <-h.docker.inStart:
	case <-time.After(5 * time.Second):
		t.Fatal("start request never reached docker")
	}
	cancel() // the client goes away during docker start
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("cancelled caller got no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled caller did not return")
	}

	// A second request waits for the in-flight start instead of starting again.
	type res struct {
		inst *instance
		err  error
	}
	rc := make(chan res, 1)
	go func() {
		inst, err := m.ensure(t.Context(), "alice", "", "default", pol)
		rc <- res{inst, err}
	}()
	time.Sleep(100 * time.Millisecond)
	close(h.docker.gate)
	select {
	case r := <-rc:
		if r.err != nil || r.inst == nil || !r.inst.ready {
			t.Fatalf("second ensure: %v %v", r.inst, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second ensure did not finish")
	}
	h.docker.mu.Lock()
	defer h.docker.mu.Unlock()
	if h.docker.starts != 1 {
		t.Fatalf("starts = %d, want 1", h.docker.starts)
	}
}
