"""Boot guard regressions: drops before Docker, idempotent, removed only after the full policy.

No Docker daemon or host networking access. iptables, ip6tables and their
restore tools are a stateful model that records every call in order.
"""
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SOURCE = (ROOT / "deploy/firewall.sh").read_text()
VALIDATION = SOURCE[SOURCE.index("policy_destination_ok() {"):SOURCE.index("# Bridge-netfilter")]
CURRENT = SOURCE[SOURCE.index("# Each forwarder upstream"):SOURCE.index('if [ "${1:-}" = --if-needed ]')]
RENDER = SOURCE[SOURCE.index("# Remove only our unconditional hooks"):SOURCE.index("\napply_ip_policy\n")]
# The real top-level sequence of a full apply: first port synchronization, policy
# commit, final port synchronization, then guard removal.
INITIAL = SOURCE[SOURCE.index("initial_lock_rc=0\n"):SOURCE.index("# Remove only our unconditional hooks")]
TAIL = SOURCE[SOURCE.index("\napply_ip_policy\n"):]
FUNCTIONS = VALIDATION + CURRENT + RENDER
VARIABLES = """
BRIDGE=ot-sandbox
OFFLINE_BRIDGE=ot-offline
SANDBOX=172.30.0.0/24
GATEWAY=172.30.0.2
FORWARDER=172.30.0.3
OFFLINE_GATEWAY=172.30.1.2
OFFLINE_SUBNET=172.30.1.0/24
DNS_UPSTREAM=
mac=02:00:00:00:00:02
forwarder_mac=
offline_gateway_mac=
port=veth-gateway
forwarder_port=
offline_gateway_port=
SCRIPT_FILE=$SCRIPT_DIR/firewall.sh
ebtables() { echo service-pins; }
port_macs() { :; }
source_pins_current() { return 0; }
eb_jump_exists() { return 0; }
ensure_gateway_antispoof() { :; }
# SYNC_RESULTS holds one exit code for each call of the port synchronization.
SYNC_RESULTS=${SYNC_RESULTS:-0}
sync_all() {
  iptables -w 10 -S INPUT >/dev/null # marks this call in the log
  sync_rc=${SYNC_RESULTS%% *}
  SYNC_RESULTS=${SYNC_RESULTS#* }
  return "$sync_rc"
}
"""

# Stateful iptables model. Every call is appended to $LOG as one JSON line
# with the DOCKER-USER/INPUT state seen at that moment.
MOCK = r'''#!/usr/bin/python3
import copy,json,os,sys
from pathlib import Path
p=Path(os.environ['STATE']);s=json.loads(p.read_text());a=sys.argv[1:]
name=Path(sys.argv[0]).name;family='v6' if name.startswith('ip6') else 'v4'
assert a[:2]==['-w','10'];a=a[2:]
def log(text=None):
 with open(os.environ['LOG'],'a') as f:
  f.write(json.dumps({'tool':name,'args':a,'stdin':text,'before':s[family]})+'\n')
if name.endswith('restore'):
 assert '--noflush' in a
 stage='test' if '--test' in a else 'commit'
 text=sys.stdin.read();assert text.startswith('*filter\n') and text.endswith('COMMIT\n')
 log(text)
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
 sys.exit(0)
log()
op,chain,rest=a[0],a[1],a[2:]
t=s[family]
if op=='-S':
 if chain not in t:sys.exit(1)
 print('-N '+chain)
 for r in t[chain]:print(' '.join(r))
elif op=='-N':
 if chain in t:sys.exit(1)
 t[chain]=[]
elif op=='-C':
 sys.exit(0 if chain in t and ['-A',chain]+rest in t[chain] else 1)
elif op=='-D':
 if chain not in t or ['-A',chain]+rest not in t[chain]:sys.exit(1)
 t[chain].remove(['-A',chain]+rest)
elif op=='-F':
 if chain not in t:sys.exit(1)
 t[chain]=[]
elif op=='-X':
 if chain not in t or t[chain] or any(r[-1]==chain for c in t.values() for r in c):sys.exit(1)
 del t[chain]
else:raise AssertionError(a)
p.write_text(json.dumps(s))
'''


