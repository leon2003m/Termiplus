#!/usr/bin/env python3
"""image/desktop/patch_desktop_size.py: exactly one upstream line, safe values."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[2] / "image/desktop/patch_desktop_size.py"
UPSTREAM = "import os\n\nWIDTH, HEIGHT = 1280, 800\n"


class PatchTest(unittest.TestCase):
    def patch(self, source):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        router = Path(directory.name) / "router.py"
        router.write_text(source)
        run = subprocess.run([sys.executable, "-I", "-B", str(SCRIPT), str(router)],
                             capture_output=True, text=True)
        return run.returncode, router

    def size(self, router, value):
        env = {} if value is None else {"OPEN_TERMINAL_DESKTOP_SIZE": value}
        scope = {}
        old = dict(os.environ)
        os.environ.clear()
        os.environ.update(env)
        try:
            exec(router.read_text(), scope)
        finally:
            os.environ.clear()
            os.environ.update(old)
        return scope["WIDTH"], scope["HEIGHT"]

    def test_values(self):
        code, router = self.patch(UPSTREAM)
        self.assertEqual(code, 0)
        for value, want in (("1920x1080", (1920, 1080)), ("1024x720", (1024, 720)),
                            ("2560x1600", (2560, 1600))):
            self.assertEqual(self.size(router, value), want)
        for value in (None, "", "1920", "800x600", "2561x1600", "2560x1601",
                      "1920x1080\n", "01920x1080", "x", "99999x99999",
                      "1025x720", "1024x721", "1919x1081"):
            self.assertEqual(self.size(router, value), (1280, 800), value)

    def test_build_fails_without_exactly_one_line(self):
        for source in ("import os\n", UPSTREAM + "WIDTH, HEIGHT = 1280, 800\n",
                       "import os\nWIDTH, HEIGHT = 1920, 1080\n",
                       "WIDTH, HEIGHT = 1280, 800\n"):
            code, router = self.patch(source)
            self.assertNotEqual(code, 0, source)
            self.assertEqual(router.read_text(), source)

    def test_second_run_fails(self):
        code, router = self.patch(UPSTREAM)
        self.assertEqual(code, 0)
        run = subprocess.run([sys.executable, "-I", "-B", str(SCRIPT), str(router)],
                             capture_output=True)
        self.assertNotEqual(run.returncode, 0)


if __name__ == "__main__":
    unittest.main()
