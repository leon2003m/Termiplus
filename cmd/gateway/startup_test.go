package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStartupChild runs main() in a child process. It does nothing in a
// normal test run.
func TestStartupChild(t *testing.T) {
	if os.Getenv("TP_TEST_CHILD") != "1" {
		t.Skip("helper for the startup refusal tests")
	}
	main()
}

// gwTestKey is a fake 32-character key, built at run time so that secret
// scanners do not see a key literal.
var gwTestKey = strings.Repeat("0123456789abcdef", 2)

// runGatewayChild starts this test binary with a clean explicit environment.
// An empty value in over deletes the variable.
func runGatewayChild(t *testing.T, over map[string]string) (string, error) {
	t.Helper()
	merged := map[string]string{
		"LISTEN_ADDR":     "127.0.0.1:0",
		"GATEWAY_API_KEY": gwTestKey,
		"KEY_SECRET":      gwTestKey,
		"TERMINAL_IMAGE":  "example.test/terminal:latest",
		"DOCKER_API":      "http://127.0.0.1:1",
	}
	for k, v := range over {
		merged[k] = v
	}
	env := []string{"TP_TEST_CHILD=1", "PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	for k, v := range merged {
		if v != "" {
			env = append(env, k+"="+v)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupChild$")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child did not exit within 30s (it started serving?):\n%s", out)
	}
	return string(out), err
}

func TestGatewayStartupRefusals(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	badPolicies := write("bad-policies.json", "{not json")
	notCA := write("not-ca.pem", "this is not a certificate")
	cases := []struct {
		name string
		over map[string]string
		want string
	}{
		{"policies file missing", map[string]string{"POLICIES_FILE": filepath.Join(dir, "absent.json")}, "POLICIES_FILE:"},
		{"policies file invalid", map[string]string{"POLICIES_FILE": badPolicies}, "POLICIES_FILE:"},
		{"netpolicy store unusable", map[string]string{"ADMIN_API_KEY": gwTestKey, "NETPOLICY_FILE": filepath.Join(badPolicies, "sub", "policy.json")}, "netpolicy store:"},
		{"gateway key missing", map[string]string{"GATEWAY_API_KEY": ""}, "GATEWAY_API_KEY is required and must be at least 32 characters"},
		{"gateway key short", map[string]string{"GATEWAY_API_KEY": "short"}, "GATEWAY_API_KEY is required and must be at least 32 characters"},
		{"key secret missing", map[string]string{"KEY_SECRET": ""}, "KEY_SECRET is required and must be at least 32 characters"},
		{"key secret short", map[string]string{"KEY_SECRET": "short"}, "KEY_SECRET is required and must be at least 32 characters"},
		{"terminal image missing", map[string]string{"TERMINAL_IMAGE": ""}, "TERMINAL_IMAGE is required"},
		{"mqtt ca unreadable", map[string]string{"MQTT_URL": "tcp://127.0.0.1:1", "MQTT_CA_FILE": filepath.Join(dir, "absent.pem")}, "MQTT_CA_FILE:"},
		{"mqtt ca without certificates", map[string]string{"MQTT_URL": "tcp://127.0.0.1:1", "MQTT_CA_FILE": notCA}, "MQTT_CA_FILE: no certificates found"},
		{"export max bytes invalid", map[string]string{"EXPORT_MAX_BYTES": "lots"}, "EXPORT_MAX_BYTES:"},
		{"home volume size invalid", map[string]string{"HOME_VOLUME_SIZE": "huge"}, "HOME_VOLUME_SIZE:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGatewayChild(t, tc.over)
			if err == nil {
				t.Fatalf("gateway started with an unsafe configuration; output:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output does not contain %q:\n%s", tc.want, out)
			}
		})
	}
}

// TestGatewayStartupBasePassesEarlierChecks proves the base environment gets
// past every check the refusal cases exercise. A bad MQTT CA file is the
// signal, so no server is started.
func TestGatewayStartupBasePassesEarlierChecks(t *testing.T) {
	out, err := runGatewayChild(t, map[string]string{
		"MQTT_URL": "tcp://127.0.0.1:1", "MQTT_CA_FILE": filepath.Join(t.TempDir(), "absent.pem"),
		"EXPORT_MAX_BYTES": "1G", "HOME_VOLUME_SIZE": "2G",
	})
	if err == nil || !strings.Contains(out, "MQTT_CA_FILE:") {
		t.Fatalf("base environment did not reach the MQTT refusal (err=%v):\n%s", err, out)
	}
	for _, early := range []string{"POLICIES_FILE", "is required", "EXPORT_MAX_BYTES", "HOME_VOLUME_SIZE", "netpolicy store"} {
		if strings.Contains(out, early) {
			t.Fatalf("base environment hit an earlier refusal %q:\n%s", early, out)
		}
	}
}
