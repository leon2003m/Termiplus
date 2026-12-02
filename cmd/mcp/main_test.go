package main

import "testing"

// Role lists from the environment: blanks and empty entries are dropped.
func TestSplitRoles(t *testing.T) {
	for in, want := range map[string][]string{
		"":                       nil,
		" , ,":                   nil,
		"admin":                  {"admin"},
		" admin , termiplus-ops": {"admin", "termiplus-ops"},
		"a,,b,":                  {"a", "b"},
	} {
		got := splitRoles(in)
		if len(got) != len(want) {
			t.Errorf("splitRoles(%q) = %q, want %q", in, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("splitRoles(%q) = %q, want %q", in, got, want)
			}
		}
	}
}
