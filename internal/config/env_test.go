package config

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// runChild runs the named test in a child process with extra environment
// and returns its exit code and output. Functions that call log.Fatalf or
// os.Exit are tested this way.
func runChild(t *testing.T, test string, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(os.Environ(), append([]string{"TP_TEST_CHILD=1"}, env...)...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("run child: %v", err)
	}
	return ee.ExitCode(), string(out)
}

func TestGetAndDefaults(t *testing.T) {
	t.Setenv("TP_TEST_V", "")
	if got := Get("TP_TEST_V", "def"); got != "def" {
		t.Fatalf("Get empty = %q, want default", got)
	}
	if got := Int("TP_TEST_V", 5); got != 5 {
		t.Fatalf("Int empty = %d, want default", got)
	}
	if got := Duration("TP_TEST_V", time.Minute); got != time.Minute {
		t.Fatalf("Duration empty = %v, want default", got)
	}
	t.Setenv("TP_TEST_V", "90s")
	if got := Get("TP_TEST_V", "def"); got != "90s" {
		t.Fatalf("Get = %q", got)
	}
	if got := Must("TP_TEST_V"); got != "90s" {
		t.Fatalf("Must = %q", got)
	}
	if got := Duration("TP_TEST_V", time.Minute); got != 90*time.Second {
		t.Fatalf("Duration = %v", got)
	}
	t.Setenv("TP_TEST_V", "-12")
	if got := Int("TP_TEST_V", 5); got != -12 {
		t.Fatalf("Int = %d", got)
	}
}

// A missing required value or a value that does not parse stops the
// program; it never falls back to the default.
func TestInvalidSettingsExit(t *testing.T) {
	if os.Getenv("TP_TEST_CHILD") == "1" {
		switch os.Getenv("TP_TEST_FN") {
		case "Must":
			Must("TP_TEST_V")
		case "Int":
			Int("TP_TEST_V", 5)
		case "Duration":
			Duration("TP_TEST_V", time.Minute)
		case "Secret":
			Secret("TP_TEST_TOK", false)
		}
		os.Exit(0) // reached only when the call did not stop the program
	}
	for _, c := range []struct{ name, fn, want string }{
		{"must missing", "Must", "TP_TEST_V is required"},
		{"int text", "Int", "TP_TEST_V"},
		{"int overflow", "Int", "TP_TEST_V"},
		{"duration no unit", "Duration", "TP_TEST_V"},
		{"secret both", "Secret", "not both"},
		{"secret unreadable", "Secret", "TP_TEST_TOK_FILE"},
	} {
		env := []string{"TP_TEST_FN=" + c.fn, "TP_TEST_V=", "TP_TEST_TOK=", "TP_TEST_TOK_FILE="}
		switch c.name {
		case "int text":
			env = append(env, "TP_TEST_V=ten")
		case "int overflow":
			env = append(env, "TP_TEST_V=9223372036854775808")
		case "duration no unit":
			env = append(env, "TP_TEST_V=30")
		case "secret both":
			env = append(env, "TP_TEST_TOK=x", "TP_TEST_TOK_FILE=/dev/null")
		case "secret unreadable":
			env = append(env, "TP_TEST_TOK_FILE="+t.TempDir()+"/missing")
		}
		code, out := runChild(t, "TestInvalidSettingsExit", env...)
		if code == 0 {
			t.Errorf("%s: want non-zero exit, got 0 (out=%q)", c.name, out)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%s: output %q does not name %q", c.name, out, c.want)
		}
	}
}

// A secret file that holds only whitespace gives an empty value, which a
// required secret refuses.
func TestSecretWhitespaceFileIsEmpty(t *testing.T) {
	f := t.TempDir() + "/tok"
	if err := os.WriteFile(f, []byte(" \n\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TP_TEST_TOK", "")
	t.Setenv("TP_TEST_TOK_FILE", f)
	if got := Secret("TP_TEST_TOK", false); got != "" {
		t.Fatalf("Secret = %q, want empty", got)
	}
}

func TestHealthcheckWithoutFlagReturns(t *testing.T) {
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"bin"}
	HealthcheckIfRequested("bad address", "/healthz")
	os.Args = []string{"bin", "-other"}
	HealthcheckIfRequested("bad address", "/healthz")
}

// With -healthcheck the binary asks the local port and exits 0 only on 200.
func TestHealthcheckExitCodes(t *testing.T) {
	if os.Getenv("TP_TEST_CHILD") == "1" {
		os.Args = []string{"bin", "-healthcheck"}
		HealthcheckIfRequested(os.Getenv("TP_TEST_ADDR"), "/healthz")
		os.Exit(3) // HealthcheckIfRequested must exit by itself
	}
	gotPath := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case gotPath <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if code, out := runChild(t, "TestHealthcheckExitCodes", "TP_TEST_ADDR=:"+port); code != 0 {
		t.Fatalf("healthy: exit %d, out=%q", code, out)
	}
	if p := <-gotPath; p != "/healthz" {
		t.Fatalf("path = %q, want /healthz", p)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	_, badPort, _ := net.SplitHostPort(bad.Listener.Addr().String())
	if code, out := runChild(t, "TestHealthcheckExitCodes", "TP_TEST_ADDR=0.0.0.0:"+badPort); code != 1 || !strings.Contains(out, "status 503") {
		t.Fatalf("unhealthy: exit %d, out=%q", code, out)
	}
	bad.Close() // the port is now closed: a refused connection must fail too
	if code, out := runChild(t, "TestHealthcheckExitCodes", "TP_TEST_ADDR=:"+badPort); code != 1 {
		t.Fatalf("refused: exit %d, out=%q", code, out)
	}
	if code, out := runChild(t, "TestHealthcheckExitCodes", "TP_TEST_ADDR=no-port"); code != 1 {
		t.Fatalf("bad address: exit %d, out=%q", code, out)
	}
}
