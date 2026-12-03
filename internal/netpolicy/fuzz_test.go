package netpolicy

import (
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

// FuzzValidate builds a one-DNS, one-egress policy from raw strings. Whatever
// Validate accepts must stay clear of the deny-list, and the rendered files
// must keep one record per line with a fixed number of fields.
func FuzzValidate(f *testing.F) {
	f.Add("db.internal", "10.0.0.5", "10.0.0.0/24", 5432, "tcp")
	f.Add("a", "2001:db8::1", "192.168.1.1/32", 0, "udp")
	f.Add("a\n10.0.0.1 b", "10.0.0.5", "10.0.0.5/32", 1, "tcp")
	f.Add("db", "10.0.0.5\n", "10.0.0.5/32 -j ACCEPT", 1, "tcp")
	f.Add("db", "::ffff:127.0.0.1", "::ffff:10.0.0.0/104", 1, "tcp")
	f.Add("db", "fe80::1%eth0", "169.254.169.254/32", 80, "tcp")
	f.Add("db", "100.64.0.1", "0.0.0.0/0", 80, "tcp")
	f.Add("db", "172.30.0.2", "172.30.0.0/16", 80, "tcp")
	f.Add("-x", "10.0.0.1", "10.0.0.5/32", 70000, "tcp\n")
	f.Add(" db ", "010.0.0.1", "10.0.0.5/33", -1, "icmp")
	f.Fuzz(func(t *testing.T, name, ip, cidr string, port int, proto string) {
		v, err := Validate(Policy{
			DNS:    []DNSEntry{{Name: name, IP: ip}},
			Egress: []EgressRule{{CIDR: cidr, Port: port, Proto: Proto(proto)}},
		})
		if err != nil {
			return
		}
		for _, e := range v.DNS {
			a, err := netip.ParseAddr(e.IP)
			if err != nil || a.Zone() != "" || a.String() != e.IP {
				t.Fatalf("dns ip %q is not canonical", e.IP)
			}
			for _, d := range DenyList() {
				if d.Contains(a) || d.Contains(a.Unmap()) {
					t.Fatalf("dns ip %s is in deny range %s", a, d)
				}
			}
		}
		for _, r := range v.Egress {
			p, err := netip.ParsePrefix(r.CIDR)
			if err != nil || !p.Addr().Is4() || p.Masked() != p {
				t.Fatalf("egress cidr %q is not a plain masked IPv4 prefix", r.CIDR)
			}
			for _, d := range DenyList() {
				if d.Overlaps(p) {
					t.Fatalf("egress cidr %s overlaps deny range %s", p, d)
				}
			}
			if r.Port < 0 || r.Port > 65535 || (r.Proto != TCP && r.Proto != UDP) {
				t.Fatalf("egress rule %+v has bad port or proto", r)
			}
		}
		for _, line := range strings.Split(strings.TrimSuffix(v.DnsmasqHosts(), "\n"), "\n") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			if len(strings.Fields(line)) != 2 || strings.Count(line, " ") != 1 {
				t.Fatalf("hosts line %q is not one IP and one name", line)
			}
		}
		for _, line := range strings.Split(strings.TrimSuffix(v.EgressRules(), "\n"), "\n") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Split(line, " ")
			if len(fields) != 3 {
				t.Fatalf("egress line %q does not have three fields", line)
			}
			if _, err := netip.ParsePrefix(fields[0]); err != nil {
				t.Fatalf("egress line %q: bad cidr", line)
			}
			if fields[1] != "any" {
				if n, err := strconv.Atoi(fields[1]); err != nil || n < 1 || n > 65535 {
					t.Fatalf("egress line %q: bad port", line)
				}
			}
			if fields[2] != "tcp" && fields[2] != "udp" {
				t.Fatalf("egress line %q: bad proto", line)
			}
		}
	})
}
