package gateway

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"

	"termiplus/internal/denylog"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Every key check of the gateway leaves a log line, without the key.
func TestRefusedKeysAreLogged(t *testing.T) {
	admin, _ := withAdmin(t)
	h := newHarness(t, admin, func(o *harnessOpts) {
		prev := o.gateway
		o.gateway = func(c *Config) {
			prev(c)
			c.ControlKey = strings.Repeat("c", 40)
		}
	})
	const wrong = "wrong-key-wrong-key-wrong-key-wrong"
	const capability = "cap-secret"
	for _, c := range []struct {
		path, header, value, reason string
		want                        int
	}{
		{"/admin/netpolicy", "X-Admin-Key", wrong, "missing or wrong admin key", 401},
		{controlPrefix + "workspaces", controlKeyHeader, wrong, "missing or wrong control key", 401},
		{"/files/cwd", "Authorization", "Bearer " + wrong, "missing or wrong bearer key", 401},
		{"/browser/view/s1/" + capability + "/stream", "Authorization", "Bearer " + wrong, "missing or wrong bearer key", 401},
		{"/files/cwd", "Authorization", "Bearer " + testAPIKey, "no X-User-Id header", 400},
	} {
		denylog.Reset()
		var out lockedBuffer
		old := log.Writer()
		log.SetOutput(&out)
		req, _ := http.NewRequest(http.MethodGet, h.gw.URL+c.path, nil)
		req.Header.Set(c.header, c.value)
		resp, err := http.DefaultClient.Do(req)
		log.SetOutput(old)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d, want %d", c.path, resp.StatusCode, c.want)
		}
		got := out.String()
		if !strings.Contains(got, "DENY") || !strings.Contains(got, c.reason) {
			t.Errorf("%s: log = %q, want %q", c.path, got, c.reason)
		}
		if strings.Contains(got, wrong) || strings.Contains(got, testAPIKey) || strings.Contains(got, capability) {
			t.Errorf("%s: a credential is in the log: %q", c.path, got)
		}
	}
}
