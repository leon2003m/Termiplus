package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopPreview(t *testing.T) {
	var h *harness
	h = newHarness(t, withDesktop(&h))
	_, body := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"desk"}`)
	var session sessionInfo
	_ = json.Unmarshal([]byte(body), &session)
	inst := h.g.mgr.streamTarget(session.ID, "alice")
	if inst == nil {
		t.Fatal("missing desktop")
	}
	var calls atomic.Int32
	var frame bytes.Buffer
	// A painted frame: an all-black one of a young desktop means "starting".
	painted := image.NewRGBA(image.Rect(0, 0, 320, 200))
	for y := 150; y < 200; y++ {
		for x := 0; x < 320; x++ {
			painted.Set(x, y, color.RGBA{180, 190, 200, 255})
		}
	}
	_ = png.Encode(&frame, painted)
	data := frame.Bytes()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/desktop/manage" || r.Header.Get("Authorization") != "Bearer "+h.g.mgr.containerKey(inst.name) || r.Header.Get("X-User-Id") != "alice" {
			t.Error("wrong execution target/auth")
		}
		// Open Terminal 0.19.4 ManageDesktopRequest: extra fields are a 422.
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != `{"method":"screenshot"}` || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("screenshot request: %q %v", body, err)
		}
		_, _ = w.Write(data)
	}))
	defer server.Close()
	orig := h.g.mgr.addrFor
	h.g.mgr.addrFor = func(name string, port int) string {
		if name == inst.name {
			return strings.TrimPrefix(server.URL, "http://")
		}
		return orig(name, port)
	}
	// Adopted instances have no stored terminal address or key. Capture must
	// derive both without calling ensure or starting the container.
	inst.addr, inst.key = "", ""
	get := func(key, user string) int {
		code, _ := h.control(t, http.MethodGet, "preview/"+session.ID, key, user, "")
		return code
	}
	if code := get("wrong", "alice"); code != 401 {
		t.Fatalf("auth: %d", code)
	}
	if code := get(testControlKey, "bob"); code != 404 {
		t.Fatalf("owner: %d", code)
	}
	for i := 0; i < 2; i++ {
		if code := get(testControlKey, "alice"); code != 200 {
			t.Fatalf("preview: %d", code)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("cache calls: %d", calls.Load())
	}
	// A frame captured shortly before the settle window ends keeps the short
	// TTL; it must not become valid for 30 s once the desktop is older.
	recaptured := func(label string) {
		t.Helper()
		before := calls.Load()
		if code := get(testControlKey, "alice"); code != 200 || calls.Load() != before+1 {
			t.Fatalf("%s: code %d, captures %d", label, code, calls.Load()-before)
		}
	}
	inst.startedAt = time.Now().Add(-121 * time.Second)
	inst.previewAt = time.Now().Add(-5 * time.Second)
	recaptured("settle frame after the window")
	// An adopted desktop has no startedAt; Docker's StartedAt applies.
	h.docker.mu.Lock()
	h.docker.ctrs[session.ID].started = time.Now().Add(-10 * time.Second).UTC().Format(time.RFC3339Nano)
	h.docker.mu.Unlock()
	inst.startedAt = time.Time{}
	inst.previewAt = time.Now().Add(-5 * time.Second)
	recaptured("adopted young desktop")
	// A restart outside the gateway: Docker's newer start time applies.
	inst.startedAt = time.Now().Add(-time.Hour)
	inst.previewAt = time.Now().Add(-5 * time.Second)
	recaptured("desktop restarted outside the gateway")
	// Control status reports the new start time, so the console applies its
	// ready gate and settle stamp after that restart.
	_, list := h.control(t, http.MethodGet, "sessions", testControlKey, "alice", "")
	var listed []sessionInfo
	_ = json.Unmarshal([]byte(list), &listed)
	found := false
	for _, s := range listed {
		if s.ID != session.ID {
			continue
		}
		found = true
		got, err := time.Parse(time.RFC3339, s.StartedAt)
		if err != nil || time.Since(got) > time.Minute {
			t.Fatalf("status started_at after external restart: %q", s.StartedAt)
		}
	}
	if !found {
		t.Fatalf("session %s not listed: %s", session.ID, list)
	}
	for _, bad := range [][]byte{[]byte("<svg/>"), bytes.Repeat([]byte{'x'}, 256<<10+1)} {
		inst.previewAt = inst.previewAt.Add(-time.Minute)
		data = bad
		if code := get(testControlKey, "alice"); code != 502 {
			t.Fatalf("invalid bytes: %d", code)
		}
	}
	h.docker.mu.Lock()
	h.docker.ctrs[session.ID].running = false
	h.docker.mu.Unlock()
	before := calls.Load()
	if code := get(testControlKey, "alice"); code != 404 {
		t.Fatalf("offline: %d", code)
	}
	if calls.Load() != before {
		t.Fatal("offline desktop executed command")
	}

}

// A workspace controls both response headers and body timing. Neither wait may
// reserve the gateway-wide decoder or make its owner's other requests exclusive.
func TestSlowWorkspaceDoesNotBlockOtherPreviews(t *testing.T) {
	for _, route := range []string{"preview"} {
		for _, phase := range []string{"headers", "body"} {
			t.Run(route+"/"+phase, func(t *testing.T) {
				var h *harness
				h = newHarness(t, withDesktop(&h))
				sessions := make(map[string]string)
				for _, user := range []string{"alice", "bob"} {
					code, body := h.control(t, http.MethodPost, "sessions", testControlKey, user, `{"workspace":"desk"}`)
					var session sessionInfo
					if code != 201 || json.Unmarshal([]byte(body), &session) != nil {
						t.Fatalf("create: %d %s", code, body)
					}
					sessions[user] = session.ID
				}
				var frame bytes.Buffer
				if err := png.Encode(&frame, paintedImage(320, 200)); err != nil {
					t.Fatal(err)
				}
				var slow atomic.Bool
				started := make(chan struct{}, 1)
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					if slow.Load() && r.Header.Get("X-User-Id") == "alice" {
						if phase == "body" {
							w.WriteHeader(http.StatusOK)
							w.(http.Flusher).Flush()
						}
						started <- struct{}{}
						select {
						case <-time.After(2 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
					_, _ = w.Write(frame.Bytes())
				}))
				defer upstream.Close()
				h.g.mgr.addrFor = func(string, int) string { return strings.TrimPrefix(upstream.URL, "http://") }
				type result struct {
					code int
					err  error
				}
				get := func(path, user string, timeout time.Duration) result {
					req, err := http.NewRequest(http.MethodGet, h.gw.URL+"/control/v1/"+path+"/"+sessions[user], nil)
					if err != nil {
						return result{err: err}
					}
					req.Header.Set(controlKeyHeader, testControlKey)
					req.Header.Set("X-User-Id", user)
					resp, err := (&http.Client{Timeout: timeout}).Do(req)
					if err != nil {
						return result{err: err}
					}
					defer resp.Body.Close()
					_, err = io.Copy(io.Discard, resp.Body)
					return result{resp.StatusCode, err}
				}
				slow.Store(true)
				done := make(chan result, 1)
				go func() { done <- get(route, "alice", 5*time.Second) }()
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("slow workspace was not fetched")
				}
				for i := 0; i < 2; i++ { // uncached and then cached for the other user
					if r := get("preview", "bob", time.Second); r.err != nil || r.code != 200 {
						t.Fatalf("slow %s blocked bob: %+v", phase, r)
					}
				}
				select {
				case r := <-done:
					if r.err != nil || r.code != 200 {
						t.Fatalf("slow request: %+v", r)
					}
				case <-time.After(4 * time.Second):
					t.Fatal("slow request did not finish")
				}
			})
		}
	}
}

func TestWorkspaceFetchDeadlineCoversHeadersAndBody(t *testing.T) {
	for _, route := range []string{"preview"} {
		for _, phase := range []string{"headers", "body"} {
			t.Run(route+"/"+phase, func(t *testing.T) {
				var h *harness
				h = newHarness(t, withDesktop(&h))
				_, body := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"desk"}`)
				var session sessionInfo
				if err := json.Unmarshal([]byte(body), &session); err != nil {
					t.Fatal(err)
				}
				cancelled := make(chan struct{})
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// The server sees a client disconnect only after the request
					// body is read, as Open Terminal does.
					_, _ = io.Copy(io.Discard, r.Body)
					if phase == "body" {
						w.WriteHeader(http.StatusOK)
						w.(http.Flusher).Flush()
					}
					<-r.Context().Done()
					close(cancelled)
				}))
				defer upstream.Close()
				h.g.mgr.addrFor = func(string, int) string { return strings.TrimPrefix(upstream.URL, "http://") }
				start := time.Now()
				code, _ := h.control(t, http.MethodGet, route+"/"+session.ID, testControlKey, "alice", "")
				if elapsed := time.Since(start); code != http.StatusGatewayTimeout || elapsed > 4*time.Second {
					t.Fatalf("unbounded workspace %s: status %d after %v", phase, code, elapsed)
				}
				select {
				case <-cancelled:
				case <-time.After(time.Second):
					t.Fatal("workspace fetch was not cancelled")
				}
			})
		}
	}
}

