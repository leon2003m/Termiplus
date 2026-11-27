package naming

import (
	"regexp"
	"strings"
	"testing"
)

const (
	hash16 = "0123456789abcdef"
	sess12 = "0123456789ab"
)

func TestGeneratorsMatchOwnPatterns(t *testing.T) {
	users := []string{"u1", "a@b.c", "00000000-0000-0000-0000-000000000000", strings.Repeat("x", 128), ""}
	policies := []string{"default", "a", strings.Repeat("z", 24), "p1"}
	for _, u := range users {
		for _, pol := range policies {
			if s := Suffix(u, pol); !regexp.MustCompile(`^` + suffixPattern + `$`).MatchString(s) {
				t.Errorf("Suffix(%q,%q)=%q does not match suffix pattern", u, pol, s)
			}
			c, v, a := Container(u, pol), Volume(u, pol), Archive(u, pol)
			if !ContainerName.MatchString(c) {
				t.Errorf("Container %q rejected", c)
			}
			if !VolumeName.MatchString(v) {
				t.Errorf("Volume %q rejected", v)
			}
			if !ArchiveName.MatchString(a) {
				t.Errorf("Archive %q rejected", a)
			}
			if af := ArchiveFor(v); af != a {
				t.Errorf("ArchiveFor(%q)=%q, want %q", v, af, a)
			}
			e := Ephemeral(u, "session-1", pol)
			if !EphemeralName.MatchString(e) {
				t.Errorf("Ephemeral %q rejected", e)
			}
			// All kinds of one user carry the same user hash.
			for _, n := range []string{c, v, a, e} {
				if got := UserHash(n); got != Suffix(u, pol)[:16] {
					t.Errorf("UserHash(%q)=%q", n, got)
				}
			}
			if !IsManagedContainer(c) || !IsManagedContainer(e) {
				t.Errorf("IsManagedContainer rejects own names %q %q", c, e)
			}
		}
	}
	if Container("u1", "default") == Container("u2", "default") {
		t.Error("different users share a name")
	}
	if Ephemeral("u1", "s1", "default") == Ephemeral("u1", "s2", "default") {
		t.Error("different sessions share a name")
	}
}

func TestPatternsRejectCraftedNames(t *testing.T) {
	good := hash16 + "-default"
	long := hash16 + "-" + strings.Repeat("a", 25)
	cases := []struct {
		name string
		re   *regexp.Regexp
		in   string
	}{}
	add := func(re *regexp.Regexp, prefix string, extra ...string) {
		bad := []string{
			"", prefix, prefix + hash16, prefix + hash16 + "-",
			prefix + "../" + good, prefix + good + "/..", prefix + good + "/x", "../" + prefix + good,
			"/" + prefix + good, prefix + strings.ToUpper(hash16) + "-default", prefix + good + "A",
			prefix + hash16 + "-Default", prefix + long, prefix + good + "-extra", prefix + good + "_x",
			prefix + good + "\n", "\n" + prefix + good, prefix + good + " ", prefix + good + "\x00",
			prefix + hash16[:15] + "-default", prefix + hash16 + "0-default", prefix + "g" + hash16[1:] + "-default",
			"x" + prefix + good, prefix + good + "\r\n", prefix + hash16 + "--default", prefix + hash16 + "-de.fault",
		}
		for _, b := range append(bad, extra...) {
			cases = append(cases, struct {
				name string
				re   *regexp.Regexp
				in   string
			}{prefix, re, b})
		}
	}
	add(ContainerName, ContainerPrefix, EphemeralPrefix+good, VolumePrefix+good, ArchivePrefix+good)
	add(VolumeName, VolumePrefix, ContainerPrefix+good, ArchivePrefix+good, EphemeralPrefix+good)
	add(ArchiveName, ArchivePrefix, ContainerPrefix+good, VolumePrefix+good, EphemeralPrefix+good)
	add(EphemeralName, EphemeralPrefix, ContainerPrefix+good, EphemeralPrefix+good, EphemeralPrefix+hash16+"-"+sess12,
		EphemeralPrefix+hash16+"-"+sess12+"-default\n", EphemeralPrefix+hash16+"-"+sess12+"-"+strings.Repeat("a", 25),
		EphemeralPrefix+hash16+"-"+sess12[:11]+"-default", EphemeralPrefix+hash16+"-"+sess12+"0-default",
		EphemeralPrefix+hash16+"-"+strings.ToUpper(sess12)+"-default", EphemeralPrefix+hash16+"-"+sess12+"-default-x")
	for _, c := range cases {
		if c.re.MatchString(c.in) {
			t.Errorf("%s pattern accepted %q", c.name, c.in)
		}
	}
	// Sanity: the good forms are accepted.
	if !ContainerName.MatchString(ContainerPrefix+hash16+"-default") ||
		!EphemeralName.MatchString(EphemeralPrefix+hash16+"-"+sess12+"-default") {
		t.Error("good names rejected")
	}
}

