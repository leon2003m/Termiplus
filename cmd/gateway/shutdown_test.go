package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// The gateway finishes a request in progress before it exits on SIGTERM.
func TestSIGTERMWaitsForActiveRequest(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/json") {
			_, _ = io.WriteString(w, "[]")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/containers/") {
			entered <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer docker.Close()

	addr := freeAddr(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartupChild$")
	cmd.Env = []string{"TP_TEST_CHILD=1", "PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"LISTEN_ADDR=" + addr, "GATEWAY_API_KEY=" + gwTestKey, "KEY_SECRET=" + gwTestKey,
		"TERMINAL_IMAGE=example.test/terminal:latest", "DOCKER_API=" + docker.URL}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	waitServing(t, addr)

	status := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/files/cwd", nil)
		req.Header.Set("Authorization", "Bearer "+gwTestKey)
		req.Header.Set("X-User-Id", "alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			status <- 0
			return
		}
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	<-entered
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	close(release)
	if got := <-status; got != http.StatusBadGateway {
		t.Errorf("the request in progress got status %d, want the gateway's own answer (502)", got)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit after a complete shutdown: %v", err)
	}
	if !strings.Contains(out.String(), "shutdown complete") {
		t.Errorf("the log does not report the shutdown:\n%s", out.String())
	}
}

func waitServing(t *testing.T, addr string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			return
		}
		if time.Now().After(end) {
			t.Fatalf("not serving: %v", err)
		}
	}
}

// A request that does not end delays the exit only for the given time, and
// the result says so.
func TestServeStopsWaitingAfterTimeout(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	addr := freeAddr(t)
	srv := &http.Server{Addr: addr, Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			entered <- struct{}{}
			<-release
		}
	})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, srv, 100*time.Millisecond) }()
	waitServing(t, addr)
	go func() {
		if resp, err := http.Get("http://" + addr + "/slow"); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "still running") {
			t.Errorf("result %v, want an error that names the running requests", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the shutdown is not bounded")
	}
}

// Docker must not kill the gateway while it still waits for requests.
func TestComposeGraceExceedsShutdownTimeout(t *testing.T) {
	b, err := os.ReadFile("../../deploy/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, gateway, _ := strings.Cut(string(b), "\n  gateway:\n")
	m := regexp.MustCompile(`(?m)^    stop_grace_period: (\S+)`).FindStringSubmatch(gateway)
	if m == nil {
		t.Fatal("the gateway service has no stop_grace_period")
	}
	if d, err := time.ParseDuration(m[1]); err != nil || d <= shutdownTimeout {
		t.Errorf("stop_grace_period %s must be longer than %s (%v)", m[1], shutdownTimeout, err)
	}
}
