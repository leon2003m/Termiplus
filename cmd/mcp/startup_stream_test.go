//go:build !noshare

package main

import (
	"strings"
	"testing"
)

// The stream listener exists only when sharing is compiled in. A -tags
// noshare build ignores STREAM_LISTEN_ADDR, so these refusals do not apply.
func TestMCPStreamStartupRefusals(t *testing.T) {
	cases := []struct {
		name string
		over map[string]string
		want string
	}{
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
