package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"termiplus/internal/naming"
)

func TestDesktopSizeParse(t *testing.T) {
	for _, ok := range []string{"", "1024x720", "1280x800", "1920x1080", "2560x1600"} {
		if _, _, err := parseDesktopSize(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"1023x720", "1024x719", "2561x1600", "2560x1601", "1920", "1920X1080", " 1920x1080", "1920x1080\n", "01920x1080", "1920x0800", "+1920x1080", "1920x1080x24", "99999x1080", "1025x720", "1024x721", "1920x1081"} {
		if _, _, err := parseDesktopSize(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDesktopSizePolicy(t *testing.T) {
	build := func(p Policy) (map[string]Policy, error) {
		p.Runtime, p.MemoryMB, p.CPUs, p.Pids = "sysbox-runc", 512, 1, 256
		policies := map[string]Policy{"default": p}
		_, err := New(Config{APIKey: strings.Repeat("a", 32), KeySecret: strings.Repeat("k", 32), Policies: policies})
		return policies, err
	}
	for p, want := range map[Policy]string{
		{Desktop: true}: "1280x800",
		{Desktop: true, DesktopSize: "1920x1080"}: "1920x1080",
		{}: "",
	} {
		got, err := build(p)
		if err != nil || got["default"].DesktopSize != want {
			t.Errorf("%+v: %q, %v", p, got["default"].DesktopSize, err)
		}
	}
	for _, p := range []Policy{{DesktopSize: "1920x1080"}, {Desktop: true, DesktopSize: "800x600"}} {
		if _, err := build(p); err == nil || !strings.Contains(err.Error(), "desktop_size") {
			t.Errorf("%+v: %v", p, err)
		}
	}
}

func TestDesktopSizeSpecNotShared(t *testing.T) {
	shared := specPolicies(map[string]Policy{
		"default": {Desktop: true, DesktopSize: "1920x1080"},
		"small":   {Desktop: true, DesktopSize: "1280x800"},
	})
	if shared["small"] != "small" {
		t.Fatalf("schema shared across screen sizes: %v", shared)
	}
}

func TestDesktopSizeSchemaTexts(t *testing.T) {
	r := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(openTerminal0194Schema))}
	if err := describeDesktopActions(r, "1920x1080", false); err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0..1919 on this 1920x1080", "0..1079 on this 1920x1080", "round(u*1920/1000)", "round(v*1080/1000)", "near y=1055", "pixel (960,1037)", "use the size of the screenshot"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, old := range []string{"1280", "1279", "799"} {
		if strings.Contains(string(body), old) {
			t.Errorf("old size %q left", old)
		}
	}
}

// The policy's size must reach both the container and the published schema
// through the real start and proxy path.
func TestDesktopSizeThroughProxy(t *testing.T) {
	for _, size := range []string{"1280x800", "1920x1080"} {
		t.Run(size, func(t *testing.T) {
			h := newHarness(t, func(o *harnessOpts) {
				o.gateway = func(c *Config) {
					c.Policies["default"] = Policy{Runtime: "runsc", MemoryMB: 1, CPUs: 1, Pids: 1, Desktop: true, DesktopSize: size}
				}
			})
			code, body := h.get(t, "/openapi.json", "alice", testAPIKey)
			if code != 200 || !strings.Contains(body, "This Linux desktop returns "+size+" screenshots") {
				t.Fatalf("schema: %d %s", code, body)
			}
			env := h.env(t, naming.Container(specUser, "default"))
			if !slices.Contains(env, "OPEN_TERMINAL_DESKTOP_SIZE="+size) {
				t.Fatalf("env: %v", env)
			}
		})
	}
}
