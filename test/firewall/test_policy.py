"""Firewall policy regressions with dummy identities and transactional command models.

No Docker daemon or host networking access. The real restore transaction is also
exercised in a fresh network namespace by integration/firewall-policy.py.
"""
import ipaddress
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SOURCE = (ROOT / "deploy/firewall.sh").read_text()
VALIDATION = SOURCE[SOURCE.index("policy_destination_ok() {"):SOURCE.index("# Bridge-netfilter")]
CURRENT = SOURCE[SOURCE.index("# Each forwarder upstream"):SOURCE.index('if [ "${1:-}" = --if-needed ]')]
RENDER = SOURCE[SOURCE.index("# Remove only our unconditional hooks"):SOURCE.index("\napply_ip_policy\n")]
DISCOVERY = SOURCE[SOURCE.index("mac_of() {"):SOURCE.index("# pin_ip IP")]
PORT_DISCOVERY = SOURCE[SOURCE.index("port_macs() {"):SOURCE.index("# ebtables -C")]
FUNCTIONS = VALIDATION + CURRENT + RENDER
VARIABLES = """
BRIDGE=ot-sandbox
OFFLINE_BRIDGE=ot-offline
SANDBOX=172.30.0.0/24
GATEWAY=172.30.0.2
FORWARDER=172.30.0.3
OFFLINE_GATEWAY=172.30.1.2
OFFLINE_SUBNET=172.30.1.0/24
DNS_UPSTREAM=192.0.2.53
mac=02:00:00:00:00:02
forwarder_mac=02:00:00:00:00:03
offline_gateway_mac=02:00:00:00:01:02
port=veth-gateway
forwarder_port=veth-forwarder
offline_gateway_port=veth-offline
SCRIPT_FILE=$SCRIPT_DIR/firewall.sh
ebtables() { printf '%s\\n' "${SERVICE_PINS:-service-pins}"; }
mac_of() { echo 02:00:00:00:00:02; }
port_of() { echo veth-service; }
port_macs() { :; }
source_pins_current() { return 0; }
eb_jump_exists() { return 0; }
"""

# Updates are staged in a separate dictionary and published only at COMMIT.
# The independent verdict below checks policy effects, not string equality.
MOCK = r'''#!/usr/bin/python3
import copy,json,os,sys
from pathlib import Path
p=Path(os.environ['STATE']);s=json.loads(p.read_text());a=sys.argv[1:]
name=Path(sys.argv[0]).name;family='v6' if name.startswith('ip6') else 'v4'
assert a[:2]==['-w','10'];a=a[2:]
if name.endswith('restore'):
 assert '--noflush' in a
 stage='test' if '--test' in a else 'commit'
 text=sys.stdin.read();assert text.startswith('*filter\n') and text.endswith('COMMIT\n')
 if s.get('fail')==family+'-'+stage:sys.exit(1)
 cs=copy.deepcopy(s[family])
 for line in text.splitlines()[1:-1]:
  r=line.split()
  if r[0].startswith(':'):cs[r[0][1:]]=[]
  elif r[0]=='-A':cs[r[1]].append(r)
  elif r[0]=='-D':cs[r[1]].remove(['-A']+r[1:])
  elif r[0]=='-I':cs[r[1]].insert(int(r[2])-1,['-A',r[1]]+r[3:])
  else:raise AssertionError(line)
 if stage=='commit':s[family]=cs;p.write_text(json.dumps(s))
else:
 assert a[0]=='-S'
 if a[1] not in s[family]:sys.exit(1)
 print('-N '+a[1])
 for r in s[family][a[1]]:print(' '.join(r))
'''

SYSCTL = """#!/bin/sh
d=$SYSCTL_DIR
if [ "$1" = -n ]; then cat "$d/$2" 2>/dev/null; exit $?; fi
[ -e "$d/ro" ] && exit 0
kv=$2; printf '%s\\n' "${kv#*=}" >"$d/${kv%%=*}"
"""


