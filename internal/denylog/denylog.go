// Package denylog writes one log line per refused request, with a rate limit
// so that a client without a key cannot flood the log.
package denylog

import (
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	perWindow = 60
	window    = time.Minute
	maxField  = 200 // bytes of the method or path that are logged
	maxSeg    = 24  // a longer path segment can be a token or an id
)

var std limiter

type limiter struct {
	mu      sync.Mutex
	start   time.Time
	count   int
	dropped int
}

// Reset starts a new window. Tests that check the log use it, because the limit
// is shared by the whole process.
func Reset() {
	std.mu.Lock()
	defer std.mu.Unlock()
	std.start, std.count, std.dropped = time.Time{}, 0, 0
}

// Log records that r was refused and why. It never logs the query, headers or
// body, and it hides the path parts that can hold credentials (see safePath).
// Values from the client are quoted.
func Log(r *http.Request, reason string) {
	v := std.allow(time.Now())
	report(v.dropped)
	if v.flushIn > 0 {
		// Report the count also when no further request is refused.
		time.AfterFunc(v.flushIn, func() { report(std.flush(v.window)) })
	}
	if v.ok {
		log.Printf("DENY %q %q from %s: %s", cut(r.Method), safePath(r.URL.Path), r.RemoteAddr, reason)
	}
}

func report(dropped int) {
	if dropped > 0 {
		log.Printf("DENY: %d more refused requests were not logged", dropped)
	}
}

// safePath hides credentials in a path. The browser relay has a capability
// token in its path (/browser/view/<session>/<capability>/...), and the path
// after /proxy/ belongs to an application in the workspace, so nothing after
// these segments is kept. Any other long segment is replaced too. Only the
// first maxField bytes are looked at, up to the last full segment.
func safePath(p string) string {
	more := ""
	if len(p) > maxField {
		p, more = p[:strings.LastIndexByte(p[:maxField], '/')+1], "..."
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if (strings.EqualFold(s, "view") || strings.EqualFold(s, "proxy")) && i+1 < len(segs) {
			return strings.Join(append(segs[:i+1:i+1], "[redacted]"), "/")
		}
		if len(s) > maxSeg {
			segs[i] = "[redacted]"
		}
	}
	return strings.Join(segs, "/") + more
}

// verdict says what to do with one refusal.
type verdict struct {
	ok      bool          // write the line
	dropped int           // drops of the last window that were not reported yet
	flushIn time.Duration // > 0 for the first drop of a window: when it ends
	window  time.Time     // start of the current window
}

func (l *limiter) allow(now time.Time) verdict {
	l.mu.Lock()
	defer l.mu.Unlock()
	var v verdict
	if now.Sub(l.start) >= window {
		v.dropped = l.dropped
		l.start, l.count, l.dropped = now, 0, 0
	}
	v.window = l.start
	if l.count >= perWindow {
		l.dropped++
		if l.dropped == 1 {
			v.flushIn = l.start.Add(window).Sub(now)
		}
		return v
	}
	l.count++
	v.ok = true
	return v
}

// flush returns the unreported drops of the window that began at start. It
// returns 0 when a newer window began, because allow reported them then.
func (l *limiter) flush(start time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.start.Equal(start) {
		return 0
	}
	n := l.dropped
	l.dropped = 0
	return n
}

func cut(s string) string {
	if len(s) > maxField {
		return s[:maxField] + "..."
	}
	return s
}
