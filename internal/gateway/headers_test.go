package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestProxyStripsServiceKeys: a terminal container is user-controlled, so it
// must never receive the gateway key or a service key header, even when a
// client sends one along with an ordinary terminal request.
func TestProxyStripsServiceKeys(t *testing.T) {
	h := newHarness(t)
	req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/p/default/headers?x=1", nil)
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	req.Header.Set("X-User-Id", "alice")
	req.Header.Set("Cookie", "owui=session-cookie")
	req.Header.Set("X-Proxy-Token", "proxy-token-value")
	req.Header.Set("X-Control-Key", "control-key-value")
	req.Header.Set("X-Admin-Key", "admin-key-value")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var got struct {
		URI    string
		Header http.Header
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	for _, name := range []string{"Cookie", "X-Proxy-Token", "X-Control-Key", "X-Admin-Key"} {
		if v := got.Header.Values(name); len(v) != 0 {
			t.Errorf("terminal received %s: %q", name, v)
		}
	}
	for _, secret := range []string{testAPIKey, "session-cookie", "proxy-token-value", "control-key-value", "admin-key-value"} {
		if strings.Contains(string(body), secret) {
			t.Errorf("terminal saw %q", secret)
		}
	}
	if got.Header.Get("X-User-Id") != "alice" || !strings.HasPrefix(got.Header.Get("Authorization"), "Bearer ") {
		t.Errorf("forwarded headers changed: %v", got.Header)
	}
}