def boot_hooks(chains):
    return {hook: [r for r in chains.get(hook, []) if r[-1] == "TERMIPLUS-BOOT"]
            for hook in ("FORWARD", "DOCKER-USER", "INPUT")}


class BootGuard(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.state = self.root / "state.json"
        self.log = self.root / "calls.jsonl"
        # A fresh boot: no Docker chains yet.
        self.state.write_text(json.dumps({"v4": {"FORWARD": [], "INPUT": []},
                                         "v6": {"FORWARD": [], "INPUT": []}}))
        for name in ("iptables", "ip6tables", "iptables-restore", "ip6tables-restore"):
            p = self.root / name
            p.write_text(MOCK)
            p.chmod(0o755)
        stubs = {
            "docker": "echo docker >>\"$LOG.forbidden\"; exit 1",
            "ebtables": "echo ebtables >>\"$LOG.forbidden\"; exit 1",
            "modprobe": "exit 0",
            "sysctl": '[ -e "$SYSCTL_FAIL" ] && exit 1; [ "$1" = -n ] && echo 1; exit 0',
            "ip": 'exit 0',
        }
        for name, body in stubs.items():
            p = self.root / name
            p.write_text("#!/bin/sh\n" + body + "\n")
            p.chmod(0o755)
        script = SOURCE.replace("PORTLOCK_DIR=/run/termiplus-portlock",
                                "PORTLOCK_DIR=" + str(self.root / "run"))
        self.assertNotEqual(script, SOURCE)
        self.script = self.root / "firewall.sh"
        self.script.write_text(script)
        self.script.chmod(0o755)
        self.env = {"PATH": str(self.root) + ":/usr/bin:/bin", "STATE": str(self.state),
                    "LOG": str(self.log), "SCRIPT_DIR": str(self.root),
                    "PORTLOCK_DIR": str(self.root), "EGRESS_RULES": str(self.root / "none"),
                    "SYSCTL_FAIL": str(self.root / "sysctl-fail")}

    def tearDown(self):
        self.tmp.cleanup()

    def boot_guard(self):
        return subprocess.run(["/bin/sh", str(self.script), "--boot-guard"], env=self.env,
                              capture_output=True, text=True, timeout=15)

    def shell(self, code, success=True):
        p = subprocess.run(["/bin/sh"], input="set -eu\n" + VARIABLES + FUNCTIONS + "\n" + code,
                           env=self.env, capture_output=True, text=True, timeout=15)
        self.assertEqual(p.returncode == 0, success, p.stderr)
        return p

    def docker_started(self):
        # The guard is there before Docker; Docker then adds its jump.
        s = self.current()
        s["v4"].setdefault("DOCKER-USER", [])
        s["v4"]["FORWARD"].append(["-A", "FORWARD", "-j", "DOCKER-USER"])
        self.state.write_text(json.dumps(s))

    def current(self):
        return json.loads(self.state.read_text())

    def calls(self):
        return [json.loads(x) for x in self.log.read_text().splitlines()]

    def assert_guard(self, state, first=True):
        v4 = state["v4"]["TERMIPLUS-BOOT"]
        for net in ("172.30.0.0/24", "172.30.1.0/24"):
            self.assertIn(["-A", "TERMIPLUS-BOOT", "-s", net, "-j", "DROP"], v4)
        for family in ("v4", "v6"):
            for br in ("ot-sandbox", "ot-offline"):
                self.assertIn(["-A", "TERMIPLUS-BOOT", "-i", br, "-j", "DROP"],
                              state[family]["TERMIPLUS-BOOT"])
            self.assertTrue(all(r[-1] == "DROP" for r in state[family]["TERMIPLUS-BOOT"]))
            for hook in ("FORWARD", "DOCKER-USER", "INPUT"):
                jump = ["-A", hook, "-j", "TERMIPLUS-BOOT"]
                if first:
                    self.assertEqual(state[family][hook][0], jump, (family, hook))
                else:
                    self.assertEqual(state[family][hook].count(jump), 1, (family, hook))

    def test_boot_guard_drops_both_subnets_without_docker(self):
        p = self.boot_guard()
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assert_guard(self.current())
        self.assertFalse(Path(str(self.log) + ".forbidden").exists(),
                         "the boot guard must not call docker or ebtables")

    def test_boot_guard_installs_even_without_bridge_netfilter(self):
        (self.root / "sysctl-fail").write_text("")
        p = self.boot_guard()
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("bridge netfilter", p.stderr)
        self.assert_guard(self.current())

    def test_second_run_adds_nothing(self):
        self.assertEqual(self.boot_guard().returncode, 0)
        first = self.current()
        p = self.boot_guard()
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(self.current(), first)
        for family in ("v4", "v6"):
            for hook, rules in boot_hooks(first[family]).items():
                self.assertEqual(len(rules), 1, (family, hook))

    def test_boot_guard_stays_first_in_existing_docker_user(self):
        s = self.current()
        s["v4"]["DOCKER-USER"] = [["-A", "DOCKER-USER", "-j", "RETURN"]]
        self.state.write_text(json.dumps(s))
        self.assertEqual(self.boot_guard().returncode, 0)
        self.assertEqual(self.current()["v4"]["DOCKER-USER"],
                         [["-A", "DOCKER-USER", "-j", "TERMIPLUS-BOOT"],
                          ["-A", "DOCKER-USER", "-j", "RETURN"]])

    def test_full_apply_removes_guard_only_after_termiplus_rules_exist(self):
        self.assertEqual(self.boot_guard().returncode, 0)
        self.docker_started()
        self.log.unlink()
        self.shell(TAIL)
        state = self.current()
        for family in ("v4", "v6"):
            self.assertNotIn("TERMIPLUS-BOOT", state[family])
            self.assertEqual(boot_hooks(state[family]),
                             {"FORWARD": [], "DOCKER-USER": [], "INPUT": []})
        self.assertEqual(state["v4"]["DOCKER-USER"][0], ["-A", "DOCKER-USER", "-j", "TERMIPLUS"])
        self.assertEqual(state["v4"]["INPUT"][0], ["-A", "INPUT", "-j", "TERMIPLUS-IN"])
        calls = self.calls()
        removals = [i for i, c in enumerate(calls)
                    if c["args"][:1] == ["-D"] and c["args"][-1] == "TERMIPLUS-BOOT"]
        self.assertEqual(len(removals), 6)  # three hooks, two families
        commits = {}
        for i, c in enumerate(calls):
            if c["tool"].endswith("restore") and "--test" not in c["args"]:
                commits.setdefault(c["tool"], i)
        self.assertLess(commits["iptables-restore"], removals[0])
        self.assertLess(commits["ip6tables-restore"], removals[0])
        # At every removal the full policy hooks were already installed.
        expect = {"v4": (("DOCKER-USER", "TERMIPLUS"), ("INPUT", "TERMIPLUS-IN")),
                  "v6": (("FORWARD", "TERMIPLUS6"), ("INPUT", "TERMIPLUS6-IN"))}
        for i in removals:
            family = "v6" if calls[i]["tool"].startswith("ip6") else "v4"
            for hook, chain in expect[family]:
                self.assertIn(["-A", hook, "-j", chain], calls[i]["before"][hook], (i, hook))
            self.assertTrue(calls[i]["before"]["TERMIPLUS"] if family == "v4"
                            else calls[i]["before"]["TERMIPLUS6"])

    def test_full_apply_without_docker_jump_keeps_the_guard(self):
        self.assertEqual(self.boot_guard().returncode, 0)
        self.shell(TAIL, success=False)
        self.assert_guard(self.current())
        self.assertNotIn("TERMIPLUS", self.current()["v4"])

    def test_failing_full_apply_keeps_the_guard(self):
        self.assertEqual(self.boot_guard().returncode, 0)
        self.docker_started()
        guarded = self.current()
        for fail in ("v4-test", "v6-test", "v4-commit", "v6-commit"):
            with self.subTest(fail=fail):
                s = json.loads(json.dumps(guarded))
                s["fail"] = fail
                self.state.write_text(json.dumps(s))
                self.shell(TAIL, success=False)
                after = self.current()
                after.pop("fail")
                # After a v6 failure the IPv4 policy is already committed and
                # first; the guard still drops behind it (both apply).
                self.assert_guard(after, first=fail != "v6-commit")
                self.assertFalse((self.root / "policy.applied").exists())

    def test_guard_goes_only_after_safe_port_synchronization(self):
        self.assertEqual(self.boot_guard().returncode, 0)
        self.docker_started()
        guarded = self.current()
        # (first, final) exit code: 0 = done, 2 = a port without a container
        # stays locked, 1 = the ports cannot be locked.
        for first, final, removed in ((0, 0, True), (2, 2, True), (0, 2, True),
                                      (1, 0, False), (0, 1, False), (2, 1, False), (0, 3, False)):
            with self.subTest(first=first, final=final):
                self.state.write_text(json.dumps(guarded))
                self.env["SYNC_RESULTS"] = "%d %d" % (first, final)
                self.shell(INITIAL + TAIL, success=removed)
                state = self.current()
                if removed:
                    for family in ("v4", "v6"):
                        self.assertNotIn("TERMIPLUS-BOOT", state[family])
                else:
                    # After the commit the full rules are first, the guard is behind them.
                    self.assert_guard(state, first=first == 1)
                    self.assertEqual("TERMIPLUS" in state["v4"], first != 1)

    def test_final_synchronization_runs_before_the_first_removal(self):
        self.assertEqual(self.boot_guard().returncode, 0)
        self.docker_started()
        self.log.unlink()
        self.shell(TAIL)
        calls = self.calls()
        removal = [i for i, c in enumerate(calls) if c["args"][:1] == ["-D"]][0]
        commit = max(i for i, c in enumerate(calls)
                     if c["tool"].endswith("restore") and "--test" not in c["args"])
        # Between the commit and the removal, only the stub lists INPUT.
        self.assertIn(["-S", "INPUT"], [c["args"] for c in calls[commit:removal]])

    def test_boot_guard_ignores_a_wrong_forwarder_address(self):
        self.env["FORWARDER_IP"] = "172.30.0.2"
        self.assertEqual(self.boot_guard().returncode, 0)
        self.assert_guard(self.current())

    def test_leftover_guard_makes_policy_stale(self):
        self.docker_started()
        self.shell("apply_ip_policy; rules_current")
        self.assertEqual(self.boot_guard().returncode, 0)
        self.shell("rules_current", success=False)
        self.shell(TAIL + "\nrules_current")
        self.assertNotIn("TERMIPLUS-BOOT", self.current()["v4"])

    def test_boot_guard_without_ip6tables_covers_ipv4(self):
        (self.root / "ip6tables-restore").unlink()
        p = self.boot_guard()
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("IPv4 only", p.stderr)
        state = self.current()
        self.assertIn("TERMIPLUS-BOOT", state["v4"])
        self.assertNotIn("TERMIPLUS-BOOT", state["v6"])

    def test_iptables_failure_fails_the_unit(self):
        s = self.current()
        s["fail"] = "v4-commit"
        self.state.write_text(json.dumps(s))
        p = self.boot_guard()
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("cannot install the boot guard", p.stderr)


if __name__ == "__main__":
    unittest.main()
