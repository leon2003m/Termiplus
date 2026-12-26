#!/usr/bin/env python3
"""Checks that a failed test, scan or image build blocks a release.

Reads the workflows as text (no YAML library), runs the piped test steps with a
failing stub and runs the Makefile with stub tools. Needs bash and make.
"""
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
GITHUB = ROOT / ".github/workflows"


def jobs(path):
    """{job: text of the job} of a workflow."""
    text = path.read_text().split("\njobs:\n", 1)[1]
    parts = re.split(r"^  ([\w-]+):\n", text, flags=re.M)
    return dict(zip(parts[1::2], parts[2::2]))


def needs(job):
    m = re.search(r"^    needs: (.+)$", job, re.M)
    return set(re.findall(r"[\w-]+", m.group(1))) if m else set()


def step(path, name):
    """(shell, command) of a named step with a one-line run."""
    text = path.read_text().split(f"- name: {name}\n", 1)[1].split("\n      - ", 1)[0]
    shell = re.search(r"^        shell: (\w+)$", text, re.M)
    return shell and shell.group(1), re.search(r"^        run: (.+)$", text, re.M).group(1)


def script(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)


class PipedTests(unittest.TestCase):
    def run_step(self, workflow, name, harness, code):
        shell, command = step(GITHUB / workflow, name)
        # The two ways in which the runner starts a step.
        bash = ["bash", "--noprofile", "--norc", "-eo", "pipefail"] if shell == "bash" else ["bash", "-e"]
        with tempfile.TemporaryDirectory() as d:
            script(Path(d, harness), f"#!/bin/sh\necho ran\nexit {code}\n")
            script(Path(d, "bin/sudo"), '#!/bin/sh\nexec env "$@"\n')
            env = dict(os.environ, PATH=f"{d}/bin:{os.environ['PATH']}")
            p = subprocess.run([*bash, "-c", command], cwd=d, env=env, capture_output=True, text=True)
        self.assertIn("ran", p.stdout)
        return p.returncode

    def test_exit_status_passes_tee(self):
        for case in (("integration.yml", "End-to-end tests under gVisor", "test/integration/run.sh"),
                     ("alpha-e2e.yml", "End-to-end test of the full stack", "test/integration/alpha-e2e.sh")):
            with self.subTest(case[0]):
                self.assertEqual(self.run_step(*case, 0), 0)
                self.assertNotEqual(self.run_step(*case, 1), 0)


class SharedInventory(unittest.TestCase):
    # One command of each suite of "make check" besides "make lint".
    SUITES = {
        "test": "go test",
        "test-plugin": "test_update_tool.py",
        "test-firewall": "test_policy.py",
        "test-image": "test_workspace_packages.sh",
        "test-deploy": "test_setup_alpha.sh",
        "test-nightly": "test_nightly.sh",
    }

    def test_both_ci_workflows_run_the_make_targets(self):
        for path in (GITHUB / "ci.yml", ROOT / ".forgejo/workflows/ci.yml"):
            with self.subTest(str(path.relative_to(ROOT))):
                self.assertRegex(jobs(path)["lint"], r"(?m)\bmake lint$")
                self.assertRegex(jobs(path)["test"], r"(?m)\bmake test-all\b")

    def test_check_is_lint_and_test_all(self):
        makefile = (ROOT / "Makefile").read_text()
        self.assertRegex(makefile, r"(?m)^check: lint test-all ")
        suites = re.search(r"(?m)^test-all: ([\w -]+) ##", makefile).group(1).split()
        self.assertEqual(sorted(suites), sorted(self.SUITES))

    def test_each_suite_can_fail_the_run(self):
        makefile = (ROOT / "Makefile").read_text()
        stub = '#!/bin/sh\ncase "$(basename "$0") $*" in *"$FAIL"*) exit 1 ;; esac\n'
        with tempfile.TemporaryDirectory() as d:
            Path(d, "Makefile").write_text(makefile)
            for name in ("go", "python3", "git"):
                script(Path(d, "bin", name), stub)
            for name in set(re.findall(r"^\t(test/[\w/.-]+\.sh)$", makefile, re.M)):
                script(Path(d, name), stub)

            def run(fail):
                env = dict(os.environ, PATH=f"{d}/bin:{os.environ['PATH']}", FAIL=fail)
                env.pop("MAKEFLAGS", None)
                return subprocess.run(["make", "test-all"], cwd=d, env=env, capture_output=True).returncode

            self.assertEqual(run("no such suite"), 0)
            for suite, command in self.SUITES.items():
                with self.subTest(suite):
                    self.assertNotEqual(run(command), 0)


class ReleaseGates(unittest.TestCase):
    def setUp(self):
        self.jobs = jobs(GITHUB / "release.yml")

    def before(self, job):
        """All jobs that must succeed before this one."""
        out = set()
        todo = needs(self.jobs[job])
        while todo:
            j = todo.pop()
            if j not in out:
                out.add(j)
                todo |= needs(self.jobs[j])
        return out

    def test_the_tagged_commit_is_tested_before_the_approval(self):
        for job, workflow in (("ci", "ci.yml"), ("integration", "integration.yml"), ("e2e", "alpha-e2e.yml")):
            with self.subTest(job):
                self.assertIn(f"uses: ./.github/workflows/{workflow}\n", self.jobs[job])
                self.assertRegex((GITHUB / workflow).read_text(), r"(?m)^  workflow_call:")
                self.assertIn(job, needs(self.jobs["approve"]))
        self.assertIn("verify", needs(self.jobs["approve"]))

    def test_nothing_is_published_without_the_approval(self):
        self.assertRegex(self.jobs["approve"], r"(?m)^    environment: release$")
        writers = {j for j, text in self.jobs.items() if re.search(r": write\b", text)}
        self.assertEqual(writers, {"images", "desktop", "github-release"})
        for job in writers:
            self.assertIn("approve", self.before(job), job)
        for job, text in self.jobs.items():  # these would run after a failed gate
            self.assertNotRegex(text, r"(?m)^    if:|always\(\)|continue-on-error", job)

    def test_the_notes_are_checked_first(self):
        self.assertIn('.github/scripts/release-notes.sh "$GITHUB_REF_NAME"', self.jobs["verify"])

    def test_images_are_pushed_without_a_tag(self):
        for job in ("images", "desktop"):
            build = self.jobs[job].split("uses: docker/build-push-action@", 1)[1].split("\n      - ", 1)[0]
            with self.subTest(job):
                self.assertRegex(build, r"(?m)^          outputs: type=image,.*push-by-digest=true,.*push=true$")
                self.assertNotRegex(build, r"(?m)^          (tags|push):")

    def test_scan_comes_before_the_signature(self):
        for job in ("images", "desktop"):
            text = self.jobs[job]
            scan = text.index(".github/scripts/scan-image.sh")
            for later in ("actions/attest-build-provenance@", "cosign sign", "actions/upload-artifact@"):
                self.assertLess(scan, text.index(later), (job, later))

    def test_release_tags_come_last(self):
        promote = ".github/scripts/promote-images.sh"
        self.assertEqual([j for j, text in self.jobs.items() if promote in text], ["github-release"])
        self.assertLessEqual({"verify", "ci", "integration", "e2e", "approve", "images", "desktop"},
                             self.before("github-release"))
        text = self.jobs["github-release"]
        order = [text.index(x) for x in ("compose-images.sh", "release-notes.sh", promote, "gh release create")]
        self.assertEqual(order, sorted(order))


if __name__ == "__main__":
    unittest.main()
