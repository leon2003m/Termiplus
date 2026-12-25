package gateway

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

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

// Each refused first message of a WebSocket is logged, without its content.
func TestRefusedWebSocketMessagesAreLogged(t *testing.T) {
	h := newHarness(t)
	old := log.Writer()
	t.Cleanup(func() { log.SetOutput(old) })
	for _, c := range []struct{ msg, reason string }{
		{"", "no valid first message"},
		{`{"type":"other","token":"secret-value"}`, "invalid auth message"},
		{`{"type":"auth","token":"secret-value"}`, "wrong key"},
		{`{"type":"auth","token":"` + testAPIKey + `","chat_id":"secret-value/.."}`, "invalid chat id"},
		{`{"type":"auth","token":"` + testAPIKey + `","chat_id":"chat2"}`, "conflicting chat id"},
	} {
		denylog.Reset()
		var out lockedBuffer
		log.SetOutput(&out)
		conn, br := wsDial(t, h.gw.URL, "/api/terminals/sess1", "alice")
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if c.msg == "" {
			// An unmasked frame is refused at once.
			_, _ = conn.Write([]byte{0x81, 0x01, 'x'})
		} else if err := writeMaskedText(conn, []byte(c.msg)); err != nil {
			t.Fatal(err)
		}
		op, _ := readServerFrame(t, br)
		conn.Close()
		log.SetOutput(old)
		got := out.String()
		if op != 0x8 || !strings.Contains(got, "DENY") || !strings.Contains(got, c.reason) {
			t.Errorf("%s: op=%d log=%q", c.reason, op, got)
		}
		if strings.Contains(got, "secret-value") || strings.Contains(got, testAPIKey) {
			t.Errorf("%s: message content is in the log: %q", c.reason, got)
		}
	}
}

// A refused chat header is logged, without its value.
func TestRefusedSessionHeadersAreLogged(t *testing.T) {
	h := newHarness(t)
	old := log.Writer()
	t.Cleanup(func() { log.SetOutput(old) })
	for _, c := range []struct {
		values []string
		reason string
	}{
		{[]string{"secret-value", "chat2"}, "duplicate X-Session-Id"},
		{[]string{"secret-value/.."}, "invalid X-Session-Id"},
	} {
		denylog.Reset()
		var out lockedBuffer
		log.SetOutput(&out)
		req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/files", nil)
		req.Header.Set("Authorization", "Bearer "+testAPIKey)
		req.Header.Set("X-User-Id", "alice")
		req.Header["X-Session-Id"] = c.values
		resp, err := http.DefaultClient.Do(req)
		log.SetOutput(old)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		got := out.String()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(got, "DENY") || !strings.Contains(got, c.reason) || strings.Contains(got, "secret-value") {
			t.Errorf("%s: status %d, log %q", c.reason, resp.StatusCode, got)
		}
	}
}
