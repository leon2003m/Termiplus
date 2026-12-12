package sockproxy

import (
	"net/http"
	"testing"

	"termiplus/internal/naming"
)

// TestContainerOpDecisions pins the allow/deny decision of every per-container
// operation: which method, path and query reaches the daemon (or nothing).
func TestContainerOpDecisions(t *testing.T) {
	p, d, term := setup(t, testRules)
	helper := naming.Archive("u1", "default")
	home := naming.HomeDir

	cases := []struct {
		name, method, target string
		want                 int
		forwarded            string // expected daemon request "METHOD path?query"; empty: nothing but inspects
	}{
		{"inspect", "GET", "/containers/" + term + "/json", 200, "GET /containers/" + termID + "/json?"},
		{"inspect with query", "GET", "/containers/" + term + "/json?size=1", 403, ""},
		{"start", "POST", "/containers/" + term + "/start", 204, "POST /containers/" + termID + "/start?"},
		{"start with query", "POST", "/containers/" + term + "/start?detachKeys=x", 403, ""},
		{"start helper", "POST", "/containers/" + helper + "/start", 403, ""},
		{"stop helper", "POST", "/containers/" + helper + "/stop", 403, ""},
		{"stop with timeout", "POST", "/containers/" + term + "/stop?t=5", 204, "POST /containers/" + termID + "/stop?t=5"},
		{"stop non-numeric timeout", "POST", "/containers/" + term + "/stop?t=5x", 403, ""},
		{"stop other query", "POST", "/containers/" + term + "/stop?signal=KILL", 403, ""},
		{"delete", "DELETE", "/containers/" + term, 204, "DELETE /containers/" + termID + "?"},
		{"delete force", "DELETE", "/containers/" + term + "?force=true", 204, "DELETE /containers/" + termID + "?force=1"},
		{"delete force=0", "DELETE", "/containers/" + term + "?force=0", 403, ""},
		{"delete volumes", "DELETE", "/containers/" + term + "?v=1", 403, ""},
		{"archive get helper", "GET", "/containers/" + helper + "/archive?path=" + home, 204, "GET /containers/" + helperID + "/archive?path=%2Fhome%2Fuser"},
		{"archive of terminal", "GET", "/containers/" + term + "/archive?path=" + home, 403, ""},
		{"archive other path", "GET", "/containers/" + helper + "/archive?path=/etc", 403, ""},
		{"archive no path", "GET", "/containers/" + helper + "/archive", 403, ""},
		{"archive extra query", "GET", "/containers/" + helper + "/archive?path=" + home + "&noOverwriteDirNonDir=1", 403, ""},
		{"archive duplicate path", "GET", "/containers/" + helper + "/archive?path=" + home + "&path=/etc", 403, ""},
		{"archive wrong method", "POST", "/containers/" + helper + "/archive?path=" + home, 403, ""},
		{"unknown action", "POST", "/containers/" + term + "/exec", 403, ""},
		{"wrong method", "GET", "/containers/" + term + "/stop", 403, ""},
		{"unknown container", "POST", "/containers/" + naming.Container("u9", "default") + "/stop", 404, ""},
	}
	for _, c := range cases {
		d.reset()
		rec := call(p, c.method, c.target, nil, nil)
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body.String())
			continue
		}
		reqs := d.requests()
		if c.forwarded == "" {
			onlyInspects(t, c.name, reqs)
			continue
		}
		last := reqs[len(reqs)-1]
		if got := last.Method + " " + last.Path + "?" + last.RawQuery; got != c.forwarded {
			t.Errorf("%s: daemon got %q, want %q", c.name, got, c.forwarded)
		}
	}
}

// TestResolveOwnedStatuses checks what resolveOwned reports for daemon answers.
func TestResolveOwnedStatuses(t *testing.T) {
	p, d, term := setup(t, testRules)
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		d.inspectErr = status
		_, _, got, err := p.resolveOwned(t.Context(), term)
		if err == nil || got != status {
			t.Errorf("inspect %d: got status %d err %v", status, got, err)
		}
	}
	d.inspectErr = 0
	id, name, status, err := p.resolveOwned(t.Context(), term)
	if err != nil || id != termID || name != term || status != http.StatusOK {
		t.Fatalf("resolve: %q %q %d %v", id, name, status, err)
	}
	if _, _, status, err := p.resolveOwned(t.Context(), naming.Container("u8", "x")); err == nil || status != http.StatusNotFound {
		t.Fatalf("missing: status %d err %v", status, err)
	}
}
