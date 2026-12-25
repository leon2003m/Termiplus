#!/usr/bin/env python3
"""Update the termiplus tool of a running Open WebUI container.

Needs no Open WebUI credential, only access to Docker on the same host. It runs
Open WebUI's own functions inside the container, so the tool is loaded and
checked as in the web interface. The settings (valves), the name and the access
grants stay as they are. Open WebUI uses the new code at the next tool call.

  update_tool.py [--container open-webui] [--check | --backup FILE] [--force]

The first install is manual: the valves need values (see README.md).
"""

import argparse
import json
import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
MARK = "TERMIPLUS_RESULT "

# Runs in the container. It gets one JSON request on standard input and prints
# one marked JSON line. It never prints valves.
REMOTE = r'''
import asyncio, json, os, sys, tempfile
MARK = "TERMIPLUS_RESULT "

# Open WebUI migrates its database and rewrites its static files on import.
# The running server did that already; this second process must not touch them.
static = tempfile.TemporaryDirectory()
os.environ["ENABLE_DB_MIGRATIONS"] = "False"
os.environ["STATIC_DIR"] = static.name

def out(**kw):
    print("\n" + MARK + json.dumps(kw), flush=True)

async def main():
    req = json.load(sys.stdin)
    from open_webui.env import VERSION
    from open_webui.models.tools import Tools
    if req.get("tool_id"):
        tool = await Tools.get_tool_by_id(req["tool_id"])
        found = [tool] if tool else []
    else:
        found = [t for t in await Tools.get_tools()
                 if t.id == "termiplus_workspaces" or t.name == "termiplus workspaces"]
    if len(found) != 1:
        return out(error="none" if not found else "ambiguous", ids=[t.id for t in found])
    tool = await Tools.get_tool_by_id(found[0].id)
    if req["action"] == "read":
        return out(id=tool.id, content=tool.content, owui=VERSION)
    # Loading runs the new source, so stop at a known conflict first.
    if tool.content != req["old"]:
        return out(error="changed")
    from open_webui.internal.db import get_async_db_context
    from open_webui.utils.plugin import load_tool_module_by_id
    from open_webui.utils.tools import get_tool_specs
    module, manifest, _ = await load_tool_module_by_id(tool.id, content=req["new"])
    specs = get_tool_specs(module)
    async with get_async_db_context() as session:
        # Compare under the row lock of the same transaction, so a change made
        # in the web interface meanwhile is not overwritten.
        row = await Tools._lock_tool(session, tool.id)
        if row is None or row.content != req["old"]:
            await session.rollback()
            return out(error="changed")
        # From the locked row, so a new description is kept too.
        meta = dict(row.meta or {})
        meta["manifest"] = manifest
        meta["has_user_valves"] = hasattr(module, "UserValves")
        await Tools.update_tool_by_id(
            tool.id,
            {"content": req["new"], "specs": specs, "meta": meta,
             "commit_message": "termiplus update_tool.py"},
            db=session, user_id=tool.user_id, module=module)
    saved = await Tools.get_tool_by_id(tool.id)
    out(id=saved.id, ok=saved.content == req["new"])

try:
    asyncio.run(main())
except Exception as e:
    # Only the type: the text of an exception can hold a setting or a secret.
    out(error="failed", type=type(e).__name__)
'''

# The secret key is read in the container, as Open WebUI's start script does.
SHELL = (
    'if [ -z "$WEBUI_SECRET_KEY" ]; then '
    'WEBUI_SECRET_KEY="$(cat "${WEBUI_SECRET_KEY_FILE:-.webui_secret_key}")"; '
    'export WEBUI_SECRET_KEY; fi; exec python3 -c "$0"'
)


class UpdateError(Exception):
    pass


def field(source, name):
    m = re.search(rf"^{name}:\s*(\S+)\s*$", source.split('"""')[1] if '"""' in source else "", re.M)
    return m.group(1) if m else ""


def version(text):
    m = re.fullmatch(r"v?(\d+)\.(\d+)\.(\d+)(?:\+[0-9A-Za-z.-]+)?", text)
    if not m:
        raise UpdateError(f"cannot read the version {text!r}")
    return tuple(int(x) for x in m.groups())


def remote(container, request):
    p = subprocess.run(
        ["docker", "exec", "-i", "-w", "/app/backend", container, "sh", "-c", SHELL, REMOTE],
        input=json.dumps(request), text=True, capture_output=True, timeout=300)
    for line in reversed(p.stdout.splitlines()):
        if line.startswith(MARK):
            res = json.loads(line[len(MARK):])
            break
    else:
        raise UpdateError(
            f"no result from container {container!r} (docker exit {p.returncode}); "
            "does it run, and may you use Docker?")
    if res.get("error") == "failed":
        raise UpdateError(f"the update failed in Open WebUI ({res['type']}); run --check to see the installed version")
    if res.get("error") == "none":
        raise UpdateError("the tool is not installed; do the first install by hand (README.md)")
    if res.get("error") == "ambiguous":
        raise UpdateError("more than one matching tool, use --tool-id: " + ", ".join(res["ids"]))
    if res.get("error") == "changed":
        raise UpdateError("the tool changed during the update; run this again")
    return res


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--container", default="open-webui", help="name of the Open WebUI container")
    ap.add_argument("--tool-id", default="", help="ID of the tool (default: find it)")
    ap.add_argument("--file", default=os.path.join(HERE, "termiplus_workspaces.py"), help="new tool source")
    ap.add_argument("--backup", default="", help="write the installed source to this new file first")
    ap.add_argument("--check", action="store_true", help="only compare; exit 3 when an update is available")
    ap.add_argument("--force", action="store_true", help="also replace a newer or locally changed tool")
    a = ap.parse_args(argv)

    with open(a.file, encoding="utf-8") as f:
        new = f.read()
    cur = remote(a.container, {"action": "read", "tool_id": a.tool_id})
    old, new_v, old_v = cur["content"], field(new, "version"), field(cur["content"], "version")
    need = field(new, "required_open_webui_version")
    print(f"tool {cur['id']}: installed {old_v or 'unknown'}, this release {new_v}, Open WebUI {cur['owui']}")
    if need and version(cur["owui"]) < version(need):
        raise UpdateError(f"this tool needs Open WebUI {need} or newer")
    if old == new:
        print("already up to date")
        return 0
    if not a.force:
        if not old_v or version(old_v) > version(new_v):
            raise UpdateError("the installed tool is newer or has no version; use --force to replace it")
        if version(old_v) == version(new_v):
            raise UpdateError("same version but different source (changed locally?); use --force to replace it")
    if a.check:
        print("update available")
        return 3
    if a.backup:
        with open(a.backup, "x", encoding="utf-8") as f:
            f.write(old)
    res = remote(a.container, {"action": "write", "tool_id": cur["id"], "old": old, "new": new})
    if not res.get("ok"):
        raise UpdateError("Open WebUI saved a different source; check the tool in Workspace > Tools")
    print(f"updated to {new_v}; settings and access are unchanged")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (UpdateError, OSError, subprocess.SubprocessError) as e:
        print(f"update_tool: {e}", file=sys.stderr)
        sys.exit(1)
