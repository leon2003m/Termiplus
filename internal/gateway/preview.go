package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"termiplus/internal/preview"
)

// A young desktop that still shows a black frame answers 503 with this header
// set to PreviewStarting. Other 503 answers are write failures.
const (
	PreviewStateHeader = "X-Preview-State"
	PreviewStarting    = "starting"
)

var screenRequests = preview.NewScreenBudget(8, 4)

var previewClient = &http.Client{
	Transport:     newUpstreamTransport(5 * time.Second),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (g *Gateway) servePreview(w http.ResponseWriter, r *http.Request, user, name string) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	inst := g.mgr.streamTarget(name, user)
	if inst == nil {
		httpError(w, 404, "offline")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	response, err := preview.BoundResponse(ctx, w)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer response.Close()
	work, ok := screenRequests.Begin(user)
	if !ok {
		w.Header().Set("Retry-After", "1")
		httpError(w, http.StatusTooManyRequests, "screen busy")
		return
	}
	defer work.Close()
	// Inspect even on cache hits: a stopped desktop must never return a stale frame.
	ct, err := g.mgr.docker.Inspect(ctx, name)
	if err != nil || !ct.State.Running {
		httpError(w, 404, "offline")
		return
	}
	for !inst.previewMu.TryLock() {
		select {
		case <-ctx.Done():
			httpError(w, 504, "preview timed out")
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	// Docker's start time is newer than inst.startedAt after a restart
	// outside the gateway.
	started := inst.startedAt
	if t := dockerStarted(ct); t.After(started) {
		started = t
		// Persist it so control status reports the new start time too.
		// Lock order: previewMu, then m.mu (nothing takes them reversed).
		g.mgr.mu.Lock()
		if t.After(inst.startedAt) {
			inst.startedAt = t
		}
		g.mgr.mu.Unlock()
	}
	// A frame stays valid for the TTL that applied when it was captured, so a
	// frame from the settle window never gets the long TTL afterwards.
	if inst.previewAt.IsZero() || time.Since(inst.previewAt) >= previewTTL(started, inst.previewAt) {
		// The capture time is taken before the fetch, so a slow fetch
		// never moves a settle-window frame past the window.
		capturedAt := time.Now()
		data, err := g.capturePreview(ctx, inst, work)
		if err != nil {
			inst.previewMu.Unlock()
			if errors.Is(err, context.DeadlineExceeded) {
				httpError(w, 504, "preview fetch timed out")
			} else {
				httpError(w, 502, "preview unavailable")
			}
			return
		}
		// A black frame of a young desktop means it has not painted yet. Do
		// not cache it: the next request captures again. An older desktop
		// may be genuinely black (a full-screen dark app).
		if time.Since(started) < previewSettle && preview.IsBlank(data) {
			inst.previewData, inst.previewAt = nil, time.Time{}
			inst.previewMu.Unlock()
			w.Header().Set("Retry-After", "2")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set(PreviewStateHeader, PreviewStarting)
			httpError(w, http.StatusServiceUnavailable, "desktop starting")
			return
		}
		inst.previewData, inst.previewAt = data, capturedAt
	}
	data, capturedAt := inst.previewData, inst.previewAt
	inst.previewMu.Unlock()
	maxAge := int((previewTTL(started, capturedAt) - time.Since(capturedAt)) / time.Second)
	if maxAge < 0 {
		maxAge = 0
	}
	if err := response.StartWrite(len(data)); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", maxAge))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

// previewSettle matches PREVIEW_SETTLE_MS in the console: a young desktop is
// still painting its panel, so a frame from its first seconds must not stay
// cached for the full 30 seconds.
const previewSettle = 2 * time.Minute

func previewTTL(startedAt, now time.Time) time.Duration {
	if !startedAt.IsZero() && now.Sub(startedAt) < previewSettle {
		return 3 * time.Second
	}
	return 30 * time.Second
}

// capturePreview uses the same native desktop identity as the owner's Open WebUI
// connection. Never follow redirects from the untrusted workspace.
func (g *Gateway) capturePreview(ctx context.Context, inst *instance, work *preview.ScreenRequest) ([]byte, error) {
	fetchCtx, cancelFetch := context.WithTimeout(ctx, preview.FetchTimeout)
	defer cancelFetch()
	// Open Terminal 0.19 serves every desktop call on POST /desktop/manage. The
	// request model forbids unknown fields.
	resp, err := g.fetchScreenshot(fetchCtx, inst, http.MethodPost, "/desktop/manage", `{"method":"screenshot"}`)
	if err != nil {
		return nil, err
	}
	// A workspace that still runs an Open Terminal 0.18 image during an upgrade
	// has no manage route until it is recreated. Both calls share fetchCtx.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		_ = resp.Body.Close()
		resp, err = g.fetchScreenshot(fetchCtx, inst, http.MethodGet, "/desktop/screenshot", "")
		if err != nil {
			return nil, err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("invalid screenshot response")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, preview.MaxScreenBytes+1))
	if err != nil {
		if fetchCtx.Err() != nil {
			return nil, fmt.Errorf("fetch screenshot body: %w", fetchCtx.Err())
		}
		return nil, fmt.Errorf("read screenshot body: %w", err)
	}
	_ = resp.Body.Close()
	cancelFetch()
	if !work.BeginImage(ctx) {
		return nil, fmt.Errorf("image processing interrupted")
	}
	defer work.ImageReady()
	return preview.Thumbnail(data)
}

// fetchScreenshot sends one screenshot request to the workspace. The caller
// closes the response body.
func (g *Gateway) fetchScreenshot(ctx context.Context, inst *instance, method, path, body string) (*http.Response, error) {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+g.mgr.addrFor(inst.name, g.mgr.port)+path, reader)
	if err != nil {
		return nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+g.mgr.containerKey(inst.name))
	req.Header.Set("X-User-Id", inst.userID)
	resp, err := previewClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch screenshot: %w", err)
	}
	return resp, nil
}
