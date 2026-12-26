"""Runs both home downloads that README.md documents against a stub gateway.

A failed download must never touch an existing good backup (review item A37).
"""
import http.server
import io
import os
import re
import subprocess
import tarfile
import tempfile
import textwrap
import threading
import unittest
from pathlib import Path

README = Path(__file__).resolve().parents[2] / "README.md"


def documented():
    """The shell text of each download, by section."""
    text = README.read_text()
    section = text.split("\n### Back up, restore and delete homes", 1)[1]
    block = re.search(r"```sh\n(.*?)```", section, re.S).group(1)
    step = text.split("\n#### Homes from before the quota", 1)[1].split("\n4. ", 1)[1].split("\n5. ", 1)[0]
    return {
        "backup": block.split("# put it back", 1)[0],
        "quota migration": textwrap.dedent(re.search(r" *```sh\n(.*?) *```", step, re.S).group(1)),
    }


def archive():
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as t:
        info = tarfile.TarInfo("user/new.txt")
        info.size = 200000
        t.addfile(info, io.BytesIO(b"x" * info.size))
    return buf.getvalue()


GOOD = archive()


class Stub(http.server.BaseHTTPRequestHandler):
    def reply(self, code, body, headers=(), length=None):
        self.send_response(code)
        for k, v in headers:
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(body) if length is None else length))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        self.server.seen.append((self.path, self.headers.get("X-Admin-Key"), self.headers.get("X-User-Id")))
        mode = self.server.mode
        if self.path == "/elsewhere" or mode == "valid":
            self.reply(200, GOOD)
        elif mode == "404":
            self.reply(404, b"no such home\n")
        elif mode == "redirect":
            self.reply(302, GOOD, [("Location", "/elsewhere")])
        elif mode == "not a tar":
            self.reply(200, b"<html>sign in</html>" * 100)
        elif mode == "empty":
            self.reply(200, b"")
        elif mode == "cut in a member":
            self.reply(200, GOOD[:100000], length=len(GOOD))
            self.close_connection = True
        elif mode == "cut at the end blocks":  # tar -tf alone accepts this one
            self.reply(200, GOOD[:512 + 200192], length=len(GOOD))
            self.close_connection = True

    def log_message(self, *_):
        pass


class Download(unittest.TestCase):
    def setUp(self):
        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Stub)
        self.srv.seen = []
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.addCleanup(self.srv.server_close)
        self.addCleanup(self.srv.shutdown)

    def run_documented(self, block, mode):
        self.srv.mode = mode
        text = documented()[block]
        self.assertIn("http://gateway:8080/admin/homes/default/archive", text)
        text = text.replace("http://gateway:8080", "http://127.0.0.1:%d" % self.srv.server_port).replace("<id>", "u-1")
        env = {"PATH": os.environ["PATH"], "HOME": self.dir.name, "ADMIN_API_KEY": "admin-key-for-the-stub"}
        return subprocess.run(["bash", "-c", text], cwd=self.dir.name, env=env, capture_output=True, text=True, timeout=60)

    def test_failures_keep_the_old_backup(self):
        old = Path(self.dir.name, "home.tar")
        for block in documented():
            for mode in ("404", "redirect", "not a tar", "empty", "cut in a member", "cut at the end blocks"):
                with self.subTest(block=block, answer=mode):
                    old.write_bytes(b"the good old backup")
                    p = self.run_documented(block, mode)
                    self.assertNotEqual(p.returncode, 0, p.stdout + p.stderr)
                    self.assertNotIn("export ok", p.stdout)
                    self.assertEqual(old.read_bytes(), b"the good old backup")
                    self.assertEqual(os.listdir(self.dir.name), ["home.tar"])

    def test_valid_archive_replaces_it(self):
        old = Path(self.dir.name, "home.tar")
        listing = Path(self.dir.name, "home.list")
        for block in documented():
            with self.subTest(block=block):
                old.write_bytes(b"the good old backup")
                self.srv.seen.clear()
                p = self.run_documented(block, "valid")
                self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
                self.assertEqual(old.read_bytes(), GOOD)
                self.assertFalse(Path(self.dir.name, "home.tar.part").exists())
                self.assertEqual(self.srv.seen, [("/admin/homes/default/archive", "admin-key-for-the-stub", "u-1")])
                if block == "quota migration":
                    self.assertEqual(p.stdout, "export ok\n")
                    self.assertEqual(listing.read_text(), "user/new.txt\n")
                else:
                    self.assertFalse(listing.exists())


if __name__ == "__main__":
    unittest.main()