func TestIsManagedContainerRejectsOtherKinds(t *testing.T) {
	for _, n := range []string{
		Archive("u1", "default"), Volume("u1", "default"), "", "ot-u-", "ot-sandbox",
		Container("u1", "default") + "\n", Container("u1", "default") + "x/..",
		strings.ToUpper(Container("u1", "default")),
	} {
		if IsManagedContainer(n) {
			t.Errorf("IsManagedContainer(%q) = true", n)
		}
	}
}

func TestArchiveForNonVolume(t *testing.T) {
	for _, n := range []string{
		"", "garbage", Container("u1", "default"), Archive("u1", "default"), Ephemeral("u1", "s", "default"),
		Volume("u1", "default") + "\n", Volume("u1", "default") + "/..", "x" + Volume("u1", "default"),
		strings.ToUpper(Volume("u1", "default")),
	} {
		if got := ArchiveFor(n); got != "" {
			t.Errorf("ArchiveFor(%q)=%q, want empty", n, got)
		}
	}
}

func TestUserHashGarbage(t *testing.T) {
	for _, n := range []string{"", "garbage", "ot-u-", "ot-home-zz", Container("u1", "default") + "\n", "../" + Volume("u1", "default"), "ot-x-" + hash16 + "-default"} {
		if got := UserHash(n); got != "" {
			t.Errorf("UserHash(%q)=%q, want empty", n, got)
		}
	}
	if got := UserHash(ArchivePrefix + hash16 + "-default"); got != hash16 {
		t.Errorf("UserHash archive = %q", got)
	}
	if got := UserHash(EphemeralPrefix + hash16 + "-" + sess12 + "-default"); got != hash16 {
		t.Errorf("UserHash ephemeral = %q", got)
	}
}

func TestUserIDLabelValuePolicyNameBoundaries(t *testing.T) {
	idCases := []struct {
		in   string
		want bool
	}{
		{"a", true}, {strings.Repeat("a", 128), true}, {strings.Repeat("a", 129), false}, {"", false},
		{"a.b_c@d:e-f", true}, {"A-Z0-9", true},
		{"a b", false}, {"a/b", false}, {"a\\b", false}, {"a\n", false}, {"\na", false}, {"a\x00", false},
		{"a;b", false}, {"a,b", false}, {"a=b", false}, {"a\"b", false}, {"é", false}, {"../x", false}, {"..", true},
	}
	for _, re := range []*regexp.Regexp{UserID, LabelValue} {
		for _, c := range idCases {
			if got := re.MatchString(c.in); got != c.want {
				t.Errorf("%s(%q)=%v, want %v", re, c.in, got, c.want)
			}
		}
	}
	policyCases := []struct {
		in   string
		want bool
	}{
		{"a", true}, {strings.Repeat("a", 24), true}, {strings.Repeat("a", 25), false}, {"", false},
		{"a1", true}, {"A", false}, {"a-b", false}, {"a_b", false}, {"a.b", false}, {"a\n", false},
		{"a b", false}, {"a/b", false}, {"..", false},
	}
	for _, c := range policyCases {
		if got := PolicyName.MatchString(c.in); got != c.want {
			t.Errorf("PolicyName(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}
