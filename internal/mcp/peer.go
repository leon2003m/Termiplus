package mcp

import (
	"context"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"termiplus/internal/denylog"
)

// The console listener trusts the identity headers its sign-in
// proxy sets. Any other container that can reach the listener (the gateway,
// the other proxies) could set those headers itself, so each listener only
// answers connections from the address its own proxy resolves to on the
// shared network. Containers run without CAP_NET_RAW, so the source address
// of a TCP connection on a Docker network cannot be forged.

// peerTTL bounds how long a resolved proxy address is trusted; a restarted
// proxy may come back with another address.
const peerTTL = 5 * time.Second

// PeerFilter lets only requests from Host's current addresses through.
type PeerFilter struct {
	Host string
	Next http.Handler
	// Lookup resolves Host; nil uses the system resolver.
	Lookup func(ctx context.Context, host string) ([]net.IPAddr, error)

	mu      sync.Mutex
	addrs   []net.IP
	expires time.Time
	now     func() time.Time
}

// OnlyFrom wraps next so that it serves only connections from host.
func OnlyFrom(host string, next http.Handler) *PeerFilter {
	return &PeerFilter{Host: host, Next: next}
}

func (f *PeerFilter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !f.allowed(r) {
		denylog.Log(r, "only connections from "+f.Host+" are answered")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	f.Next.ServeHTTP(w, r)
}

func (f *PeerFilter) allowed(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, a := range f.resolve(r.Context()) {
		if a.Equal(ip) {
			return true
		}
	}
	return false
}

func (f *PeerFilter) resolve(ctx context.Context) []net.IP {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now
	if f.now != nil {
		now = f.now
	}
	if now().Before(f.expires) {
		return f.addrs
	}
	lookup := f.Lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := lookup(ctx, f.Host)
	if err != nil {
		// Fail closed, and retry on the next request.
		log.Printf("listener peer %q: %v", f.Host, err)
		f.addrs, f.expires = nil, time.Time{}
		return nil
	}
	// A fresh slice: callers read the previous one without the lock.
	addrs := make([]net.IP, 0, len(res))
	for _, a := range res {
		addrs = append(addrs, a.IP)
	}
	f.addrs = addrs
	f.expires = now().Add(peerTTL)
	return f.addrs
}
