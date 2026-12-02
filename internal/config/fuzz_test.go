package config

import (
	"strconv"
	"strings"
	"testing"
)

// FuzzParseSize checks that an accepted size is never negative, never wraps,
// and is exactly the number times its binary unit.
func FuzzParseSize(f *testing.F) {
	for _, s := range []string{
		"0", "1", "512M", "20G", "1T", " 20g ", "4611686018427387904", "9223372036854775807",
		"9223372036854775808", "8589934592G", "4096T", "4194304T", "-1", "-1G", "+5M",
		"1e3", "0x10", "", "M", "G1", "1 G", "1_000", "1.5G", "٣M",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		n, err := ParseSize(v)
		if err != nil {
			return
		}
		if n < 0 {
			t.Fatalf("ParseSize(%q) = %d, negative", v, n)
		}
		s := strings.ToUpper(strings.TrimSpace(v))
		shift := uint(0)
		switch {
		case strings.HasSuffix(s, "M"):
			shift = 20
		case strings.HasSuffix(s, "G"):
			shift = 30
		case strings.HasSuffix(s, "T"):
			shift = 40
		}
		if shift > 0 {
			s = s[:len(s)-1]
		}
		base, perr := strconv.ParseInt(s, 10, 64)
		if perr != nil {
			t.Fatalf("ParseSize(%q) accepted a number that does not parse: %v", v, perr)
		}
		if n>>shift != base || n&(1<<shift-1) != 0 {
			t.Fatalf("ParseSize(%q) = %d, want %d << %d without overflow", v, n, base, shift)
		}
	})
}