type previewDeadlineFailure struct {
	*httptest.ResponseRecorder
	calls atomic.Int32
}

func (w *previewDeadlineFailure) SetWriteDeadline(time.Time) error {
	if w.calls.Add(1) == 2 {
		return fmt.Errorf("dummy socket deadline failure")
	}
	return nil
}

func TestImageWriteStartFailureIsNotSuccess(t *testing.T) {
	var h *harness
	h = newHarness(t, withDesktop(&h))
	_, body := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"desk"}`)
	var session sessionInfo
	if err := json.Unmarshal([]byte(body), &session); err != nil {
		t.Fatal(err)
	}
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, paintedImage(1, 1)); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(imageData.Bytes()) }))
	defer upstream.Close()
	h.g.mgr.addrFor = func(string, int) string { return strings.TrimPrefix(upstream.URL, "http://") }
	for _, route := range []string{"preview"} {
		t.Run(route, func(t *testing.T) {
			w := &previewDeadlineFailure{ResponseRecorder: httptest.NewRecorder()}
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			h.g.servePreview(w, r, "alice", session.ID)
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("write-start failure became an empty success: %d", w.Code)
			}
		})
	}
}

func TestPreviewTTLShortWhileDesktopSettles(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		started time.Time
		want    time.Duration
	}{
		{time.Time{}, 30 * time.Second},
		{now.Add(-5 * time.Second), 3 * time.Second},
		{now.Add(-119 * time.Second), 3 * time.Second},
		{now.Add(-2 * time.Minute), 30 * time.Second},
	} {
		if got := previewTTL(c.started, now); got != c.want {
			t.Fatalf("started %v ago: ttl %v, want %v", now.Sub(c.started), got, c.want)
		}
	}
}

func TestBlankPreviewOfYoungDesktopIsStarting(t *testing.T) {
	var h *harness
	h = newHarness(t, withDesktop(&h))
	_, body := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"desk"}`)
	var session sessionInfo
	_ = json.Unmarshal([]byte(body), &session)
	inst := h.g.mgr.streamTarget(session.ID, "alice")
	if inst == nil {
		t.Fatal("missing desktop")
	}
	black := image.NewRGBA(image.Rect(0, 0, 320, 200))
	for i := 3; i < len(black.Pix); i += 4 {
		black.Pix[i] = 255
	}
	painted := image.NewRGBA(image.Rect(0, 0, 320, 200))
	copy(painted.Pix, black.Pix)
	for y := 150; y < 200; y++ {
		for x := 0; x < 320; x++ {
			painted.Set(x, y, color.RGBA{180, 190, 200, 255})
		}
	}
	enc := func(im image.Image) []byte {
		var b bytes.Buffer
		_ = png.Encode(&b, im)
		return b.Bytes()
	}
	var mu sync.Mutex
	frame := enc(black)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write(frame)
	}))
	defer server.Close()
	orig := h.g.mgr.addrFor
	h.g.mgr.addrFor = func(name string, port int) string {
		if name == inst.name {
			return strings.TrimPrefix(server.URL, "http://")
		}
		return orig(name, port)
	}
	setFrame := func(b []byte) { mu.Lock(); frame = b; mu.Unlock() }
	get := func() (int, http.Header) {
		req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/control/v1/preview/"+session.ID, nil)
		req.Header.Set(controlKeyHeader, testControlKey)
		req.Header.Set("X-User-Id", "alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Header
	}
	setAge := func(d time.Duration) {
		h.docker.mu.Lock()
		h.docker.ctrs[session.ID].started = time.Now().Add(-d).UTC().Format(time.RFC3339Nano)
		h.docker.mu.Unlock()
		inst.startedAt = time.Now().Add(-d)
		inst.previewAt = time.Time{}
	}
	// Young and black: starting, and never cached.
	setAge(10 * time.Second)
	for i := 1; i <= 2; i++ {
		code, hd := get()
		if code != http.StatusServiceUnavailable || hd.Get(PreviewStateHeader) != PreviewStarting || hd.Get("Retry-After") == "" || hd.Get("Cache-Control") != "no-store" {
			t.Fatalf("young black: %d %v", code, hd)
		}
		if int(calls.Load()) != i {
			t.Fatalf("black frame was cached: %d captures", calls.Load())
		}
	}
	// Young and painted: an image, as soon as it paints.
	setFrame(enc(painted))
	if code, _ := get(); code != 200 {
		t.Fatalf("young painted: %d", code)
	}
	// Old and black: a real dark screen is shown.
	setFrame(enc(black))
	setAge(10 * time.Minute)
	if code, hd := get(); code != 200 || hd.Get("Content-Type") != "image/png" {
		t.Fatalf("old black: %d %v", code, hd)
	}
}