def verdict(text, chain="TERMIPLUS", src="172.30.0.150", dst="192.168.1.5",
            proto="tcp", dport="443", sport="40000", state="NEW",
            incoming="ot-sandbox", outgoing="eth0"):
    """Small independent packet matcher for the filter rules used here."""
    for line in text.splitlines():
        r = line.split()
        if r[:2] != ["-A", chain]:
            continue
        if "!" in r:  # only "! -s NET" is used
            i = r.index("!")
            if ipaddress.ip_address(src) in ipaddress.ip_network(r[i + 2]):
                continue
            del r[i:i + 3]
        fields = dict(zip(r[2::2], r[3::2]))
        if any(key in fields and fields[key] != value for key, value in
               (("-i", incoming), ("-o", outgoing), ("-p", proto),
                ("--dport", dport), ("--sport", sport))):
            continue
        if any(key in fields and ipaddress.ip_address(value) not in
               ipaddress.ip_network(fields[key]) for key, value in (("-s", src), ("-d", dst))):
            continue
        if "--ctstate" in fields and state not in fields["--ctstate"].split(","):
            continue
        return fields["-j"]
    return "RETURN"


class Policy(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.state = self.root / "state.json"
        self.state.write_text(json.dumps({"v4": {"FORWARD": [["-A", "FORWARD", "-j", "DOCKER-USER"]],
                                                  "DOCKER-USER": [], "INPUT": [],
                                                  "OTHER": [["-A", "OTHER", "-j", "DROP"]]},
                                         "v6": {"FORWARD": [], "INPUT": []}}))
        for name in ("iptables", "ip6tables", "iptables-restore", "ip6tables-restore"):
            p = self.root / name
            p.write_text(MOCK)
            p.chmod(0o755)
        ip = self.root / "ip"
        ip.write_text('#!/bin/sh\nprintf "1: dummy inet 192.0.2.53/32 scope global dummy\\n"\n')
        ip.chmod(0o755)
        (self.root / "firewall.sh").write_text(SOURCE)
        self.rules = self.root / "egress.rules"
        self.rules.write_text("10.2.0.0/16 443 tcp\n")
        self.env = {"PATH": str(self.root) + ":/usr/bin:/bin", "STATE": str(self.state),
                    "SCRIPT_DIR": str(self.root), "PORTLOCK_DIR": str(self.root),
                    "EGRESS_RULES": str(self.rules)}

    def tearDown(self):
        self.tmp.cleanup()

    def run_shell(self, code, env=None):
        return subprocess.run(["/bin/sh"], input="set -eu\n" + VARIABLES + FUNCTIONS + "\n" + code,
                              env=env or self.env, capture_output=True, text=True, timeout=15)

    def shell(self, code, success=True):
        p = self.run_shell(code)
        self.assertEqual(p.returncode == 0, success, p.stderr)
        return p.stdout

    def no_ip6_restore_env(self):
        """PATH without any ip6tables-restore (the host tools are not reachable)."""
        bin_dir = self.root / "nov6"
        bin_dir.mkdir()
        for name in ("iptables", "ip6tables", "iptables-restore", "ip"):
            shutil.copy(self.root / name, bin_dir / name)
        for name in ("awk", "sha256sum", "cut", "tr", "grep", "sed", "cp", "mktemp", "rm", "mv",
                     "cat", "mkdir", "dirname", "basename", "head", "sort"):
            shutil.copy(shutil.which(name), bin_dir / name)
        # sysctl model: one file per key; a "ro" file makes writes silent no-ops.
        sysctl = bin_dir / "sysctl"
        sysctl.write_text(SYSCTL)
        sysctl.chmod(0o755)
        sdir = self.root / "sysctl"
        sdir.mkdir()
        for key in ("all", "ot-sandbox", "ot-offline"):
            (sdir / ("net.ipv6.conf.%s.disable_ipv6" % key)).write_text("0\n")
        return dict(self.env, PATH=str(bin_dir), SYSCTL_DIR=str(sdir))

    def test_canonical_cidr_and_never_range_overlap(self):
        good = ("10.0.0.0/8", "192.0.2.1/32", "192.168.0.0/16", "172.31.0.0/16")
        bad = ("999.1.1.1/32", "1.2.3.4/33", "1.2.3.4/00", "010.0.0.0/8",
               "1.2.3.4/24", "127.0.0.0/8", "100.64.0.0/9", "172.0.0.0/8",
               "0.0.0.0/0", "169.254.1.1/32", "172.30.1.2/32", "1.2.3.4/32/1",
               "0.0.0.0/8", "0.1.2.3/32", "192.0.0.0/24", "192.0.0.9/32",
               "198.18.0.0/15", "198.19.1.1/32", "224.0.0.0/4", "239.1.1.1/32",
               "240.0.0.0/4", "255.255.255.255/32", "128.0.0.0/1")
        code = "\n".join("policy_destination_ok " + shlex.quote(x) for x in good)
        code += "\n" + "\n".join("! policy_destination_ok " + shlex.quote(x) for x in bad)
        self.shell(code)

    def test_invalid_policy_lines_cannot_open_denied_ranges(self):
        self.rules.write_text("0.0.0.0/0 any tcp\n172.0.0.0/8 80 tcp\n"
                              "10.1.2.3/24 80 tcp\n10.2.0.0/16 443 tcp extra\n"
                              "192.168.1.0/24 70000 tcp\n10.2.0.0/16 443 tcp")
        text = self.shell("render_ipv4")
        self.assertEqual(verdict(text, dst="10.2.1.1"), "RETURN")
        for dst in ("10.1.2.3", "192.168.1.2", "127.0.0.1", "172.30.1.150", "100.64.1.1"):
            self.assertEqual(verdict(text, dst=dst), "DROP", dst)

    def test_special_use_ranges_are_denied_and_cannot_be_allowed(self):
        self.rules.write_text("224.0.0.0/4 any tcp\n240.0.0.0/4 any tcp\n"
                              "198.18.0.0/16 any tcp\n192.0.0.0/24 any tcp\n"
                              "0.0.0.0/8 any tcp\n10.2.0.0/16 443 tcp")
        text = self.shell("render_ipv4")
        for dst in ("0.1.2.3", "192.0.0.5", "198.19.1.1", "224.0.0.251",
                    "239.1.1.1", "240.0.0.1", "255.255.255.255"):
            self.assertEqual(verdict(text, dst=dst), "DROP", dst)
        # Neighbouring public addresses stay reachable.
        for dst in ("192.0.1.1", "198.17.255.255", "198.20.0.1", "223.255.255.255"):
            self.assertEqual(verdict(text, dst=dst), "RETURN", dst)
        self.assertEqual(verdict(text, dst="10.2.1.1"), "RETURN")

    def test_forwarder_can_only_reach_upstream_dns_even_with_admin_allow(self):
        self.rules.write_text("10.2.0.0/16 any tcp\n")
        text = self.shell("render_ipv4")
        for proto in ("udp", "tcp"):
            self.assertEqual(verdict(text, src="172.30.0.3", dst="192.0.2.53",
                                     proto=proto, dport="53"), "RETURN")
        for dst, port in (("192.0.2.53", "443"), ("198.51.100.1", "53"), ("10.2.1.1", "80")):
            for state in ("NEW", "ESTABLISHED"):
                self.assertEqual(verdict(text, src="172.30.0.3", dst=dst,
                                         dport=port, state=state), "DROP")
        self.assertEqual(verdict(text, chain="TERMIPLUS-IN", src="172.30.0.3",
                                 dst="192.0.2.53", dport="443", state="ESTABLISHED"), "DROP")
        self.assertEqual(verdict(text, chain="TERMIPLUS-IN", src="172.30.0.3",
                                 dst="192.0.2.53", dport="53", proto="udp"), "RETURN")

    def test_static_denies_do_not_depend_on_gateway_or_offline_bridge(self):
        text = self.shell("mac=; forwarder_mac=; offline_gateway_mac=; render_ipv4")
        for dst in ("172.30.0.151", "192.168.1.1", "10.1.1.1", "169.254.169.254"):
            self.assertEqual(verdict(text, dst=dst), "DROP")
        self.assertEqual(verdict(text, src="172.30.0.2", dst="172.30.0.150", outgoing="ot-sandbox"), "DROP")
        self.assertEqual(verdict(text, incoming="ot-offline", src="172.30.1.150"), "DROP")
        self.assertEqual(verdict(text, chain="TERMIPLUS-IN", incoming="ot-offline", state="ESTABLISHED"), "DROP")
        self.assertEqual(verdict(text, src="172.30.0.3", dst="198.51.100.1"), "RETURN")
        self.assertEqual(verdict(text, dst="198.51.100.1"), "RETURN")

    def test_gateway_connections_and_terminal_dns_keep_working(self):
        text = self.shell("render_ipv4")
        self.assertEqual(verdict(text, src="172.30.0.2", dst="172.30.0.150",
                                 outgoing="ot-sandbox"), "ACCEPT")
        self.assertEqual(verdict(text, dst="172.30.0.2", state="ESTABLISHED",
                                 outgoing="ot-sandbox"), "ACCEPT")
        self.assertEqual(verdict(text, dst="172.30.0.2", outgoing="ot-sandbox"), "DROP")
        for proto in ("udp", "tcp"):
            self.assertEqual(verdict(text, dst="172.30.0.3", proto=proto,
                                     dport="53", outgoing="ot-sandbox"), "ACCEPT")
        self.assertEqual(verdict(text, incoming="ot-offline", outgoing="ot-offline",
                                 src="172.30.1.2", dst="172.30.1.150"), "ACCEPT")

    def test_foreign_source_address_is_dropped(self):
        text = self.shell("render_ipv4")
        for dst in ("192.168.1.5", "198.51.100.1", "172.30.0.150"):
            self.assertEqual(verdict(text, src="10.66.0.9", dst=dst), "DROP")
        # Traffic of other bridges is not our business.
        self.assertEqual(verdict(text, src="10.66.0.9", dst="198.51.100.1", incoming="docker0"), "RETURN")

    def test_docker_user_without_forward_jump_is_refused(self):
        # Docker with its nftables backend or "iptables": false: the chain
        # exists, for example from the boot guard, but nothing jumps to it.
        self.shell("apply_ip_policy; rules_current")
        for forward in ([], [["-A", "FORWARD", "-i", "docker0", "-j", "DOCKER-USER"]]):
            with self.subTest(forward=forward):
                s = json.loads(self.state.read_text())
                s["v4"]["FORWARD"] = forward
                self.state.write_text(json.dumps(s))
                self.shell("rules_current", success=False)
                p = self.run_shell("apply_ip_policy")
                self.assertNotEqual(p.returncode, 0)
                self.assertIn("FORWARD does not jump to DOCKER-USER", p.stderr)
                self.assertFalse((self.root / "policy.applied").exists())
                v4 = json.loads(self.state.read_text())["v4"]
                self.assertEqual(v4["FORWARD"][0], ["-A", "FORWARD", "-j", "TERMIPLUS-BOOT"])
                guard = "\n".join(" ".join(r) for r in v4["TERMIPLUS-BOOT"])
                for dst in ("192.168.1.5", "198.51.100.1"):
                    self.assertEqual(verdict(guard, chain="TERMIPLUS-BOOT", dst=dst), "DROP")

    def test_completed_policy_detects_missing_rule_input_changes_and_wrong_hook(self):
        self.shell("apply_ip_policy; rules_current")
        baseline = self.state.read_text()
        s = json.loads(baseline)
        s["v4"]["TERMIPLUS"] = [r for r in s["v4"]["TERMIPLUS"] if "192.168.0.0/16" not in r]
        self.state.write_text(json.dumps(s))
        self.shell("rules_current", success=False)
        self.state.write_text(baseline)
        self.shell("DNS_UPSTREAM=192.0.2.54; rules_current", success=False)
        self.rules.write_text("10.3.0.0/16 443 tcp\n")
        self.shell("rules_current", success=False)
        self.rules.write_text("10.2.0.0/16 443 tcp\n")
        s = json.loads(baseline)
        s["v4"]["DOCKER-USER"].insert(0, ["-A", "DOCKER-USER", "-j", "ACCEPT"])
        self.state.write_text(json.dumps(s))
        self.shell("rules_current", success=False)

    def test_service_pin_contents_and_renamed_script_are_checked(self):
        self.shell("apply_ip_policy; rules_current")
        self.shell("SERVICE_PINS=missing-pin; rules_current", success=False)
        (self.root / "installed-firewall").write_text(SOURCE)
        self.shell('SCRIPT_FILE=$SCRIPT_DIR/installed-firewall; apply_ip_policy; rules_current')
        with (self.root / "installed-firewall").open("a") as f:
            f.write("\n# changed installed script\n")
        self.shell('SCRIPT_FILE=$SCRIPT_DIR/installed-firewall; rules_current', success=False)

    def test_workspace_at_forwarder_address_gets_no_service_privileges(self):
        # Real service_owned checks Docker metadata, not merely the address.
        docker = self.root / "docker"
        docker.write_text("""#!/bin/sh
if [ "$1" = network ]; then echo 'workspace-id 02:00:00:00:00:03 172.30.0.3/24'
else echo 'dns-forwarder true'; fi
""")
        docker.chmod(0o755)
        text = self.shell("""
port_macs() { printf '%s\\n' 'veth-workspace 02:00:00:00:00:03 172.30.0.3'; }
""" + DISCOVERY + """
snapshot_services
[ -z "$forwarder_mac" ] && [ -z "$forwarder_port" ]
render_ipv4
""")
        for proto in ("udp", "tcp"):
            self.assertEqual(verdict(text, dst="172.30.0.3", dport="53", proto=proto,
                                     outgoing="ot-sandbox"), "DROP")
        self.assertEqual(verdict(text, src="172.30.0.3", dst="198.51.100.1"), "RETURN")
        self.assertNotIn("-s 172.30.0.3 -j DROP", text)
        self.assertNotIn("-d 172.30.0.3 -p udp --dport 53 -j ACCEPT", text)

    def test_workspace_at_gateway_address_gets_no_gateway_privileges(self):
        # The gateway pin and accept rules need the Compose service label too,
        # on both bridges. A workspace holding the address gets nothing.
        docker = self.root / "docker"
        docker.write_text("""#!/bin/sh
if [ "$1" = network ]; then
  case "$3" in
    ot-sandbox) echo 'workspace-id 02:00:00:00:00:02 172.30.0.2/24' ;;
    *) echo 'workspace-id2 02:00:00:00:01:02 172.30.1.2/24' ;;
  esac
else echo 'gateway true'; fi
""")
        docker.chmod(0o755)
        text = self.shell("""
port_macs() {
  if [ "$1" = ot-sandbox ]; then printf '%s\\n' 'veth-w 02:00:00:00:00:02 172.30.0.2'
  else printf '%s\\n' 'veth-o 02:00:00:00:01:02 172.30.1.2'; fi
}
""" + DISCOVERY + """
snapshot_services
[ -z "$mac" ] && [ -z "$port" ] && [ -z "$offline_gateway_mac" ] && [ -z "$offline_gateway_port" ]
render_ipv4
""")
        self.assertNotIn("-s 172.30.0.2 -d 172.30.0.0/24 -j ACCEPT", text)
        self.assertNotIn("-s 172.30.1.2", text)

    def test_absent_then_present_gateway_cannot_certify_unrendered_identity(self):
        # One observation supplies service pins, rendered rules and marker.
        # The next invocation observes the new gateway and must reapply.
        code = PORT_DISCOVERY + DISCOVERY + """
source_guard() { :; }
ip() {
  if [ "$2" = link ]; then
    echo '7: veth-new@if2: <UP> master ot-sandbox link-netnsid 5'
  fi
}
docker() {
  if [ "$1" = network ]; then
    n=0; [ ! -f "$PORTLOCK_DIR/discovery-count" ] || read -r n <"$PORTLOCK_DIR/discovery-count"
    # The ownership check of service_owned is not a port discovery: do not count it.
    case "$*" in *'$id'*) [ "$3" = ot-sandbox ] && [ "$n" -gt 1 ] && echo 'gateway 02:00:00:00:00:02 172.30.0.2/24'; return 0 ;; esac
    n=$((n+1)); echo "$n" >"$PORTLOCK_DIR/discovery-count"
    if [ "$3" = ot-sandbox ] && [ "$n" -gt 1 ]; then
      echo 'gateway 02:00:00:00:00:02 172.30.0.2/24'
    fi
  else case "$*" in *State.Pid*) echo 123 ;; *) echo 'gateway ' ;; esac; fi
}
lsns() { echo 5; }
snapshot_discovery
snapshot_services
[ -z "$mac" ]
apply_ip_policy
rules_current
render_ipv4
unset PORT_SNAPSHOT_READY
snapshot_discovery
snapshot_services
[ "$mac" = 02:00:00:00:00:02 ]
! rules_current
"""
        text = self.shell(code)
        self.assertNotIn("-s 172.30.0.2 -d 172.30.0.0/24 -j ACCEPT", text)
        # Exactly one network discovery per bridge per snapshot, regardless of
        # fingerprinting, rendering, rules_current or repeated service lookups.
        self.assertEqual((self.root / "discovery-count").read_text().strip(), "4")

    def test_restore_failure_keeps_complete_old_policy_and_retry_repairs(self):
        self.shell("apply_ip_policy")
        baseline = self.state.read_text()
        for fail in ("v4-test", "v6-test", "v4-commit", "v6-commit"):
            with self.subTest(fail=fail):
                s = json.loads(baseline)
                s["fail"] = fail
                self.state.write_text(json.dumps(s))
                self.rules.write_text("10.3.0.0/16 443 tcp\n")
                self.shell("apply_ip_policy", success=False)
                self.assertFalse((self.root / "policy.applied").exists())
                after = json.loads(self.state.read_text())
                text = "\n".join(" ".join(r) for r in after["v4"]["TERMIPLUS"])
                self.assertEqual(verdict(text), "DROP")
                self.assertEqual(after["v4"]["OTHER"], json.loads(baseline)["v4"]["OTHER"])
                if fail != "v6-commit":
                    self.assertEqual(after["v4"], json.loads(baseline)["v4"])
                after.pop("fail")
                self.state.write_text(json.dumps(after))
                self.shell("apply_ip_policy; rules_current")
                self.assertEqual(len(json.loads(self.state.read_text())["v4"]["DOCKER-USER"]), 1)


    def test_symlinked_egress_file_is_ignored_and_never_logged(self):
        secret = self.root / "secret"
        secret.write_text("TOKEN-sk-fake-1234 443 tcp extra\n10.2.0.0/16 443 tcp\n")
        self.rules.unlink()
        self.rules.symlink_to(secret)
        p = self.run_shell("apply_ip_policy; rules_current")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertNotIn("TOKEN-sk-fake", p.stderr + p.stdout)
        self.assertIn("symlink", p.stderr)
        text = "\n".join(" ".join(r) for r in json.loads(self.state.read_text())["v4"]["TERMIPLUS"])
        # A valid-looking target is not applied either: no admin exceptions.
        self.assertEqual(verdict(text, dst="10.2.1.1"), "DROP")
        # Direct rendering with the link refuses it as well.
        p = self.run_shell("render_ipv4")
        self.assertEqual(verdict(p.stdout, dst="10.2.1.1"), "DROP")
        self.assertNotIn("TOKEN-sk-fake", p.stderr)
        # Replacing the link with a real file is a policy change.
        self.rules.unlink()
        self.rules.write_text("10.2.0.0/16 443 tcp\n")
        self.shell("rules_current", success=False)

    def test_malformed_lines_are_reported_by_number_not_content(self):
        self.rules.write_text("# c\nTOKEN-sk-fake-1234 443 tcp\n10.2.0.0/16 TOKEN-port tcp\n"
                              "10.2.0.0/16 443 tcp junk-TOKEN\n")
        p = self.run_shell("render_ipv4")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertNotIn("TOKEN", p.stderr)
        for n in ("line 2", "line 3", "line 4"):
            self.assertIn(n, p.stderr)

    EBTABLES = r"""
ebtables() {
  case "$*" in
    *"-L TERMIPLUS-AS"*) cat "$EB" 2>/dev/null || true ;;
    *"-I TERMIPLUS-AS 1 "*) [ ! -e "$EB.ro" ] || return 1; shift 5; echo "$*" >>"$EB" ;;
  esac
}
"""

    def test_missing_ip6tables_restore_still_enforces_ipv4_and_drops_ipv6_frames(self):
        env = dict(self.no_ip6_restore_env(), EB=str(self.root / "eb"))
        key = str(self.root / "sysctl/net.ipv6.conf.%s.disable_ipv6")
        p = self.run_shell(self.EBTABLES + "apply_ip_policy; rules_current", env)
        self.assertEqual(p.returncode, 0, p.stderr)
        state = json.loads(self.state.read_text())
        text = "\n".join(" ".join(r) for r in state["v4"]["TERMIPLUS"])
        self.assertEqual(verdict(text, dst="192.168.1.5"), "DROP")
        self.assertEqual(len(state["v4"]["DOCKER-USER"]), 1)
        self.assertEqual(state["v6"], {"FORWARD": [], "INPUT": []})
        # The L2 drop is the real gate; it covers both bridges.
        drops = (self.root / "eb").read_text().splitlines()
        for br in ("ot-sandbox", "ot-offline"):
            self.assertIn("-p IPv6 --logical-in %s -j DROP" % br, drops)
            self.assertEqual(Path(key % br).read_text().strip(), "1")
        # Re-applying does not stack duplicates.
        self.run_shell(self.EBTABLES + "apply_ip_policy; rules_current", env)
        self.assertEqual((self.root / "eb").read_text().splitlines(), drops)
        # A missing drop for either bridge makes the completed policy stale.
        for keep in (drops[:1], drops[1:], []):
            (self.root / "eb").write_text("".join(x + "\n" for x in keep))
            p = self.run_shell(self.EBTABLES + "IPV6_FILTER=0; rules_current", env)
            self.assertNotEqual(p.returncode, 0)

    def test_missing_ip6tables_restore_refuses_when_ipv6_frames_cannot_be_dropped(self):
        env = dict(self.no_ip6_restore_env(), EB=str(self.root / "eb"))
        (self.root / "eb.ro").write_text("")
        p = self.run_shell(self.EBTABLES + "apply_ip_policy", env)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("refusing", p.stderr)
        self.assertFalse((self.root / "policy.applied").exists())
        # IPv4 enforcement is installed regardless; only the marker is withheld.
        state = json.loads(self.state.read_text())
        self.assertEqual(verdict("\n".join(" ".join(r) for r in state["v4"]["TERMIPLUS"]),
                                 dst="192.168.1.5"), "DROP")

    def test_link_swapped_in_during_copy_is_refused_not_followed(self):
        secret = self.root / "secret"
        secret.write_text("TOKEN-sk-fake-1234 443 tcp extra\n10.2.0.0/16 443 tcp\n")
        real = self.root / "egress.real"
        # Swap a link in, run the real cp, swap the file back before any re-check.
        code = f'''
cp() {{
  mv "{self.rules}" "{real}"; ln -s "{secret}" "{self.rules}"
  command cp "$@" || true
  rm "{self.rules}"; mv "{real}" "{self.rules}"
}}
apply_ip_policy
'''
        p = self.run_shell(code)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("symlink", p.stderr)
        self.assertNotIn("TOKEN-sk-fake", p.stderr + p.stdout)
        text = "\n".join(" ".join(r) for r in json.loads(self.state.read_text())["v4"]["TERMIPLUS"])
        self.assertEqual(verdict(text, dst="10.2.1.1"), "DROP")

    def test_host_address_change_invalidates_completed_policy(self):
        self.shell("apply_ip_policy; rules_current")
        (self.root / "ip").write_text(
            '#!/bin/sh\nprintf "1: dummy inet 192.0.2.99/32 scope global dummy\\n"\n')
        self.shell("rules_current", success=False)
        self.shell("apply_ip_policy; rules_current")
        text = "\n".join(" ".join(r) for r in json.loads(self.state.read_text())["v4"]["TERMIPLUS-IN"])
        self.assertNotIn("192.0.2.53", text)

    def test_if_needed_check_only_uses_helpers_defined_before_it(self):
        # --if-needed runs rules_current before the rest of the script is
        # parsed; a helper defined later is "command not found" there.
        branch = SOURCE.index('if [ "${1:-}" = --if-needed ]')
        for helper in ("upstreams() {", "upstream_ok() {", "host_upstreams() {",
                       "policy_fingerprint() {", "rules_current() {",
                       "boot_guard_present() {"):
            self.assertLess(SOURCE.index(helper), branch, helper)


class Forwarder(unittest.TestCase):
    """FORWARDER_IP: one checked value for Compose and for every firewall run."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        (self.root / "firewall.sh").write_text(SOURCE)
        # No mode may get past the address check: these stubs record it.
        for name in ("modprobe", "sysctl", "docker", "iptables", "ebtables"):
            p = self.root / name
            p.write_text('#!/bin/sh\necho "$0" >>"%s/called"\nexit 1\n' % self.root)
            p.chmod(0o755)

    def tearDown(self):
        self.tmp.cleanup()

    def run_script(self, *args, dotenv=None, **env):
        if dotenv is not None:
            (self.root / ".env").write_text(dotenv)
        return subprocess.run(["/bin/sh", str(self.root / "firewall.sh"), *args],
                              env={"PATH": str(self.root) + ":/usr/bin:/bin", **env},
                              capture_output=True, text=True, timeout=15)

    def address(self, **kw):
        p = self.run_script("--check-config", **kw)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertFalse((self.root / "called").exists(), "--check-config must change nothing")
        return p.stdout.split()[-1]

    def test_default_is_the_default_of_compose(self):
        text = (ROOT / "deploy/docker-compose.netpolicy.yml").read_text()
        uses = [part.split("}")[0] for part in text.split("${FORWARDER_IP")[1:]]
        self.assertEqual(uses, [":-" + self.address()] * 3)
        self.assertNotIn("172.30.0.3", text.replace("${FORWARDER_IP:-172.30.0.3}", ""))

    def test_address_comes_from_env_file_and_environment_wins(self):
        self.assertEqual(self.address(dotenv="FORWARDER_IP=172.30.0.9\n"), "172.30.0.9")
        self.assertEqual(self.address(dotenv="FORWARDER_IP='172.30.0.127'\n"), "172.30.0.127")
        self.assertEqual(self.address(dotenv="#FORWARDER_IP=172.30.0.9\nFORWARDER_IP=\n"), "172.30.0.3")
        self.assertEqual(self.address(dotenv="FORWARDER_IP=172.30.0.9\n", FORWARDER_IP="172.30.0.10"),
                         "172.30.0.10")

    def test_every_static_address_and_no_other_is_accepted(self):
        for host in range(256):
            p = self.run_script("--check-config", FORWARDER_IP="172.30.0.%d" % host)
            self.assertEqual(p.returncode == 0, 3 <= host <= 127, host)

    def test_unusable_address_stops_every_run_before_any_change(self):
        for value in ("172.30.0.2", "172.30.0.1", "172.30.0.128", "172.30.1.3", "10.0.0.3",
                      "172.30.0.03", "172.30.0.3/32", "172.30.0.3 172.30.0.4", "172.30.0.3\n",
                      "172.30.0.3#x", "forwarder"):
            for args in ((), ("--if-needed",), ("--watch-ports",), ("--lock-ports",)):
                with self.subTest(value=value, args=args):
                    p = self.run_script(*args, FORWARDER_IP=value)
                    self.assertEqual(p.returncode, 1)
                    self.assertIn("FORWARDER_IP must be", p.stderr)
                    self.assertFalse((self.root / "called").exists())


if __name__ == "__main__":
    unittest.main()
