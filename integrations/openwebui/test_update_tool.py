"""Tests for update_tool.py. A stub "docker" runs the container part locally
against a small stand-in for the Open WebUI modules that the script uses."""

import json
import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "update_tool.py")

DOCKER = r'''#!/bin/sh
# docker exec -i -w DIR CONTAINER sh -c SCRIPT ARG
[ "$1" = exec ] && [ "$5" = owui-test ] || { echo "no such container: $5" >&2; exit 1; }
shift 5
cd "$STUB" && exec "$@"
'''

STUB_TOOLS = '''
import json, os
DB = os.path.join(os.environ["STUB"], "db.json")
class Meta(dict):
    def model_dump(self): return dict(self)
class Tool:
    def __init__(self, d): self.__dict__.update(d); self.meta = Meta(d["meta"])
def load(): return json.load(open(DB))
class T:
    async def get_tools(self): return [Tool(d) for d in load()]
    async def get_tool_by_id(self, i): return next((Tool(d) for d in load() if d["id"] == i), None)
    async def _lock_tool(self, session, i):
        if os.path.exists(os.path.join(os.environ["STUB"], "race")):
            key, value = json.load(open(os.path.join(os.environ["STUB"], "race")))
            rows = load(); rows[0][key] = value; json.dump(rows, open(DB, "w"))
        return await self.get_tool_by_id(i)
    async def update_tool_by_id(self, i, updated, db=None, user_id=None, module=None):
        assert db is not None
        rows = load()
        for d in rows:
            if d["id"] == i:
                updated.pop("commit_message", None); d.update(updated)
        json.dump(rows, open(DB, "w"))
Tools = T()
'''


def source(version, need="0.14.0", body="x = 1"):
    return f'"""\ntitle: t\nversion: {version}\nrequired_open_webui_version: {need}\n"""\n{body}\n'


