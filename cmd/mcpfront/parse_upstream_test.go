package main

import "testing"

func TestParseUpstreamRejectsNonHTTP(t *testing.T) {
	for _, c := range []struct {
		raw string
		ok  bool
	}{
		{"http://mcp:8080", true},
		{"https://mcp.example/path", true},
		{"", false},
		{"mcp:8080", false},
		{"ftp://mcp", false},
		{"file:///etc/passwd", false},
		{"http://", false},
		{"http://%zz", false},
	} {
		u, err := parseUpstream(c.raw)
		if (err == nil) != c.ok {
			t.Errorf("parseUpstream(%q): err=%v, want ok=%v", c.raw, err, c.ok)
		}
		if err == nil && u.Host == "" {
			t.Errorf("parseUpstream(%q): empty host accepted", c.raw)
		}
	}
}
