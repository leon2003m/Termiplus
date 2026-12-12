package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// main() reads its settings from the environment and ends in log.Fatal on any
// unsafe or invalid value, so every refusal is exercised in a child process:
// the test binary re-executes itself with TP_TEST_CHILD=1 and calls main().
// The child gets only the variables listed here, never the parent's, and
// LISTEN_ADDR/DOCKER_SOCKET point at a loopback ephemeral port and a missing
// socket. Every case below must die before the proxy would listen; none
// supplies a valid PROXY_TOKEN together with otherwise valid settings.
func TestMainChild(t *testing.T) {
	if os.Getenv("TP_TEST_CHILD") != "1" {
		t.Skip("helper: runs main() in a child process")
	}
	main()
}

// goodToken is a fake 32-character token, built at run time so that secret
// scanners do not see a key literal.
var goodToken = strings.Repeat("0123456789abcdef", 2)

// runChild runs main() with a clean environment: validBase overlaid with
// overrides (an empty override value removes the variable). It returns the
// combined output and whether the process exited non-zero.
func runChild(t *testing.T, overrides map[string]string) (string, bool) {
	t.Helper()
	env := map[string]string{
		"TP_TEST_CHILD":  "1",
		"TERMINAL_IMAGE": "termiplus/terminal:test",
		"LISTEN_ADDR":    "127.0.0.1:0",
		"DOCKER_SOCKET":  filepath.Join(t.TempDir(), "no-such-docker.sock"),
	}
	for k, v := range overrides {
		if v == "" {
			delete(env, k)
		} else {
			env[k] = v
		}
	}
	var kv []string
	for k, v := range env {
		kv = append(kv, k+"="+v)
	}
	sort.Strings(kv)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainChild$", "-test.v")
	cmd.Env = kv
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child did not exit (would it have started listening?): %q", out)
	}
	ee, ok := err.(*exec.ExitError)
	if err != nil && !ok {
		t.Fatalf("running child: %v", err)
	}
	return string(out), ee != nil && !ee.Success()
}

func TestStartupRefusals(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"terminal image missing", map[string]string{"TERMINAL_IMAGE": ""}, "TERMINAL_IMAGE is required"},
		{"runc without opt-in", map[string]string{"ALLOWED_RUNTIMES": "runc"}, "is not a known sandbox runtime"},
		{"runc with spaces", map[string]string{"ALLOWED_RUNTIMES": "runsc, runc"}, "is not a known sandbox runtime"},
		{"runc opt-in value other than 1", map[string]string{"ALLOWED_RUNTIMES": "runc", "ALLOW_RUNC_INSECURE": "true"}, "is not a known sandbox runtime"},
		{"containerd runc shim", map[string]string{"ALLOWED_RUNTIMES": "io.containerd.runc.v2"}, "is not a known sandbox runtime"},
		{"unknown runtime name", map[string]string{"ALLOWED_RUNTIMES": "fastbox"}, "is not a known sandbox runtime"},
		{"runsc shim without version", map[string]string{"ALLOWED_RUNTIMES": "io.containerd.runsc."}, "is not a known sandbox runtime"},
		{"unknown runtime after a good one", map[string]string{"ALLOWED_RUNTIMES": "runsc,my-alias"}, "is not a known sandbox runtime"},
		{"allowed dns not an ip", map[string]string{"ALLOWED_DNS": "dns.example.com"}, "ALLOWED_DNS must be an IP address"},
		{"home volume size unparsable", map[string]string{"HOME_VOLUME_SIZE": "lots"}, "HOME_VOLUME_SIZE: volume size"},
		{"home volume size below 64M", map[string]string{"HOME_VOLUME_SIZE": "10M"}, "HOME_VOLUME_SIZE: volume size"},
		{"rootfs size unparsable", map[string]string{"CONTAINER_ROOTFS_SIZE": "big"}, "CONTAINER_ROOTFS_SIZE: volume size"},
		{"extra image invalid", map[string]string{"EXTRA_IMAGES": "ok/image:1,Bad Image"}, "EXTRA_IMAGES: image reference"},
		{"extra image path traversal", map[string]string{"EXTRA_IMAGES": "a/../b"}, "EXTRA_IMAGES: image reference"},
		{"offline network equals explicit sandbox network", map[string]string{"SANDBOX_NETWORK": "net1", "OFFLINE_NETWORK": "net1"}, "OFFLINE_NETWORK must differ from SANDBOX_NETWORK"},
		{"offline network equals default sandbox network", map[string]string{"OFFLINE_NETWORK": "ot-sandbox"}, "OFFLINE_NETWORK must differ from SANDBOX_NETWORK"},
		{"max memory zero", map[string]string{"MAX_MEMORY_MB": "0"}, "MAX_MEMORY_MB must be between"},
		{"max memory too large", map[string]string{"MAX_MEMORY_MB": "99999999999"}, "MAX_MEMORY_MB must be between"},
		{"max cpus zero", map[string]string{"MAX_CPUS": "0"}, "MAX_CPUS must be between"},
		{"max cpus too large", map[string]string{"MAX_CPUS": "4097"}, "MAX_CPUS must be between"},
		{"max pids zero", map[string]string{"MAX_PIDS": "0"}, "MAX_PIDS must be between"},
		{"max pids too large", map[string]string{"MAX_PIDS": "4194305"}, "MAX_PIDS must be between"},
		{"max pids not a number", map[string]string{"MAX_PIDS": "many"}, "MAX_PIDS:"},
		{"proxy token missing", nil, "PROXY_TOKEN is required and must be at least 32 characters"},
		{"proxy token too short", map[string]string{"PROXY_TOKEN": goodToken[:31]}, "PROXY_TOKEN is required and must be at least 32 characters"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, failed := runChild(t, c.env)
			if !failed {
				t.Fatalf("want non-zero exit, got success: %q", out)
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("output lacks %q: %q", c.want, out)
			}
		})
	}
}

// With runc explicitly opted in and every other setting valid, startup must
// get past the runtime check and stop at the (still mandatory) token.
func TestRuncOptInStillNeedsToken(t *testing.T) {
	out, failed := runChild(t, map[string]string{
		"ALLOWED_RUNTIMES":    "runsc, runc",
		"ALLOW_RUNC_INSECURE": "1",
	})
	if !failed {
		t.Fatalf("want non-zero exit, got success: %q", out)
	}
	if strings.Contains(out, "is not a known sandbox runtime") {
		t.Fatalf("ALLOW_RUNC_INSECURE=1 did not lift the runc refusal: %q", out)
	}
	if !strings.Contains(out, "PROXY_TOKEN is required") {
		t.Fatalf("want refusal on PROXY_TOKEN, got %q", out)
	}
}

// Known sandbox runtimes pass the runtime guard without any opt-in and startup
// stops at the (still mandatory) token.
func TestSandboxRuntimesAccepted(t *testing.T) {
	for _, rt := range []string{"runsc", "sysbox-runc", "io.containerd.runsc.v1", "runsc,sysbox-runc"} {
		t.Run(rt, func(t *testing.T) {
			out, failed := runChild(t, map[string]string{"ALLOWED_RUNTIMES": rt})
			if !failed {
				t.Fatalf("want non-zero exit, got success: %q", out)
			}
			if strings.Contains(out, "is not a known sandbox runtime") {
				t.Fatalf("runtime %q was refused: %q", rt, out)
			}
			if !strings.Contains(out, "PROXY_TOKEN is required") {
				t.Fatalf("want refusal on PROXY_TOKEN, got %q", out)
			}
		})
	}
}
