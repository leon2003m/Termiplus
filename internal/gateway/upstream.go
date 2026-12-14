package gateway

import (
	"net"
	"net/http"
	"time"
)

// Terminals, desktops and forwarded apps are controlled by their users (root
// in their own container). Every proxy towards them uses this transport, so a
// container cannot make the shared gateway buffer large response headers:
// http.DefaultTransport would accept 10 MiB per request. It also never uses an
// HTTP proxy from the environment.
const maxUpstreamHeaderBytes = 256 << 10

func newUpstreamTransport(responseHeaderTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxResponseHeaderBytes: maxUpstreamHeaderBytes,
		ResponseHeaderTimeout:  responseHeaderTimeout,
		MaxIdleConns:           100,
		IdleConnTimeout:        90 * time.Second,
	}
}

// terminalHeaderTimeout is how long a terminal may take to answer with its
// response headers. It must stay long: a command call may legitimately wait
// for the command before it answers. The limit covers only the wait for the
// headers. Once they arrive, the body (SSE, large downloads) may stream for as
// long as it likes. WebSockets are hijacked and never use this transport. A
// container that accepts a request and never answers is cut off after this
// time and no longer pins a gateway goroutine and socket forever.
const terminalHeaderTimeout = 10 * time.Minute

// terminalTransport serves the Open Terminal API (/p/<policy>/...). The header
// size is bounded, and so is the wait for the headers (terminalHeaderTimeout).
var terminalTransport = newUpstreamTransport(terminalHeaderTimeout)

// healthClient checks a container's /health. It never follows a redirect:
// the gateway reaches networks a terminal may not, so a user's health server
// must not be able to send the gateway's request elsewhere (security audit
// run 2). Only a direct 200 counts as healthy.
var healthClient = &http.Client{
	Transport: newUpstreamTransport(2 * time.Second),
	Timeout:   2 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// maxProxiedConns caps concurrent desktop-stream and forwarded connections
// per container, so one user cannot tie up the shared gateway with them.
const maxProxiedConns = 32

// tryTouch counts one more open connection on inst unless it already has
// limit; the caller releases it with touch(inst, -1).
func (m *manager) tryTouch(inst *instance, limit int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst.conns >= limit {
		return false
	}
	inst.conns++
	inst.lastUsed = time.Now()
	return true
}
