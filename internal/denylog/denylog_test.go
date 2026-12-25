package denylog

import (
	"bytes"
	"log"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLogHidesCredentialsAndQuotes(t *testing.T) {
	Reset()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	r := httptest.NewRequest("GET", "/p/x%0AFAKE?token=query-secret", nil)
	r.Header.Set("Authorization", "Bearer header-secret")
	r.RemoteAddr = "10.0.0.9:1234"
	Log(r, "bad bearer key")
	got := buf.String()
	if strings.Contains(got, "secret") {
		t.Errorf("credential in log: %q", got)
	}
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, `"/p/x\nFAKE" from 10.0.0.9:1234: bad bearer key`) {
		t.Errorf("line = %q", got)
	}

	buf.Reset()
	r.URL.Path = "/" + strings.Repeat("a", 5000)
	Log(r, "x")
	if buf.Len() > 400 {
		t.Errorf("long path not cut: %d bytes", buf.Len())
	}
}

func TestLimiter(t *testing.T) {
	var l limiter
	start := time.Unix(1000, 0)
	for i := 0; i < perWindow; i++ {
		if !l.allow(start).ok {
			t.Fatalf("line %d refused", i)
		}
	}
	late := start.Add(50 * time.Second)
	if v := l.allow(late); v.ok || v.flushIn != 10*time.Second || !v.window.Equal(start) {
		t.Errorf("first drop: %+v, want a flush at the end of the window", v)
	}
	if v := l.allow(late); v.ok || v.flushIn != 0 {
		t.Errorf("second drop: %+v, want no second flush", v)
	}

	// A refusal in the next window reports the drops, the late flush does not.
	next := start.Add(window)
	if v := l.allow(next); !v.ok || v.dropped != 2 {
		t.Errorf("next window: %+v, want ok and 2 dropped", v)
	}
	for i := 0; i < perWindow; i++ {
		l.allow(next)
	}
	if n := l.flush(start); n != 0 {
		t.Errorf("flush of an old window took %d drops of the new one", n)
	}

	// Without a further refusal the flush reports them, once.
	if n := l.flush(next); n != 1 {
		t.Errorf("flush = %d, want 1", n)
	}
	if v := l.allow(next.Add(window)); v.dropped != 0 {
		t.Errorf("drops reported twice: %+v", v)
	}
}

func TestSafePathHidesTokens(t *testing.T) {
	const long = "0123456789abcdef0123456789abcdef"
	for in, want := range map[string]string{
		"/files/cwd":                                    "/files/cwd",
		"/control/v1/workspaces":                        "/control/v1/workspaces",
		"/browser/view/s1/cap-secret/stream":            "/browser/view/[redacted]",
		"/p/desk/browser/view/s1/cap-secret/ws":         "/p/desk/browser/view/[redacted]",
		"/p/desk/browser/VIEW/s1/cap-secret/frame/":     "/p/desk/browser/VIEW/[redacted]",
		"/api/terminals/" + long + "/x":                 "/api/terminals/[redacted]/x",
		"/p/desk/proxy/3000/invite/short-secret":        "/p/desk/proxy/[redacted]",
		"/a/" + strings.Repeat("b/", 98) + "tokentoken": "/a/" + strings.Repeat("b/", 98) + "...",
		"/" + strings.Repeat("x", 5000):                 "/...",
		"":                                              "",
	} {
		if got := safePath(in); got != want {
			t.Errorf("safePath(%q) = %q, want %q", in, got, want)
		}
	}
}
