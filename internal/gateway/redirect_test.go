package gateway

import (
	"net/http"
	"net/url"
	"testing"
)

// TestTerminalRedirectConfined: a terminal answer's Location never leaves the
// terminal. Open WebUI reads gateway answers from its backend; an absolute or
// host-relative Location would point that backend at any address the
// workspace picks (cloud metadata, internal services).
func TestTerminalRedirectConfined(t *testing.T) {
	h := newHarness(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	get := func(to ...string) []string {
		t.Helper()
		q := url.Values{"to": to}
		req, _ := http.NewRequest(http.MethodGet, h.gw.URL+"/p/default/redir?"+q.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+testAPIKey)
		req.Header.Set("X-User-Id", "alice")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("redirect to %q: status %d", to, resp.StatusCode)
		}
		return resp.Header.Values("Location")
	}

	for _, bad := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"https://evil.example/",
		"//evil.example/x",
		"/\\evil.example/x",
		"\\\\evil.example/x",
		"/\t/evil.example/x",
		"http:evil.example",
		"javascript:alert(1)",
		"https://TERMINAL/x",      // terminal host, other scheme
		"http://user@TERMINAL/x",  // credentials
		"http://TERMINAL//evil/x", // path that reads as a host once stripped
	} {
		if got := get(bad); len(got) != 0 {
			t.Errorf("Location %q passed as %q", bad, got)
		}
	}
	if got := get("/files/cwd", "/other"); len(got) != 0 {
		t.Errorf("two Location values passed as %q", got)
	}

	for in, want := range map[string]string{
		"/files/cwd":                "/files/cwd",
		"files/cwd?x=1":             "files/cwd?x=1",
		"http://TERMINAL/docs/?a=b": "/docs/?a=b",
		"http://TERMINAL":           "/",
	} {
		got := get(in)
		if len(got) != 1 || got[0] != want {
			t.Errorf("Location %q became %q, want %q", in, got, want)
		}
	}
}
