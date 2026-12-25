package gateway

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
)

func captureLog(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

func TestMissingImageIsNamed(t *testing.T) {
	h := newHarness(t)
	h.setImage("")
	out := captureLog(t)
	code, body := h.get(t, "/files/cwd", "alice", testAPIKey)
	if code != 502 || !strings.Contains(body, "workspace image "+testImage+" is missing") {
		t.Errorf("client got %d %s, want the missing image named", code, body)
	}
	if !strings.Contains(out.String(), testImage+" is missing") {
		t.Errorf("log does not name the image: %s", out)
	}

	// The next request works as soon as the image is back.
	h.setImage(imageV1)
	if code, body := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Errorf("image is back: %d %s", code, body)
	}
}

func TestOtherCreateFailureIsNotExplained(t *testing.T) {
	h := newHarness(t)
	h.failNext("POST /containers/create", 1)
	code, body := h.get(t, "/files/cwd", "alice", testAPIKey)
	if code != 502 || !strings.Contains(body, "terminal unavailable") || strings.Contains(body, "image") {
		t.Errorf("got %d %s", code, body)
	}
}

func TestCheckImagesLogsChangesOnce(t *testing.T) {
	h := newHarness(t)
	out := captureLog(t)
	missing := map[string]bool{}
	check := func(id, want string, n int) {
		t.Helper()
		out.Reset()
		h.setImage(id)
		h.g.mgr.checkImages(context.Background(), missing)
		if got := strings.Count(out.String(), want); got != n {
			t.Errorf("image %q: %d lines with %q, want %d: %s", id, got, want, n, out)
		}
	}
	check(imageV1, "workspace image", 0)
	check("", "WARNING: workspace image "+testImage+" is missing", 1)
	check("", "workspace image", 0)
	check(imageV1, "is available again", 1)
}