class UpdateTool(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = tmp.name
        self.write("docker", DOCKER)
        os.chmod(self.path("docker"), stat.S_IRWXU)
        self.write("open_webui/__init__.py", "")
        self.write("open_webui/env.py", textwrap.dedent('''
            import os
            VERSION = "0.14.3"
            assert os.environ["ENABLE_DB_MIGRATIONS"] == "False"
            assert os.listdir(os.environ["STATIC_DIR"]) == []
        '''))
        self.write("open_webui/internal/__init__.py", "")
        self.write("open_webui/internal/db.py", textwrap.dedent('''
            from contextlib import asynccontextmanager
            class S:
                async def rollback(self): pass
            @asynccontextmanager
            async def get_async_db_context(db=None): yield S()
        '''))
        self.write("open_webui/models/__init__.py", "")
        self.write("open_webui/models/tools.py", STUB_TOOLS)
        self.write("open_webui/utils/__init__.py", "")
        self.write("open_webui/utils/plugin.py", textwrap.dedent('''
            async def load_tool_module_by_id(i, content=None):
                exec(compile(content, "tool", "exec"), {})
                return object(), {"version": "loaded"}, None
        '''))
        self.write("open_webui/utils/tools.py", "def get_tool_specs(m): return [{'name': 'new'}]")

    def path(self, name):
        return os.path.join(self.dir, name)

    def write(self, name, text):
        os.makedirs(os.path.dirname(self.path(name)), exist_ok=True)
        with open(self.path(name), "w", encoding="utf-8") as f:
            f.write(text)

    def tools(self, *rows):
        self.write("db.json", json.dumps([
            {"id": i, "name": n, "content": c, "user_id": "u", "specs": [], "meta": {"description": "keep"},
             "valves": {"plugin_key": "valve-secret"}} for i, n, c in rows]))

    def db(self):
        with open(self.path("db.json"), encoding="utf-8") as f:
            return json.load(f)

    def run_it(self, new, *args, container="owui-test"):
        self.write("new.py", new)
        env = {"PATH": self.dir + ":" + os.environ["PATH"], "STUB": self.dir, "PYTHONPATH": self.dir,
               "WEBUI_SECRET_KEY": "env-secret"}
        p = subprocess.run([sys.executable, SCRIPT, "--container", container, "--file", self.path("new.py"), *args],
                           env=env, text=True, capture_output=True, timeout=60)
        self.assertNotIn("secret", p.stdout + p.stderr)
        return p

    def test_update_keeps_everything_else(self):
        self.tools(("other", "other tool", "x"), ("my_id", "termiplus workspaces", source("0.6.0")))
        p = self.run_it(source("0.7.0"), "--backup", self.path("old.py"))
        self.assertEqual(p.returncode, 0, p.stderr)
        other, tool = self.db()
        self.assertEqual(tool["content"], source("0.7.0"))
        self.assertEqual(tool["specs"], [{"name": "new"}])
        self.assertEqual(tool["valves"], {"plugin_key": "valve-secret"})
        self.assertEqual(tool["meta"]["description"], "keep")
        self.assertEqual(other["content"], "x")
        with open(self.path("old.py"), encoding="utf-8") as f:
            self.assertEqual(f.read(), source("0.6.0"))
        self.assertIn("already up to date", self.run_it(source("0.7.0")).stdout)

    def test_check_changes_nothing(self):
        self.tools(("termiplus_workspaces", "x", source("0.6.0")))
        before = self.db()
        self.assertEqual(self.run_it(source("0.7.0"), "--check").returncode, 3)
        self.assertEqual(self.db(), before)

    def test_refusals_change_nothing(self):
        ours = ("termiplus_workspaces", "x", source("0.6.0"))
        for name, rows, new, message in (
            ("not installed", [], source("0.7.0"), "not installed"),
            ("ambiguous", [ours, ("b", "termiplus workspaces", source("0.6.0"))], source("0.7.0"), "--tool-id"),
            ("downgrade", [ours], source("0.5.0"), "newer"),
            ("double digits", [("termiplus_workspaces", "x", source("0.10.0"))], source("0.9.0"), "newer"),
            ("local change", [ours], source("0.6.0", body="y = 2"), "--force"),
            ("old Open WebUI", [ours], source("0.7.0", need="0.15.0"), "0.15.0"),
            ("broken source", [ours], source("0.7.0", body="raise ValueError('secret')"), "(ValueError)"),
        ):
            with self.subTest(name):
                self.tools(*rows)
                before = self.db()
                p = self.run_it(new)
                self.assertEqual(p.returncode, 1, p.stdout)
                self.assertIn(message, p.stderr)
                self.assertEqual(self.db(), before)

    def test_force_and_missing_container(self):
        self.tools(("termiplus_workspaces", "x", source("0.6.0")))
        self.assertEqual(self.run_it(source("0.6.0", body="y = 2"), "--force").returncode, 0)
        self.assertIn("no result from container 'nope'", self.run_it(source("0.7.0"), container="nope").stderr)

    def test_change_during_the_update_is_kept(self):
        self.tools(("termiplus_workspaces", "x", source("0.6.0")))
        self.write("race", json.dumps(["content", "edited meanwhile"]))
        p = self.run_it(source("0.7.0"))
        self.assertEqual(p.returncode, 1)
        self.assertIn("changed during the update", p.stderr)
        self.assertEqual(self.db()[0]["content"], "edited meanwhile")

    def test_new_description_during_the_update_is_kept(self):
        self.tools(("termiplus_workspaces", "x", source("0.6.0")))
        self.write("race", json.dumps(["meta", {"description": "new text"}]))
        p = self.run_it(source("0.7.0"))
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(self.db()[0]["meta"]["description"], "new text")
        self.assertEqual(self.db()[0]["meta"]["manifest"], {"version": "loaded"})

    def test_prerelease_is_refused(self):
        self.tools(("termiplus_workspaces", "x", source("0.6.0")))
        self.write("open_webui/env.py", 'VERSION = "0.14.0-rc.1"\n')
        p = self.run_it(source("0.7.0"))
        self.assertEqual(p.returncode, 1)
        self.assertIn("cannot read the version", p.stderr)

    def test_build_metadata_is_accepted(self):
        self.tools(("termiplus_workspaces", "x", source("0.6.0")))
        self.write("open_webui/env.py", 'VERSION = "0.14.3+build.1"\n')
        self.assertEqual(self.run_it(source("0.7.0"), "--check").returncode, 3)

    def test_current_tool_on_an_old_open_webui_is_reported(self):
        self.tools(("termiplus_workspaces", "x", source("0.7.0", need="0.15.0")))
        self.assertEqual(self.run_it(source("0.7.0", need="0.15.0"), "--check").returncode, 1)

    def test_shipped_tool_has_the_needed_header(self):
        sys.path.insert(0, HERE)
        import update_tool
        with open(os.path.join(HERE, "termiplus_workspaces.py"), encoding="utf-8") as f:
            text = f.read()
        for name in ("version", "required_open_webui_version"):
            update_tool.version(update_tool.field(text, name))


if __name__ == "__main__":
    unittest.main()
