"""Docker version gate of deploy/firewall.sh: offline networks need Engine 26.0 or newer.

Runs the real shell function against a stub docker. No Docker daemon needed.
"""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SOURCE = (ROOT / "deploy/firewall.sh").read_text()
GATE = SOURCE[SOURCE.index("DOCKER_MIN_MAJOR=26"):SOURCE.index("require_docker_for_offline \"$@\"\n")]


class DockerVersionGate(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.bin = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def run_gate(self, version, offline=True, version_fails=False, arg=""):
        docker = self.bin / "docker"
        # Python 3.11 (CI image) allows no backslash inside an f-string
        # expression, so build the two case bodies first.
        network = "exit 0" if offline else "exit 1"
        version_cmd = "exit 1" if version_fails else 'printf "%s\\n" "$STUB_VERSION"'
        docker.write_text(f"""#!/bin/sh
case "$1" in
  network) {network} ;;
  version) {version_cmd} ;;
esac
""")
        docker.chmod(0o755)
        env = {"PATH": f"{self.bin}:/usr/bin:/bin", "STUB_VERSION": version}
        code = "set -eu\nOFFLINE_BRIDGE=ot-offline\n" + GATE + f"require_docker_for_offline {arg}\necho passed\n"
        return subprocess.run(["/bin/sh", "-c", code], env=env, capture_output=True, text=True, timeout=15)

    def test_boot_guard_mode_skips_the_check(self):
        # The boot guard runs before Docker; an old engine must not stop it.
        p = self.run_gate("25.0.5", arg="--boot-guard")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("passed", p.stdout)

    def test_old_versions_are_refused(self):
        for v in ("25.0.5", "24.0.7", "20.10.24", "1.13.1", "9.9.9"):
            p = self.run_gate(v)
            self.assertNotEqual(p.returncode, 0, v)
            self.assertIn("26.0 or newer", p.stderr)
            self.assertNotIn("passed", p.stdout)

    def test_26_and_newer_are_accepted(self):
        for v in ("26.0.0", "26.1.3", "27.3.1", "28.0.0-rc.1", "29.0.0+azure", "100.0.0"):
            p = self.run_gate(v)
            self.assertEqual(p.returncode, 0, f"{v}: {p.stderr}")
            self.assertIn("passed", p.stdout)

    def test_unparsable_version_is_refused(self):
        for v in ("", "unknown", "v26.0.0", "26", "abc.def", "-1.0.0", "26,0"):
            p = self.run_gate(v)
            self.assertNotEqual(p.returncode, 0, repr(v))
            self.assertNotIn("passed", p.stdout)

    def test_failing_version_query_is_refused(self):
        p = self.run_gate("27.0.0", version_fails=True)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("unknown", p.stderr)

    def test_no_offline_network_skips_the_gate(self):
        p = self.run_gate("20.10.0", offline=False)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("passed", p.stdout)

    def test_gate_runs_before_every_mode(self):
        self.assertLess(SOURCE.index("\nrequire_docker_for_offline \"$@\"\n"), SOURCE.index('= --lock-ports'))
        self.assertLess(SOURCE.index("\nrequire_docker_for_offline \"$@\"\n"), SOURCE.index('= --watch-ports'))
        self.assertLess(SOURCE.index("\nrequire_docker_for_offline \"$@\"\n"), SOURCE.index('= --if-needed'))


if __name__ == "__main__":
    unittest.main()
