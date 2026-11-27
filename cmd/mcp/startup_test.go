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

const mcpTestKey = "0123456789abcdef0123456789abcdef"

// runMCPChild starts this test binary with a clean explicit environment. An
// empty value in over deletes the variable. It returns the exit state and the
// combined output.
func runMCPChild(t *testing.T, base, over map[string]string) (string, error) {
	t.Helper()
	env := []string{"TP_TEST_CHILD=1", "PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	merged := map[string]string{}
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range over {
		merged[k] = v
	}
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

// mcpProxyBase is a configuration that passes every check before the last
// one. It uses the stub backend, so nothing leaves the machine.
func mcpProxyBase(t *testing.T) map[string]string {
	dir := t.TempDir()
	ent := filepath.Join(dir, "ent.json")
	if err := os.WriteFile(ent, []byte(`{"default":"deny"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"LISTEN_ADDR":           "127.0.0.1:0",
		"MCP_STUB_BACKEND":      "1",
		"CONTROL_API_KEY":       mcpTestKey,
		"MCP_AUTH":              "proxy",
		"MCP_OWUI_PLUGIN_KEY":   mcpTestKey,
		"MCP_ENTITLEMENTS_FILE": ent,
		"MCP_IDENTITY_FILE":     filepath.Join(dir, "ids.json"),
		"CONSOLE_PUBLIC_URL":    "https://console.example.test",
		"STREAM_PUBLIC_URL":     "https://desk.example.test",
	}
}

func TestMCPStartupRefusals(t *testing.T) {
	dir := t.TempDir()
	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte(`{"default":"maybe"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		over map[string]string
		want string
	}{
		{"no control key and no stub", map[string]string{"CONTROL_API_KEY": "", "MCP_STUB_BACKEND": ""}, "CONTROL_API_KEY is required"},
		{"dev token with proxy", map[string]string{"MCP_DEV_TOKEN": mcpTestKey}, "MCP_DEV_TOKEN must not be set with MCP_AUTH=proxy"},
		{"owui key missing", map[string]string{"MCP_OWUI_PLUGIN_KEY": ""}, "MCP_OWUI_PLUGIN_KEY is required with MCP_AUTH=proxy"},
		{"owui key short", map[string]string{"MCP_OWUI_PLUGIN_KEY": "short"}, "MCP_OWUI_PLUGIN_KEY must be at least 32 characters"},
		{"dev mode without token", map[string]string{"MCP_AUTH": "dev", "MCP_OWUI_PLUGIN_KEY": ""}, "MCP_DEV_TOKEN is required and must be at least 32 characters"},
		{"dev mode short token", map[string]string{"MCP_AUTH": "dev", "MCP_DEV_TOKEN": "short"}, "MCP_DEV_TOKEN is required and must be at least 32 characters"},
		{"auth mode unset", map[string]string{"MCP_AUTH": ""}, "MCP_AUTH must be"},
		{"auth mode unknown", map[string]string{"MCP_AUTH": "none"}, "MCP_AUTH must be"},
		{"entitlements file missing", map[string]string{"MCP_ENTITLEMENTS_FILE": filepath.Join(dir, "absent.json")}, "MCP_ENTITLEMENTS_FILE:"},
		{"entitlements file invalid", map[string]string{"MCP_ENTITLEMENTS_FILE": badJSON}, "MCP_ENTITLEMENTS_FILE:"},
		{"entitlements required with proxy", map[string]string{"MCP_ENTITLEMENTS_FILE": ""}, "MCP_ENTITLEMENTS_FILE is required with MCP_AUTH=proxy"},
		{"keycloak url invalid", map[string]string{"MCP_KC_ADMIN_URL": "ftp://kc.example.test", "MCP_KC_CLIENT_SECRET": mcpTestKey}, "MCP_KC_ADMIN_URL:"},
		{"keycloak secret missing", map[string]string{"MCP_KC_ADMIN_URL": "https://kc.example.test"}, "MCP_KC_CLIENT_SECRET is required"},
		{"stream and console same origin", map[string]string{"STREAM_PUBLIC_URL": "https://console.example.test:443"}, "STREAM_PUBLIC_URL (desktops) must be a different origin"},
		{"stream url unparsable counts as same", map[string]string{"STREAM_PUBLIC_URL": "http://[bad"}, "STREAM_PUBLIC_URL (desktops) must be a different origin"},
		{"owui key needs identity file", map[string]string{"MCP_IDENTITY_FILE": ""}, "MCP_OWUI_PLUGIN_KEY needs MCP_IDENTITY_FILE"},
		{"departed needs keycloak", map[string]string{"MCP_DEPARTED_AFTER": "24h"}, "MCP_DEPARTED_AFTER needs user management"},
		{"ui needs proxy auth", map[string]string{"UI_LISTEN_ADDR": "127.0.0.1:0", "MCP_AUTH": "dev", "MCP_OWUI_PLUGIN_KEY": "", "MCP_DEV_TOKEN": mcpTestKey}, "UI_LISTEN_ADDR needs MCP_AUTH=proxy and MCP_IDENTITY_FILE"},
		{"ui needs console url", map[string]string{"UI_LISTEN_ADDR": "127.0.0.1:0", "CONSOLE_PUBLIC_URL": ""}, "UI_LISTEN_ADDR needs CONSOLE_PUBLIC_URL"},
		{"stream needs proxy auth", map[string]string{"STREAM_LISTEN_ADDR": "127.0.0.1:0", "MCP_AUTH": "dev", "MCP_OWUI_PLUGIN_KEY": "", "MCP_DEV_TOKEN": mcpTestKey}, "STREAM_LISTEN_ADDR needs MCP_AUTH=proxy"},
		{"stream needs control key", map[string]string{"STREAM_LISTEN_ADDR": "127.0.0.1:0", "CONTROL_API_KEY": ""}, "STREAM_LISTEN_ADDR needs MCP_AUTH=proxy, MCP_IDENTITY_FILE and CONTROL_API_KEY"},
		{"stream needs console url", map[string]string{"STREAM_LISTEN_ADDR": "127.0.0.1:0", "CONSOLE_PUBLIC_URL": ""}, "STREAM_LISTEN_ADDR needs CONSOLE_PUBLIC_URL and STREAM_PUBLIC_URL"},
		{"stream needs stream url", map[string]string{"STREAM_LISTEN_ADDR": "127.0.0.1:0", "STREAM_PUBLIC_URL": ""}, "STREAM_LISTEN_ADDR needs CONSOLE_PUBLIC_URL and STREAM_PUBLIC_URL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runMCPChild(t, mcpProxyBase(t), tc.over)
			if err == nil {
				t.Fatalf("mcp started with an unsafe configuration; output:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("output does not contain %q:\n%s", tc.want, out)
			}
		})
	}
}

// TestMCPStartupBasePassesEarlierChecks proves the base environment gets past
// every check the refusal cases exercise. The last refusal is used as the
// signal, so no server is started.
func TestMCPStartupBasePassesEarlierChecks(t *testing.T) {
	out, err := runMCPChild(t, mcpProxyBase(t), map[string]string{
		"UI_LISTEN_ADDR": "127.0.0.1:0", "CONSOLE_PUBLIC_URL": "",
	})
	if err == nil || !strings.Contains(out, "UI_LISTEN_ADDR needs CONSOLE_PUBLIC_URL") {
		t.Fatalf("base environment did not reach the last refusal (err=%v):\n%s", err, out)
	}
	for _, early := range []string{"CONTROL_API_KEY is required", "MCP_AUTH must be", "MCP_ENTITLEMENTS_FILE", "MCP_OWUI_PLUGIN_KEY", "different origin", "needs user management"} {
		if strings.Contains(out, early) {
			t.Fatalf("base environment hit an earlier refusal %q:\n%s", early, out)
		}
	}
}
