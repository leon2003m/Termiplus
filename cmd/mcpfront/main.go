// Command mcpfront is a small request-buffering hop in front of oauth2-proxy
// (service mcp-oidc), see deploy/docker-compose.mcp.yml.
//
// Why it exists: Open WebUI sends a POST with a Content-Length body. Go's
// ReverseProxy transport (inside oauth2-proxy) copies that body with a limit
// reader and then reads the inbound body once more. When the MCP response
// arrives first, net/http has already closed the inbound body, the extra read
// fails with ErrBodyReadAfterClose, the transport drops the upstream
// connection, and the client gets a response body that stops in the middle.
// With a chunked request the transport reads to EOF before the upstream can
// answer, so the race cannot happen.
//
// mcpfront reads the whole request body (at most 1 MiB), then forwards it
// with chunked transfer encoding. It does no authentication. It passes every
// request header through unchanged and trusts none of them; oauth2-proxy
// behind it stays the only auth point and still strips X-Forwarded-User and
// X-Forwarded-Groups itself.
package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"time"

	"termiplus/internal/config"
)

var version = "dev"

// maxBody equals the limit of the MCP server (internal/mcp/server.go).
const maxBody = 1 << 20

func main() {
	listen := config.Get("FRONT_LISTEN", ":4180")

	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		os.Exit(healthcheck(listen))
	}

	upstream, err := parseUpstream(config.Get("FRONT_UPSTREAM", "http://mcp-oidc:4180"))
	if err != nil {
		log.Fatalf("FRONT_UPSTREAM: %v", err)
	}

	srv := &http.Server{
		Addr:    listen,
		Handler: newHandler(upstream, maxBody),
		// Slow clients cannot hold a connection open. ReadTimeout covers the
		// body read. There is no WriteTimeout: it is one fixed deadline for the
		// whole response and would cut SSE streams and large downloads.
		// newHandler gives every write its own idle deadline instead.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	log.Printf("mcpfront %s listening on %s, upstream %s", version, listen, upstream.Redacted())
	log.Fatal(srv.ListenAndServe())
}

func parseUpstream(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("must be an http(s) URL with a host")
	}
	return u, nil
}

// healthcheck exits 0 when a TCP connect to the local listen port works. The
// image has no shell, so the container health check calls the binary itself.
func healthcheck(listen string) int {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		log.Print("healthcheck: ", err)
		return 1
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 3*time.Second)
	if err != nil {
		log.Print("healthcheck: ", err)
		return 1
	}
	conn.Close()
	return 0
}

// newHandler buffers each request body (at most limit bytes) and forwards the
// request to upstream. A non-empty body leaves with ContentLength -1, which
// makes the transport send it chunked.
func newHandler(upstream *url.URL, limit int64) http.Handler {
	proxy := &httputil.ReverseProxy{
		// Director keeps the client's headers as they are.
		Director: func(r *http.Request) {
			r.URL.Scheme = upstream.Scheme
			r.URL.Host = upstream.Host
			if r.Host != "" {
				// Keep the Host the client used; oauth2-proxy may build
				// redirect URLs from it.
				return
			}
			r.Host = upstream.Host
		},
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
			// Pass the response through byte for byte; no env proxy and no
			// transparent gzip handling.
			DisableCompression: true,
		},
		// Streamed responses reach the client at once.
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("upstream error: %s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > limit {
			tooLarge(w)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				tooLarge(w)
				return
			}
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(body) == 0 {
			r.Body = http.NoBody
			r.ContentLength = 0
		} else {
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = -1
			r.Header.Del("Content-Length")
		}
		proxy.ServeHTTP(&idleWriter{ResponseWriter: w, rc: http.NewResponseController(w), idle: writeIdle}, r)
	})
}

// writeIdle is how long one write to the client may block. A client that stops
// reading then loses the connection after this time, while a stream that makes
// progress (SSE, a large download) can run as long as it needs.
var writeIdle = 2 * time.Minute

// idleWriter moves the write deadline to now+idle before every write and
// flush. It does this in place of Server.WriteTimeout (see main).
type idleWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
}

func (w *idleWriter) arm() { _ = w.rc.SetWriteDeadline(time.Now().Add(w.idle)) }

func (w *idleWriter) WriteHeader(code int) { w.arm(); w.ResponseWriter.WriteHeader(code) }

func (w *idleWriter) Write(p []byte) (int, error) { w.arm(); return w.ResponseWriter.Write(p) }

func (w *idleWriter) Flush() { w.arm(); _ = w.rc.Flush() }

// Unwrap lets http.ResponseController reach the real writer.
func (w *idleWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func tooLarge(w http.ResponseWriter) {
	http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
}