// Open Terminal 0.18 has no /desktop/manage. Only 404 and 405 select the old
// route.
func TestDesktopPreviewFallsBackForOlderWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manage   int
		want     int
		fallback bool
	}{
		{"not found", http.StatusNotFound, http.StatusOK, true},
		{"method not allowed", http.StatusMethodNotAllowed, http.StatusOK, true},
		{"server error", http.StatusInternalServerError, http.StatusBadGateway, false},
		{"redirect", http.StatusFound, http.StatusBadGateway, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h *harness
			h = newHarness(t, withDesktop(&h))
			_, body := h.control(t, http.MethodPost, "sessions", testControlKey, "alice", `{"workspace":"desk"}`)
			var session sessionInfo
			_ = json.Unmarshal([]byte(body), &session)
			inst := h.g.mgr.streamTarget(session.ID, "alice")
			if inst == nil {
				t.Fatal("missing desktop")
			}
			var frame bytes.Buffer
			painted := image.NewRGBA(image.Rect(0, 0, 320, 200))
			for y := 150; y < 200; y++ {
				for x := 0; x < 320; x++ {
					painted.Set(x, y, color.RGBA{180, 190, 200, 255})
				}
			}
			_ = png.Encode(&frame, painted)
			var old atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+h.g.mgr.containerKey(inst.name) || r.Header.Get("X-User-Id") != "alice" {
					t.Error("wrong execution auth")
				}
				if r.URL.Path == "/desktop/manage" {
					w.Header().Set("Location", "/desktop/screenshot")
					w.WriteHeader(tc.manage)
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/desktop/screenshot" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				old.Add(1)
				_, _ = w.Write(frame.Bytes())
			}))
			defer server.Close()
			orig := h.g.mgr.addrFor
			h.g.mgr.addrFor = func(name string, port int) string {
				if name == inst.name {
					return strings.TrimPrefix(server.URL, "http://")
				}
				return orig(name, port)
			}
			status, _ := h.control(t, http.MethodGet, "preview/"+session.ID, testControlKey, "alice", "")
			if status != tc.want {
				t.Fatalf("status %d, want %d", status, tc.want)
			}
			if got := old.Load() == 1; got != tc.fallback {
				t.Fatalf("old route used: %v", got)
			}
		})
	}
}
