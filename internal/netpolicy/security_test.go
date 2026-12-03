package netpolicy

import (
	"net/netip"
	"regexp"
	"strings"
	"testing"
)

// NET-01: control characters, spaces and option-like values never pass
// validation, and every rendered line of an accepted policy keeps the
// one-record grammar the forwarder and firewall.sh parse.
func TestValidateRefusesInjection(t *testing.T) {
	long := strings.Repeat("a.", 127) // 254 characters
	for name, p := range map[string]Policy{
		"dns name newline": {DNS: []DNSEntry{{Name: "a\n10.0.0.1 b", IP: "10.0.0.5"}}},
		"dns name space":   {DNS: []DNSEntry{{Name: "a b", IP: "10.0.0.5"}}},
		"dns name hash":    {DNS: []DNSEntry{{Name: "a#b", IP: "10.0.0.5"}}},
		"dns name option":  {DNS: []DNSEntry{{Name: "-x", IP: "10.0.0.5"}}},
		"dns name 254":     {DNS: []DNSEntry{{Name: long, IP: "10.0.0.5"}}},
		"dns ip newline":   {DNS: []DNSEntry{{Name: "db", IP: "10.0.0.5\n"}}},
		"cidr injection":   {Egress: []EgressRule{{CIDR: "10.0.0.5/32 -j ACCEPT", Port: 1, Proto: TCP}}},
		"proto newline":    {Egress: []EgressRule{{CIDR: "10.0.0.5/32", Port: 1, Proto: "tcp\n"}}},
	} {
		if _, err := Validate(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

var (
	hostsLine  = regexp.MustCompile(`^[0-9a-f.:]+ [a-z0-9][a-z0-9.-]*$`)
	egressLine = regexp.MustCompile(`^(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})/(\d{1,2}) (any|\d{1,5}) (tcp|udp)$`)
)

func TestRenderedLinesKeepGrammar(t *testing.T) {
	v, err := Validate(Policy{
		DNS: []DNSEntry{{Name: " DB.Internal ", IP: "10.0.0.5"}, {Name: "v6.lan", IP: "2001:db8::1"}},
		Egress: []EgressRule{
			{CIDR: "10.0.0.5/32", Port: 5432, Proto: TCP},
			{CIDR: "192.168.50.0/24", Port: 0, Proto: UDP},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines(v.DnsmasqHosts()) {
		if !hostsLine.MatchString(l) {
			t.Errorf("hosts line %q", l)
		}
	}
	for _, l := range lines(v.EgressRules()) {
		m := egressLine.FindStringSubmatch(l)
		if m == nil {
			t.Errorf("egress line %q", l)
			continue
		}
		// what firewall.sh's policy_destination_ok accepts: canonical,
		// masked IPv4 and outside its own never-allowed ranges
		pfx, err := netip.ParsePrefix(m[1] + "/" + m[2])
		if err != nil || pfx.String() != m[1]+"/"+m[2] || pfx.Masked() != pfx {
			t.Errorf("egress cidr %q not canonical", l)
		}
		if d, bad := overlapsAny(pfx, DenyList()); bad {
			t.Errorf("egress %q overlaps %s", l, d)
		}
	}
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// NET-02: a DNS name cannot point terminals at a never-allowed address in
// any spelling.
func TestDNSEntriesRefuseDenyListTargets(t *testing.T) {
	for _, ip := range []string{"169.254.169.254", "172.30.0.2", "127.0.0.1", "::ffff:172.30.0.1", "::ffff:127.0.0.1", "::1", "fe80::1", "100.64.0.1", "172.30.1.2"} {
		if _, err := Validate(Policy{DNS: []DNSEntry{{Name: "x.internal", IP: ip}}}); err == nil {
			t.Errorf("dns entry to %s accepted", ip)
		}
	}
}
