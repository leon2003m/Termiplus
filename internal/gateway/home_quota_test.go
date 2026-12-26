package gateway

import (
	"strings"
	"testing"
	"time"

	"termiplus/internal/naming"
	"termiplus/internal/sockproxy"
)

// With HOME_VOLUME_SIZE the socket proxy refuses a home without that quota or
// with a larger one. The user must see the cause; a smaller quota still works.
func TestHomeQuotaMismatchIsExplained(t *testing.T) {
	for _, c := range []struct {
		name, size, want string
	}{
		{"absent", "", "has no disk quota"},
		{"larger", "1T", "disk quota of 1T, which is larger"},
		{"smaller", "10G", ""},
		{"equal in another unit", "20480M", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, func(o *harnessOpts) {
				o.rules = func(r *sockproxy.Rules) { r.HomeVolumeSize = "20G" }
			})
			vol := naming.Volume("alice", "default")
			h.docker.mu.Lock()
			h.docker.volumes[vol] = map[string]string{naming.LabelUser: "alice", naming.ManagedLabel: naming.ManagedValue}
			if c.size != "" {
				h.docker.volOpts[vol] = map[string]string{"size": c.size}
			}
			h.docker.mu.Unlock()

			code, body := h.get(t, "/files/cwd", "alice", testAPIKey)
			if c.want == "" {
				if code != 200 {
					t.Fatalf("a home within the quota was refused: %d %s", code, body)
				}
				return
			}
			if code != 502 || !strings.Contains(body, c.want) || !strings.Contains(body, "administrator") {
				t.Fatalf("got %d %s, want the cause %q", code, body, c.want)
			}
			if strings.Contains(body, vol) {
				t.Errorf("the answer names the volume: %s", body)
			}

			ws, br := wsDial(t, h.gw.URL, "/api/terminals/sess1", "alice")
			defer ws.Close()
			_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
			if err := writeMaskedText(ws, []byte(`{"type":"auth","token":"`+testAPIKey+`"}`)); err != nil {
				t.Fatal(err)
			}
			if op, p := readServerFrame(t, br); op != 0x8 || !strings.Contains(string(p), "disk quota") {
				t.Errorf("op=%d %q, want a close frame that names the cause", op, p)
			}
		})
	}
}

// A home that the gateway creates carries the quota and starts.
func TestNewHomeCarriesQuota(t *testing.T) {
	h := newHarness(t, func(o *harnessOpts) {
		o.rules = func(r *sockproxy.Rules) { r.HomeVolumeSize = "20G" }
	})
	if code, body := h.get(t, "/files/cwd", "alice", testAPIKey); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
}
