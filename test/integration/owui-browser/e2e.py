#!/usr/bin/env python3
"""Browser end-to-end checks of termiplus through a real Open WebUI (see run.sh).

    python3 e2e.py [check ...]      # no argument: all checks, in order

Every check prints PASS / FAIL / BLOCKED lines with evidence; results.json and
screenshots (shots/) land in $E2E_OUT. A check is BLOCKED only when it cannot
run (the reason is recorded); it is never turned into a PASS.
"""
import json
import os
import re
import sys
import time
import traceback

from playwright.sync_api import sync_playwright

import e2elib as L


class Blocked(Exception):
    pass


RESULTS = []
CHECKS = {}
ORDER = []
S = {"ids": {}}  # shared state: browser, user ids, tokens


def check(cid, title):
    def deco(fn):
        CHECKS[cid] = (title, fn)
        ORDER.append(cid)
        return fn
    return deco


class C:
    """One check: collects sub-assertions; FAIL when any fails."""

    def __init__(self, cid, title):
        self.cid, self.title, self.subs, self.status, self.notes = cid, title, [], None, []

    def ok(self, name, cond, evidence=""):
        self.subs.append({"name": name, "ok": bool(cond), "evidence": L.redact(str(evidence))[:600]})
        print("   %s  %s%s" % ("ok  " if cond else "FAIL", name, "" if cond else "  <- " + L.redact(str(evidence))[:300]), flush=True)
        return bool(cond)

    def note(self, text):
        self.notes.append(L.redact(text))
        print("   note: " + L.redact(text)[:300], flush=True)


def run_check(cid):
    title, fn = CHECKS[cid]
    print("\n== %s  %s" % (cid, title), flush=True)
    c = C(cid, title)
    t0 = time.time()
    try:
        fn(c)
        c.status = "PASS" if c.subs and all(s["ok"] for s in c.subs) else "FAIL"
        if not c.subs:
            c.status = "FAIL"
            c.note("no assertions ran")
    except Blocked as e:
        c.status = "BLOCKED"
        c.note(str(e))
    except Exception as e:  # a crashing check is a FAIL with the traceback, not silence
        c.status = "FAIL"
        c.note("exception: %s\n%s" % (e, traceback.format_exc()[-1500:]))
        print(traceback.format_exc()[-1500:], flush=True)
    secs = round(time.time() - t0, 1)
    RESULTS.append({"id": cid, "title": title, "status": c.status, "seconds": secs, "subs": c.subs, "notes": c.notes})
    print("%s  %s (%ss)" % (c.status, title, secs), flush=True)
    with open(L.OUT + "/results.json", "w") as f:
        json.dump(RESULTS, f, indent=1)


# --------------------------------------------------------------------- helpers

def login(user):
    key = "ctx-" + user
    if key not in S:
        ctx, page = L.sso_login(S["browser"], user)
        S[key] = (ctx, page)
        S["ids"][user] = L.whoami(page).get("id", "")
    return S[key]


def fresh_page(user):
    """A new tab in the user's signed-in context."""
    ctx, _ = login(user)
    return ctx.new_page()


def uid(user):
    login(user)
    return S["ids"][user]


TERMINAL_IDS = {"Desktop": "tp-default", "Temporary desktop": "tp-scratch"}


def chat(user, script, terminal=None, tools=True, timeout=240, shot=None, extra_tools=None, ui_select=False):
    """Open a new chat, optionally pick a terminal, send a script, wait for the stub's answer.

    The terminal picker is clicked in the UI when ui_select is set; otherwise the
    selection Open WebUI itself remembers (localStorage, see L.remember_terminal) is set,
    which keeps the many chats of one check short."""
    page = fresh_page(user)
    url_tools = ["server:mcp:termiplus"] if tools else []
    url_tools += extra_tools or []
    url = L.CHAT + "/?models=stub" + ("&tools=" + ",".join(url_tools) if url_tools else "")
    page.goto(url)
    page.wait_for_selector("#chat-input", timeout=60000)
    L.remember_terminal(page, None if (terminal is None or ui_select) else TERMINAL_IDS[terminal])
    if terminal and not ui_select:
        page.goto(url)
        page.wait_for_selector("#chat-input", timeout=60000)
    page.wait_for_timeout(800)
    if terminal and ui_select:
        L.pick_terminal(page, terminal)
    txt = L.send(page, script, timeout=timeout)
    page.wait_for_timeout(1500)
    img = L.shot(page, shot) if shot else None
    return page, txt, img


def console_page(user):
    """The human console (desk.test) in a signed-in browser context of the user."""
    key = "con-" + user
    if key not in S:
        cp = S["browser"].new_context(ignore_https_errors=True, viewport={"width": 1400, "height": 1000}, locale="en-US")
        page = cp.new_page()
        page.goto("https://desk.test/ui/")
        page.wait_for_url("**/realms/termiplus/**", timeout=30000)
        page.fill("#username", user); page.fill("#password", L.PASSWORDS[user]); page.click("#kc-login")
        page.wait_for_url("https://desk.test/**", timeout=60000)
        page.wait_for_timeout(2500)
        S[key] = (cp, page)
    return S[key][1]


def console_api(user, method, path, body=None):
    """A same-origin call to the console API as the browser would make it. Returns (status, text)."""
    page = console_page(user)
    r = page.evaluate("""async ([m, p, b]) => { const r = await fetch('/ui/api/' + p, {method: m,
        headers: {'X-Termiplus-UI': '1', 'Content-Type': 'application/json'}, body: b ? JSON.stringify(b) : undefined});
        return [r.status, (await r.text()).slice(0, 2000)]; }""", [method, path, body])
    return r[0], r[1]


def clear_snapshots(user, ws="default"):
    """Free the snapshot slots through the console (only humans can delete)."""
    code, text = console_api(user, "GET", "snapshots/" + ws)
    try:
        snaps = json.loads(text).get("snapshots", [])
    except ValueError:
        return 0
    for sn in snaps:
        console_api(user, "DELETE", "snapshots/%s/%s" % (ws, sn.get("id")))
    return len(snaps)


def host_dialog(page, accept=True, timeout=8000):
    """Answer Open WebUI's 'Tool call' confirmation for an app tool call. Returns the dialog text or ''."""
    dlg = page.get_by_role("button", name=re.compile("^Confirm$"))
    try:
        dlg.first.wait_for(timeout=timeout)
    except Exception:
        return ""
    text = page.locator("body").inner_text()
    if accept:
        dlg.first.click()
    else:
        page.get_by_role("button", name=re.compile("^Cancel$")).first.click()
    return text


def as_list(res, key):
    return res if isinstance(res, list) else (res.get(key, []) if isinstance(res, dict) else [])


def done_text(txt):
    """The stub's final answer (STUB-DONE ... or STUB-NOTOOL ...)."""
    m = re.search(r"STUB-(DONE|NOTOOL).*", txt, re.S)
    return m.group(0) if m else txt[-600:]


def stub_log():
    rc, out = L.sh("cat %s/stub/stub.jsonl" % L.OUT)
    rows = []
    for line in out.splitlines():
        try:
            rows.append(json.loads(line))
        except ValueError:
            pass
    return rows


def run_cmd_script(cmd, wait=120):
    return "@@call run_command %s" % json.dumps({"command": cmd, "wait": wait})


def term_out(txt):
    """Command output out of a STUB-DONE answer.

    The stub shows the output of run_command in a code block (the page text has the
    output lines, without the backticks); any other result is indented JSON, where
    line breaks and "<" can still be escaped, so those escapes are undone."""
    d = done_text(txt)
    return d.replace("\\n", "\n").replace("\\u003c", "<")


# ---------------------------------------------------------------------- checks

@check("00_bootstrap", "Bootstrap: local admin, terminal and native MCP connections, stub model")
def bootstrap(c):
    tok = L.admin_token()
    L.register_connections(tok)
    code, d = L.owui("GET", "/api/v1/machines/", None, tok)
    ids = sorted(x["id"] for x in d) if code == 200 else []
    c.ok("terminal connections registered through the admin API", ids == ["tp-default", "tp-scratch"], ids)
    code, d = L.owui("GET", "/api/v1/configs/tool_servers", None, tok)
    c.ok("native MCP connection registered (type mcp, system_oauth, headers)",
         code == 200 and d["TOOL_SERVER_CONNECTIONS"][0].get("auth_type") == "system_oauth", code)
    code, d = L.owui("GET", "/api/models", None, tok)
    c.ok("stub model offered", code == 200 and any(m["id"] == "stub" for m in d["data"]), code)
    # The Termiplus plugin tool (for open_console), installed through the tools API.
    src = open(L.RUN_SH.rsplit("/test/integration/", 1)[0] + "/integrations/openwebui/termiplus_workspaces.py").read()
    L.owui("DELETE", "/api/v1/tools/id/termiplus_workspaces/delete", None, tok)
    code, d = L.owui("POST", "/api/v1/tools/create", {
        "id": "termiplus_workspaces", "name": "termiplus workspaces", "content": src,
        "meta": {"description": "plugin"}, "access_grants": L.PUBLIC}, tok)
    c.ok("plugin tool installed", code == 200, str(d)[:200])
    code, d = L.owui("POST", "/api/v1/tools/id/termiplus_workspaces/valves/update", {
        "mcp_url": "http://mcp-auth:4180/", "plugin_key": L.PLUGIN_KEY, "ui_url": "https://desk.test/ui/"}, tok)
    c.ok("plugin valves set", code == 200, str(d)[:200])


@check("01_sso", "SSO login through Keycloak in the browser (normal and entitled user)")
def sso(c):
    for user, groups in (("bob", set()), ("alice", {"termiplus-persist"}), ("root", {"termiplus-admin"})):
        ctx, page = L.sso_login(S["browser"], user)
        S["ctx-" + user] = (ctx, page)
        who = L.whoami(page)
        S["ids"][user] = who.get("id", "")
        img = L.shot(page, "01_sso_%s" % user)
        c.ok("%s signs in through Keycloak and lands in Open WebUI as %s" % (user, who.get("email")),
             who.get("email") == "%s@example.test" % user and who.get("role") == "user", "%s %s" % (who, img))
        access = L.kc_token(user)
        import base64
        claims = json.loads(base64.urlsafe_b64decode(access.split(".")[1] + "=="))
        got = set(claims.get("groups", []))
        c.ok("%s's token carries groups %s and aud termiplus-mcp" % (user, sorted(groups)),
             {g.lstrip("/") for g in got} == groups and "termiplus-mcp" in str(claims.get("aud")),
             "groups=%s aud=%s" % (sorted(got), claims.get("aud")))


@check("02_mcp_panel", "MCP App panel in the chat: renders, starts nothing, management tools hidden, no sharing")
def mcp_panel(c):
    alice = uid("alice")
    before = L.containers_of(alice)
    n0 = len(stub_log())
    page, txt, img = chat("alice", "@@call open_workspaces {}", shot="02_panel")
    d = done_text(txt)
    frame = page.frame_locator("iframe").first
    try:
        frame.get_by_text("Workspaces you can use").wait_for(timeout=20000)
        panel = frame.locator("body").inner_text().lower()
    except Exception as e:
        panel = "panel did not render: %s | page: %s" % (e, txt[-300:])
    c.ok("the model called open_workspaces and the panel renders inside the chat (iframe)", "workspaces" in panel and "home backups" in panel, panel[:300] + " " + str(img))
    c.ok("panel has sessions, home backups and workspaces sections",
         all(x in panel for x in ("sessions", "home backups", "workspaces you can use")), panel[:200])
    c.ok("panel text has no sharing", "share" not in panel, panel[:300])
    c.ok("panel lists the entitled workspaces", all(x in panel for x in ("desktop", "temporary desktop")), panel[:300])
    after = L.containers_of(alice)
    c.ok("opening the panel starts nothing (no container for the user)", len(after) == len(before) == 0, "before=%s after=%s" % (before, after))
    new = stub_log()[n0:]
    offered = sorted({o for r in new for o in r["offered"] if o.startswith("termiplus_")})
    c.ok("model is offered exactly one termiplus tool: open_workspaces (management tools are app-only)",
         offered == ["termiplus_open_workspaces"], offered)
    code, rpc = L.mcp_rpc("alice", S["ids"]["alice"], "tools/list")
    tools = {t["name"]: (t.get("_meta") or {}).get("ui", {}).get("visibility") for t in rpc["result"]["tools"]}
    c.ok("tools/list marks every management tool visibility=[app]",
         all(v == ["app"] for k, v in tools.items() if k != "open_workspaces") and tools.get("open_workspaces") == ["model", "app"], tools)
    # The model cannot call an app-only tool: it is not offered.
    page2, txt2, _ = chat("alice", "@@call reset_workspace {}", shot="02_hidden_tool")
    c.ok("a model script that calls reset_workspace gets 'not offered' (STUB-NOTOOL)", "STUB-NOTOOL" in txt2, done_text(txt2)[:200])
    page.close(); page2.close()


def panel_frame(page):
    f = page.frame_locator("iframe").first
    f.get_by_text("Workspaces you can use").wait_for(timeout=30000)
    # The host re-delivers the tool result after the first paint; let the panel settle.
    page.wait_for_timeout(3000)
    return f


def count_snaps(alice):
    code, sn = L.mcp("alice", alice, "manage_snapshots", {"action": "list", "workspace": "default"})
    return len(sn.get("snapshots", [])) if isinstance(sn, dict) else -1


def default_workspace(alice):
    """(session_id, container name, 'id started-at') of alice's running persistent default workspace."""
    code, res = L.mcp("alice", alice, "list_sessions")
    sid = next((x.get("session_id") for x in as_list(res, "sessions") if x.get("workspace") == "default" and x.get("persistent")), None)
    pc = [x for x in L.containers_of(alice) if x["policy"] == "default"]
    ident = L.sh("docker inspect -f '{{.Id}} {{.State.StartedAt}} {{.State.Running}}' %s" % pc[0]["name"])[1].strip() if pc else ""
    return sid, ident


def panel_wipe_button(page):
    return panel_frame(page).get_by_role("button", name=re.compile(r"wipe home", re.I))


@check("03a_wipe_home_default", "wipe_home with the shipped default (ALLOW_HOME_REMOVE off): not offered, refused up front, nothing changes")
def wipe_home_default(c):
    alice = uid("alice")
    out = L.run_in(alice, "default", "mkdir -p ~/e2e && echo precious > ~/e2e/keep.txt && cat ~/e2e/keep.txt")
    c.ok("test data written into alice's persistent home", "precious" in out, out[:200])
    n0 = count_snaps(alice)
    sid, ident0 = default_workspace(alice)
    c.ok("alice has a running persistent default workspace", bool(sid) and ident0.endswith("true"), "%s %s" % (sid, ident0))
    page, txt, _ = chat("alice", "@@call open_workspaces {}")
    f = panel_frame(page)
    f.get_by_role("button", name=re.compile(r"^restart$", re.I)).first.wait_for(timeout=20000)
    L.shot(page, "03a_panel_default")
    c.ok("the panel does not offer 'Wipe home'", panel_wipe_button(page).count() == 0, f.locator("body").inner_text()[:300])
    page.close()
    for attempt in (1, 2):
        code, res = L.mcp("alice", alice, "wipe_home", {"session_id": sid}, confirmed=True)
        c.ok("a direct wipe_home call #%d gets the clear error" % attempt,
             code == "tool-error" and "factory reset is disabled" in str(res) and "ALLOW_HOME_REMOVE" in str(res) and "unavailable" not in str(res),
             "%s %s" % (code, str(res)[:300]))
    c.ok("no snapshot was added by the refused attempts", count_snaps(alice) == n0, "%s -> %s" % (n0, count_snaps(alice)))
    sid1, ident1 = default_workspace(alice)
    c.ok("no container was stopped or replaced (same id, same start time, still running)", ident1 == ident0, "%s -> %s" % (ident0, ident1))
    out = L.run_in(alice, "default", "cat ~/e2e/keep.txt")
    c.ok("the home is intact", "precious" in out, out[:200])


@check("03b_wipe_home_optin", "wipe_home with ALLOW_HOME_REMOVE=1: panel offers it, abort keeps data, confirm wipes with a pre-snapshot")
def wipe_home_optin(c):
    alice = uid("alice")
    L.op("home-remove", "on")
    try:
        L.run_in(alice, "default", "mkdir -p ~/e2e && echo precious > ~/e2e/keep.txt && cat ~/e2e/keep.txt")
        n0 = count_snaps(alice)
        page, txt, _ = chat("alice", "@@call open_workspaces {}")
        f = panel_frame(page)
        btn = panel_wipe_button(page)
        btn.wait_for(timeout=20000)
        c.ok("with the opt-in the panel offers 'Wipe home'", btn.count() == 1)
        L.shot(page, "03b_panel_with_session")
        # (a) arm, never confirm: the arm times out after 5 s
        btn.click()
        page.wait_for_timeout(500)
        c.ok("first click arms the button instead of acting", "Confirm" in btn.inner_text(), btn.inner_text())
        page.wait_for_timeout(6500)
        c.ok("an unconfirmed arm disarms itself", "Wipe home" in btn.inner_text(), btn.inner_text())
        out = L.run_in(alice, "default", "cat ~/e2e/keep.txt")
        c.ok("abort #1 (armed, not confirmed): data intact", "precious" in out, out[:200])
        # (b) arm, confirm in the panel, cancel in the host's dialog
        btn.click(); btn.click()
        page.wait_for_timeout(1500)
        L.shot(page, "03b_host_dialog")
        dialog_txt = page.locator("body").inner_text()
        cancelled = False
        for name in ("Cancel", "Deny", "Decline", "No", "Reject"):
            loc = page.get_by_role("button", name=re.compile("^%s$" % name, re.I))
            if loc.count():
                loc.first.click(); cancelled = True; c.note("host dialog answered with %s" % name); break
        c.ok("the host asks before running the app tool call (dialog with a cancel button)", cancelled, dialog_txt[-300:])
        page.wait_for_timeout(2000)
        out = L.run_in(alice, "default", "cat ~/e2e/keep.txt")
        c.ok("abort #2 (host dialog cancelled): data intact", "precious" in out, out[:200])
        n1 = count_snaps(alice)
        c.ok("no snapshot was taken by the aborts", n1 == n0, "%s -> %s" % (n0, n1))
        # (c) confirm everywhere
        btn.click(); btn.click()
        page.wait_for_timeout(1500)
        for name in ("Confirm", "Allow", "Run", "Yes", "OK", "Continue", "Approve"):
            loc = page.get_by_role("button", name=re.compile("^%s$" % name, re.I))
            if loc.count():
                loc.first.click(); break
        page.wait_for_timeout(15000)
        L.shot(page, "03b_after_wipe")
        status_txt = f.locator("#status").inner_text()
        out = L.run_in(alice, "default", "ls ~/e2e/keep.txt 2>&1; echo rc=$?")
        n2 = count_snaps(alice)
        if "management console" in status_txt:
            # Open WebUI 0.13.5 and 0.14.3 drop the panel's _meta confirmation: the server
            # refuses (fail closed) and the panel points at the console.
            c.note("host did not pass the confirmation on; panel said %r" % status_txt)
            c.ok("without the confirmation the server refuses: data intact", "No such file" not in out, out[:100])
            c.ok("without the confirmation no snapshot is taken", n2 == n1, "%s -> %s" % (n1, n2))
        else:
            c.ok("with ALLOW_HOME_REMOVE=1 the confirmed wipe removes the data", "No such file" in out, "panel said %r; home: %s" % (status_txt, out[:100]))
            c.ok("a pre-wipe snapshot was taken first", n2 == n1 + 1, "%s -> %s" % (n1, n2))
        page.close()
    finally:
        L.op("home-remove", "off")


@check("05_terminal", "Terminal: run_command, tp-status, ~/AGENTS.md, ~/.agents/skills, office conversion")
def terminal(c):
    script = "\n".join([
        run_cmd_script("echo E2E-$((6*7)); id -un"),
    ])
    page, txt, img = chat("alice", script, terminal="Desktop", tools=False, shot="05_run_command", ui_select=True)
    out = term_out(txt)
    c.ok("run_command through the Open WebUI terminal connection runs in the sandbox", "E2E-42" in out and "user" in out, out[:300] + " " + str(img))
    page.close()
    probes = {
        "tp-status": ("tp-status | head -3", "This workspace"),
        "AGENTS.md": ("head -5 ~/AGENTS.md", "termiplus"),
        "skills": ("ls ~/.agents/skills", "documents"),
    }
    for name, (cmd, expect) in probes.items():
        page, txt, _ = chat("alice", run_cmd_script(cmd), terminal="Desktop", tools=False)
        out = term_out(txt)
        c.ok("%s: output contains %r" % (name, expect), expect in out, out[:300])
        page.close()
    page, txt, img = chat("alice", run_cmd_script(
        "mkdir -p ~/outputs/conv && cd ~/outputs/conv && "
        "python3 - <<'PY'\nimport docx\nd=docx.Document(); d.add_heading('E2E conversion',1); d.add_paragraph('termiplus docx to pdf marker 7731'); d.save('t.docx')\nPY\n"
        "printf '<html><body><h1>odt marker</h1><p>termiplus odt to pdf marker 9922</p></body></html>' > h.html && "
        "soffice --headless --convert-to odt h.html >/dev/null 2>&1; "
        "soffice --headless --convert-to pdf t.docx >/dev/null 2>&1; soffice --headless --convert-to pdf h.odt >/dev/null 2>&1; "
        "for f in t:7731 h:9922; do n=${f%:*}; echo \"$n.pdf: $(file -b $n.pdf | cut -d, -f1), marker lines: $(pdftotext $n.pdf - | grep -c ${f#*:})\"; done", wait=240),
        terminal="Desktop", tools=False, timeout=300, shot="05_office")
    out = term_out(txt)
    c.ok("docx and odt convert to real PDFs with their text (soffice + pdftotext)",
         re.search(r"t\.pdf: PDF document, marker lines: [1-9]", out) is not None and re.search(r"h\.pdf: PDF document, marker lines: [1-9]", out) is not None,
         out[:400] + " " + str(img))
    page.close()


@check("06_sessions", "Sessions: list/request/destroy, ephemeral isolation, persistence across a restart")
def sessions(c):
    alice = uid("alice")
    code, res = L.mcp("alice", alice, "list_workspaces")
    names = sorted(w["name"] for w in as_list(res, "workspaces"))
    c.ok("list_workspaces returns the entitled workspaces", names == ["default", "scratch"], res if not names else names)
    code, res = L.mcp("alice", alice, "request_session", {"workspace": "scratch"})
    sid = res.get("session_id") if isinstance(res, dict) else None
    c.ok("request_session (temporary scratch) returns a session", bool(sid) and code is None, "%s %s" % (code, str(res)[:300]))
    code, res = L.mcp("alice", alice, "list_sessions")
    listed = [s.get("session_id") for s in as_list(res, "sessions")]
    c.ok("list_sessions shows the new session", sid in listed, listed)
    if sid:
        code, res = L.mcp("alice", alice, "destroy_session", {"session_id": sid}, confirmed=True)
        c.ok("destroy_session removes it", code is None, "%s %s" % (code, str(res)[:200]))
        code, res = L.mcp("alice", alice, "list_sessions")
        listed = [s.get("session_id") for s in as_list(res, "sessions")]
        c.ok("list_sessions no longer shows it", sid not in listed, listed)
    # Ephemeral isolation: two saved chats on the temporary desktop.
    p1, t1, _ = chat("alice", run_cmd_script("echo chat-one > /tmp/iso.txt; hostname; cat /tmp/iso.txt"), terminal="Temporary desktop", tools=False, shot="06_iso_chat1")
    p2, t2, _ = chat("alice", run_cmd_script("hostname; cat /tmp/iso.txt 2>&1; echo end"), terminal="Temporary desktop", tools=False, shot="06_iso_chat2")
    o1, o2 = term_out(t1), term_out(t2)
    c.ok("chat 1 wrote its own file", "chat-one" in o1, o1[:200])
    c.ok("chat 2 on the same connection does not see chat 1's file", "No such file" in o2 and "chat-one" not in o2, o2[:300])
    eph = [x for x in L.containers_of(alice) if x["policy"] == "scratch"]
    c.ok("two separate ephemeral containers exist for the two chats", len(eph) >= 2, eph)
    p1.close(); p2.close()
    # Persistence of the persistent workspace across a container restart.
    out = L.run_in(alice, "default", "echo survive-7 > ~/persist.txt; cat ~/persist.txt")
    c.ok("wrote a file in the persistent home", "survive-7" in out, out[:100])
    pc = [x for x in L.containers_of(alice) if x["policy"] == "default"]
    cid0 = L.sh("docker inspect -f '{{.Id}}' %s" % pc[0]["name"])[1] if pc else ""
    L.sh("docker rm -f %s" % pc[0]["name"] if pc else "true")
    L.op("gateway-restart")
    page, txt, _ = chat("alice", run_cmd_script("cat ~/persist.txt; hostname"), terminal="Desktop", tools=False, shot="06_persist")
    out = term_out(txt)
    pc2 = [x for x in L.containers_of(alice) if x["policy"] == "default"]
    cid1 = L.sh("docker inspect -f '{{.Id}}' %s" % pc2[0]["name"])[1] if pc2 else ""
    c.ok("after the container and the gateway restarted the file is still there", "survive-7" in out, out[:300])
    c.ok("it ran in a new container", cid0 and cid1 and cid0 != cid1, "%s -> %s" % (cid0[:12], cid1[:12]))
    page.close()


@check("08_snapshots_reset", "Snapshots and reset: manage_snapshots, reset_workspace")
def snapshots(c):
    alice = uid("alice")
    L.run_in(alice, "default", "echo snapdata > ~/snap.txt")
    code, before = L.mcp("alice", alice, "manage_snapshots", {"action": "list", "workspace": "default"})
    nb = len(before.get("snapshots", [])) if isinstance(before, dict) else -1
    freed = clear_snapshots("alice")
    c.note("freed %d earlier snapshot(s) through the console" % freed)
    code, before = L.mcp("alice", alice, "manage_snapshots", {"action": "list", "workspace": "default"})
    nb = len(before.get("snapshots", [])) if isinstance(before, dict) else -1
    page, txt, img = chat("alice", '@@call manage_snapshots {"action":"create","workspace":"default"}', shot="08_model_snapshot")
    c.ok("manage_snapshots is not offered to the model (app-only; the panel button drives it)", "STUB-NOTOOL" in txt, done_text(txt)[:120])
    page.close()
    code, res = L.mcp("alice", alice, "manage_snapshots", {"action": "create", "workspace": "default"})
    c.ok("create over MCP (as the panel button's tool call) works", code is None, "%s %s" % (code, str(res)[:200]))
    code, after = L.mcp("alice", alice, "manage_snapshots", {"action": "list", "workspace": "default"})
    na = len(after.get("snapshots", [])) if isinstance(after, dict) else -1
    c.ok("manage_snapshots list shows one more snapshot", na == nb + 1, "%s -> %s" % (nb, na))
    code, res = L.mcp("alice", alice, "manage_snapshots", {"action": "restore", "workspace": "default", "snapshot_id": "x"})
    c.ok("a model-originated restore is refused by the server (human console only)", code is not None or False, "%s %s" % (code, str(res)[:200]))
    code, res = L.mcp("alice", alice, "manage_snapshots", {"action": "delete", "workspace": "default"})
    c.ok("a forged direct 'delete' call is refused too", code is not None, "%s %s" % (code, str(res)[:200]))
    # Panel: Back up now and Restart.
    page, txt, _ = chat("alice", "@@call open_workspaces {}")
    f = panel_frame(page)
    f.get_by_role("button", name=re.compile("Back up now")).click()
    dlg = host_dialog(page)
    c.ok("the host asks before the panel's app tool call (Tool call dialog naming manage_snapshots)", "manage_snapshots" in dlg, dlg[-200:])
    page.wait_for_timeout(8000)
    code, after2 = L.mcp("alice", alice, "manage_snapshots", {"action": "list", "workspace": "default"})
    na2 = len(after2.get("snapshots", [])) if isinstance(after2, dict) else -1
    c.ok("panel 'Back up now' creates a snapshot (host asked, panel refreshed)", na2 >= na + 1 and L.shot(page, "08_panel_backup"), "%s -> %s" % (na, na2))
    pc = [x for x in L.containers_of(alice) if x["policy"] == "default"]
    cid0 = L.sh("docker inspect -f '{{.Id}}' %s" % pc[0]["name"])[1] if pc else ""
    page.close()
    code, res = L.mcp("alice", alice, "list_sessions")
    sess = [s for s in as_list(res, "sessions") if s.get("workspace") == "default"]
    sid = sess[0]["session_id"] if sess else None
    code, res = L.mcp("alice", alice, "reset_workspace", {"session_id": sid})
    c.ok("reset_workspace asks for confirmation first (-32010)", code == -32010, "%s %s" % (code, res))
    code, res = L.mcp("alice", alice, "reset_workspace", {"session_id": sid}, confirmed=True)
    pc = [x for x in L.containers_of(alice) if x["policy"] == "default"]
    cid1 = L.sh("docker inspect -f '{{.Id}}' %s" % pc[0]["name"])[1] if pc else ""
    out = L.run_in(alice, "default", "cat ~/snap.txt")
    c.ok("reset_workspace gives a fresh container with the home kept",
         code is None and cid1 != cid0 and "snapdata" in out, "%s %s -> %s data=%s" % (code, cid0[:12], cid1[:12], out[:50]))


def snapshot_rows(alice, ws="default"):
    code, sn = L.mcp("alice", alice, "manage_snapshots", {"action": "list", "workspace": ws})
    return sn.get("snapshots", []) if isinstance(sn, dict) else []


@check("08b_backup_restore", "Backup and restore through the UI: panel Back up now, console Restore, Delete, Download")
def backup_restore(c):
    alice = uid("alice")
    marker, newer = "~/backup-demo.txt", "~/backup-demo-newer.txt"
    L.mcp("alice", alice, "open_workspaces")  # links alice's sign-in to her Open WebUI id (the console needs it)
    try:
        freed = clear_snapshots("alice")
        c.note("freed %d earlier snapshot(s) through the console" % freed)
        # a. the home before the backup
        out = L.run_in(alice, "default", "rm -f %s; echo 'version 1' > %s && cat %s" % (newer, marker, marker))
        c.ok("a marker file with 'version 1' is written in alice's persistent home", "version 1" in out, out[:200])
        ids0 = {x.get("id") for x in snapshot_rows(alice)}
        # b. backup through the chat panel
        page, txt, _ = chat("alice", "@@call open_workspaces {}")
        f = panel_frame(page)
        f.get_by_role("button", name=re.compile("Back up now")).click()
        dlg = host_dialog(page)
        c.ok("the host asks before the panel's Back up now (Tool call dialog naming manage_snapshots)", "manage_snapshots" in dlg, dlg[-200:])
        new = []
        for _ in range(30):
            page.wait_for_timeout(1000)
            new = [x for x in snapshot_rows(alice) if x.get("id") not in ids0]
            if new:
                break
        page.wait_for_timeout(3000)  # the panel refreshes its list
        img = L.shot(page, "08b_panel_backup")
        c.ok("the panel's Back up now created exactly one snapshot", len(new) == 1, "%s %s" % ([x.get("id") for x in new], img))
        ptxt = f.locator("body").inner_text()
        c.ok("the panel shows no US-style date (m/d/yyyy)", not US_DATE.search(ptxt), ptxt[:200])
        c.ok("the panel offers 'Open console' exactly once", f.get_by_role("button", name="Open console").count() == 1
             and ptxt.count("Open console") == 1, ptxt[:200])
        page.close()
        if len(new) != 1:
            return
        snap = new[0]["id"]
        # c. change the home after the backup
        out = L.run_in(alice, "default", "echo 'version 2' > %s; echo 'created after the backup' > %s; cat %s %s" % (marker, newer, marker, newer))
        c.ok("after the backup the file says 'version 2' and a new file exists", "version 2" in out and "created after" in out, out[:200])
        # d. restore through the console
        sid = console_default_session()
        c.ok("the console lists alice's persistent default session", bool(sid), sid)
        if not sid:
            return
        page, card = console_reload(sid)
        item = page.locator("#backups li").filter(has=page.locator('a[href*="%s"]' % snap))
        if not item.count():
            item = page.locator("#backups li").first
            c.note("no row with a download link for %s; using the first backup row" % snap)
        c.ok("the console lists the backup with Restore, Delete and Download", item.get_by_role("button", name="Restore", exact=True).count() == 1
             and item.get_by_role("button", name="Delete", exact=True).count() == 1 and item.get_by_role("link", name="Download", exact=True).count() == 1,
             page.locator("#backups").inner_text()[:300])
        item.scroll_into_view_if_needed()
        console_shot(page, "08b_console_backups")
        body = page.locator("body").inner_text()
        c.ok("the console shows no US-style date (m/d/yyyy)", not US_DATE.search(body), body[:200])
        item.get_by_role("button", name="Restore", exact=True).click()
        dlg = page.locator("dialog[open]")
        dlg.wait_for(timeout=10000)
        dtxt = dlg.inner_text()
        c.ok("the Restore dialog warns that newer versions are replaced and later files stay",
             "replace newer versions" in dtxt and "created after the backup stay" in dtxt, dtxt[:300])
        c.ok("the Restore dialog is titled 'Restore backup?' and its confirm button has the danger style",
             dlg.locator("h2").inner_text() == "Restore backup?" and danger_confirm(page), dtxt[:100])
        L.shot(page, "08b_console_restore_dialog")
        console_dialog(page)
        # Wait on the status line itself; a loose text match can end early.
        t0 = time.time()
        try:
            page.wait_for_function(
                "() => /^Restored |error/.test(document.getElementById('status').textContent + ' ' + document.getElementById('status').className)",
                timeout=180000)
        except Exception as e:
            c.note("restore status wait ended after %.1fs: %s" % (time.time() - t0, str(e).splitlines()[0]))
        page.wait_for_timeout(1500)
        status_txt = page.locator("#status").inner_text()
        console_shot(page, "08b_console_restored")
        c.ok("the console reports the restore as done (visible message 'Restored ... from the backup of ...')",
             "Restored" in status_txt and "from the backup of" in status_txt and page.locator("#status").is_visible(), status_txt)
        # e. the home is back to version 1, the workspace starts again
        out = L.run_in(alice, "default", "cat %s; echo ---; cat %s 2>&1" % (marker, newer))
        c.ok("after the restore the file says 'version 1' again", out.split("---")[0].strip() == "version 1", out[:200])
        c.ok("the file created after the backup is still there", "created after the backup" in out.split("---")[-1], out[:200])
        sid2, ident = default_workspace(alice)
        c.ok("the workspace comes back up after the restore", bool(sid2) and ident.endswith("true"), "%s %s" % (sid2, ident))
        # g. download link (before the delete): the archive is not empty
        code, text = console_api("alice", "GET", "snapshots/default")
        try:
            rows = json.loads(text).get("snapshots", [])
        except ValueError:
            rows = []
        row = next((x for x in rows if x.get("id") == snap), None)
        url = row.get("download_url") if row else None
        if url:
            res = page.evaluate("""async (u) => { const r = await fetch(u, {credentials: 'same-origin'});
                return [r.status, (await r.arrayBuffer()).byteLength]; }""", url)
            c.ok("the snapshot's Download link answers 200 with a non-empty archive", res[0] == 200 and res[1] > 0, "%s bytes=%s" % (res[0], res[1]))
        else:
            c.note("the snapshot row has no download_url (%s); download not checked" % text[:200])
        # f. delete through the console
        page, card = console_reload(sid2 or sid)
        n_before = page.locator("#backups li:has(button)").count()
        item = page.locator("#backups li").filter(has=page.locator('a[href*="%s"]' % snap))
        if not item.count():
            item = page.locator("#backups li:has(button)").first
        item.get_by_role("button", name="Delete", exact=True).click()
        page.locator("dialog[open]").wait_for(timeout=10000)
        c.ok("the Delete dialog is titled 'Delete backup?' and its confirm button has the danger style",
             page.locator("dialog[open] h2").inner_text() == "Delete backup?" and danger_confirm(page))
        console_dialog(page)
        try:
            page.get_by_text("Backup deleted.", exact=True).wait_for(timeout=30000)
        except Exception:
            pass
        page.wait_for_timeout(1500)
        c.ok("the console shows 'Backup deleted.' after the delete", page.locator("#status").is_visible() and "Backup deleted." in page.locator("#status").inner_text(),
             page.locator("#status").inner_text())
        console_shot(page, "08b_console_deleted")
        left = {x.get("id") for x in snapshot_rows(alice)}
        c.ok("Delete removes the snapshot: it is gone from the list and the console shows one row less",
             snap not in left and page.locator("#backups li:has(button)").count() == n_before - 1,
             "rows %s -> %s, left=%s" % (n_before, page.locator("#backups li:has(button)").count(), sorted(left)))
    finally:
        L.run_in(alice, "default", "rm -f %s %s" % (marker, newer))


@check("09_console", "Human console at open_console")
def console(c):
    page, txt, img = chat("alice", "@@call open_console {}", tools=False, extra_tools=["termiplus_workspaces"], shot="09_open_console")
    hrefs = page.evaluate("[...document.querySelectorAll('#messages-container a')].map(a => a.href)")
    url = [h for h in hrefs if "desk.test/ui" in h]
    c.ok("the plugin's open_console returns the console URL (a link in the chat)", bool(url), "%s %s" % (hrefs[:4], done_text(txt)[:200]))
    page.close()
    ctx, _ = login("alice")
    cp = ctx.browser.new_context(ignore_https_errors=True, viewport={"width": 1400, "height": 1000}, locale="en-US")
    page = cp.new_page()
    page.goto("https://desk.test/ui/")
    page.wait_for_url("**/realms/termiplus/**", timeout=30000)
    page.fill("#username", "alice"); page.fill("#password", L.PASSWORDS["alice"]); page.click("#kc-login")
    page.wait_for_url("https://desk.test/**", timeout=60000)
    page.wait_for_timeout(4000)
    img = console_shot(page, "09_console")
    body = page.locator("body").inner_text()
    c.ok("the console shows no US-style date (m/d/yyyy)", not US_DATE.search(body), body[:200])
    c.ok("the console opens after SSO and shows alice's workspaces/sessions", "Termiplus" in body or "termiplus" in body or "Workspace" in body, body[:300] + " " + str(img))
    code, d, _ = L.http("GET", "https://desk.test/ui/api/me", None, {"Cookie": "; ".join("%s=%s" % (k["name"], k["value"]) for k in cp.cookies())}, raw=True)
    c.ok("console links alice to her Open WebUI id", b'"linked":true' in d.replace(b" ", b""), d[:200])
    cp.close()


@check("10_normal_user", "Normal user: no persist/admin rights; the server refuses, not just the UI")
def normal_user(c):
    bob, alice, root = uid("bob"), uid("alice"), uid("root")
    code, res = L.mcp("bob", bob, "request_session", {"workspace": "default", "persistent": True}, confirmed=True)
    c.ok("bob requesting a persistent session is forbidden (-32003)", code == -32003, "%s %s" % (code, res))
    for tool, args in (("set_entitlements", {"default": "allow", "workspaces": {}}), ("get_audit_log", {}), ("get_network_policy", {}),
                       ("manage_user", {"action": "list"}), ("manage_group", {"action": "list"})):
        code, res = L.mcp("bob", bob, tool, args)
        c.ok("bob calling admin tool %s is refused" % tool, code in (-32003, -32602, -32601, -32000) or code == "tool-error", "%s %s" % (code, str(res)[:150]))
    code, res = L.mcp("alice", alice, "set_entitlements", {"default": "allow", "workspaces": {}})
    c.ok("alice (persist, not admin) cannot set entitlements either", code is not None, "%s %s" % (code, str(res)[:150]))
    code, res = L.mcp("root", root, "get_audit_log", {})
    c.ok("admin tools are not reachable over MCP even for the admin (human console only)", code == -32003, "%s %s" % (code, str(res)[:120]))
    same = {"default": "allow", "workspaces": {}}
    code, text = console_api("root", "PUT", "admin/entitlements", same)
    c.ok("control: the admin's console session can save entitlements (200)", code == 200, "%s %s" % (code, text[:150]))
    for user in ("bob", "alice"):
        code, text = console_api(user, "PUT", "admin/entitlements", same)
        c.ok("%s's console session cannot save entitlements: the server answers 403" % user, code == 403, "%s %s" % (code, text[:150]))
        code, text = console_api(user, "GET", "admin/audit")
        c.ok("%s's console session cannot read the audit log (403)" % user, code == 403, "%s %s" % (code, text[:150]))
    code, text = console_api("bob", "POST", "sessions", {"workspace": "default", "persistent": True})
    c.ok("bob cannot request a persistent session through the console either (403)", code == 403, "%s %s" % (code, text[:150]))
    # The model route as bob: only the entry tool is offered, panel loads.
    n0 = len(stub_log())
    page, txt, img = chat("bob", "@@call open_workspaces {}", shot="10_bob_panel")
    offered = sorted({o for r in stub_log()[n0:] for o in r["offered"] if o.startswith("termiplus_")})
    c.ok("bob's chat offers only open_workspaces", offered == ["termiplus_open_workspaces"], offered)
    c.ok("bob's panel call works", "STUB-DONE" in txt, done_text(txt)[:200])
    page.close()
    # Without the plugin key a token alone is not accepted as an Open WebUI identity.
    code, res = L.mcp("bob", bob, "list_sessions", key=False)
    c.ok("a valid token without the plugin key cannot name an Open WebUI user", code is not None or (isinstance(res, dict) and False), "%s %s" % (code, str(res)[:150]))


@check("11_policies", "Policies: invalid locale, keyboard and record values are refused at startup")
def policies(c):
    # Invalid values: the gateway refuses to start, with a message naming the policy and field.
    bad = {
        "locale": ('{"default":{"runtime":"%s","memory_mb":512,"cpus":1,"pids":256},"x":{"runtime":"%s","memory_mb":512,"cpus":1,"pids":256,"locale":"de_DE"}}', "locale must look like"),
        "keyboard": ('{"default":{"runtime":"%s","memory_mb":512,"cpus":1,"pids":256},"x":{"runtime":"%s","memory_mb":512,"cpus":1,"pids":256,"desktop":true,"keyboard":"DE;x"}}', "keyboard must be"),
        "record without desktop": ('{"default":{"runtime":"%s","memory_mb":512,"cpus":1,"pids":256},"x":{"runtime":"%s","memory_mb":512,"cpus":1,"pids":256,"record":true}}', "need desktop"),
    }
    import os
    rt = os.environ.get("RUNTIME", "sysbox-runc")
    for name, (doc, expect) in bad.items():
        path = "%s/bad-policies.json" % L.OUT
        open(path, "w").write(doc % (rt, rt))
        rc, out = L.sh(["docker", "run", "--rm", "--network", "none", "-v", "%s:/p.json:ro" % path.replace(L.OUT, os.environ.get("OWUI_E2E_STATE", "/var/tmp/owui-e2e") + "/artifacts"),
                        "-e", "POLICIES_FILE=/p.json", "-e", "GATEWAY_API_KEY=" + "a" * 40, "-e", "KEY_SECRET=" + "b" * 40,
                        "-e", "TERMINAL_IMAGE=x", "ghcr.io/leon2003m/termiplus-gateway:" + os.environ.get("E2E_TAG", "it")])
        c.ok("invalid %s is refused at startup with a clear message" % name, rc != 0 and expect in out, "rc=%s %s" % (rc, out[-200:]))


@check("12_firewall", "Firewall allow/deny from a workspace (inside the VM only)")
def firewall(c):
    alice = uid("alice")
    page, txt, img = chat("alice", run_cmd_script(
        "echo PUBLIC=$(curl -sS -m 10 -o /dev/null -w '%{http_code}' https://example.com 2>&1); "
        "echo OWUI=$(curl -s -m 5 -o /dev/null -w '%{http_code}' http://open-webui:8080/health); "
        "echo STUB=$(curl -s -m 5 -o /dev/null -w '%{http_code}' http://stub:9000/); "
        "echo GATEWAYIP=$(curl -s -m 5 -o /dev/null -w '%{http_code}' http://172.30.0.2:8080/health); "
        "echo KEYCLOAK=$(curl -s -m 5 -o /dev/null -w '%{http_code}' http://keycloak:8080/); "
        "echo HOSTBR=$(curl -s -m 5 -o /dev/null -w '%{http_code}' http://172.30.0.1:22/)", wait=120),
        terminal="Desktop", tools=False, shot="12_firewall")
    out = term_out(txt)
    m = dict(re.findall(r"(\w+)=(\d+)", out))
    c.ok("allow: a public destination is reachable from the workspace", m.get("PUBLIC", "000") not in ("000",), out[-400:])
    for name in ("OWUI", "STUB", "KEYCLOAK"):
        c.ok("deny: %s on the Open WebUI network is unreachable (000)" % name, m.get(name) == "000", out[-400:])
    c.ok("deny: the sandbox bridge's host address is unreachable", m.get("HOSTBR") == "000", out[-400:])
    c.ok("deny: the gateway's sandbox address does not serve the workspace", m.get("GATEWAYIP") in ("000", "401", "403"), out[-400:])
    page.close()


@check("07_desktop_tab", "Open WebUI desktop tab: screenshot, file browser, port list, blocked port proxy, Kate")
def desktop_tab(c):
    alice = uid("alice")
    page, txt, img = chat("alice", run_cmd_script("echo seed > ~/e2e-seed.txt; echo ok"), terminal="Desktop", tools=False)
    if not page.get_by_role("button", name="New tab").count():
        page.get_by_role("button", name="Tabs").first.click()
    # OWUI 0.13.5 no longer opens the file browser by itself: open it from New tab -> Files.
    browser = page.locator('[aria-label="File browser"]')
    if not browser.count():
        page.get_by_role("button", name="New tab").click()
        page.wait_for_timeout(600)
        page.get_by_text("Files", exact=True).last.click()
        try:
            browser.first.wait_for(timeout=20000)
        except Exception:
            pass
    try:
        page.get_by_text("AGENTS.md").first.wait_for(timeout=20000)
    except Exception:
        pass
    page.wait_for_timeout(1500)
    body = page.locator("body").inner_text()
    c.ok("file browser tab lists the home directory (AGENTS.md, e2e-seed.txt)", "AGENTS.md" in body and "e2e-seed.txt" in body, L.shot(page, "07_files") + " " + body[-200:])
    page.get_by_role("button", name="New tab").click()
    page.wait_for_timeout(600)
    page.get_by_text("Desktop", exact=True).last.click()
    # The desktop canvas lives in the panel iframe; hidden xterm canvases
    # from the terminal tab must not match.
    def desktop_canvas():
        for fr in page.frames:
            loc = fr.locator("canvas:not([class*='xterm'])")
            for i in range(loc.count()):
                if loc.nth(i).is_visible():
                    return loc.nth(i)
        return None
    try:
        canvas = None
        for _ in range(60):
            canvas = desktop_canvas()
            if canvas is not None:
                break
            page.wait_for_timeout(1000)
        if canvas is None:
            raise RuntimeError("no visible non-xterm canvas in page or frames")
        page.wait_for_timeout(8000)
        png = canvas.screenshot()
        import zlib
        distinct = len(set(png[i:i + 3] for i in range(100, min(len(png), 20000), 3)))
        c.ok("Desktop tab shows a live desktop (canvas, non-blank)", len(png) > 3000 and distinct > 50, "png=%d bytes %s" % (len(png), L.shot(page, "07_desktop")))
    except Exception as e:
        c.ok("Desktop tab shows a live desktop (canvas, non-blank)", False, "%s %s" % (e, L.shot(page, "07_desktop_fail")))
    # Kate launches in the shared desktop.
    out = L.run_in(alice, "default", "p=$(pgrep -o -x xfce4-session); export $(tr '\\0' '\\n' < /proc/$p/environ | grep -E '^(DISPLAY|XAUTHORITY)=' | xargs); (nohup kate >/tmp/kate.log 2>&1 &); sleep 10; pgrep -a kate | head -2; tail -3 /tmp/kate.log")
    c.ok("Kate launches on the desktop and keeps running", "kate" in out, out[:300])
    page.wait_for_timeout(3000)
    c.ok("screenshot with Kate open", bool(L.shot(page, "07_desktop_kate")), "")
    page.close()
    # A listening app: Open WebUI lists the port but does not proxy it.
    L.run_in(alice, "default", "pkill -f 'http.server 301[7]'; echo preview-ok > /tmp/index.html; echo ready")
    # As a model's run_command would: the app is a child of Open Terminal's process, so /ports finds it.
    L.native(alice, "default", "execute?wait=0", "POST", {"command": "cd /tmp && python3 -m http.server 3017 --bind 127.0.0.1"}, session="saved-chat")
    time.sleep(4)
    page = fresh_page("alice")
    L.open_app(page)
    code, d = L.page_api(page, "GET", "/api/v1/machines/tp-default/ports")
    c.ok("Open WebUI's /ports lists the running app", code == 200 and "3017" in json.dumps(d), "%s %s" % (code, str(d)[:200]))
    # Open WebUI 0.14 opens a machine's ports only in the machine's own Browser,
    # never on its own origin.
    code, d = L.page_api(page, "GET", "/api/v1/machines/tp-default/proxy/3017/")
    c.ok("Open WebUI refuses to proxy the app port (403 'Path not allowed')", code == 403 and "Path not allowed" in json.dumps(d), "%s %s" % (code, str(d)[:150]))
    # Test-only oracle: the 403 above is Open WebUI's, the app itself answers.
    code, d, _ = L.native(alice, "default", "proxy/3017/", raw=True)
    c.ok("the app answers on the gateway's own route (test oracle)", code == 200 and b"preview-ok" in d, "%s %s" % (code, d[:150]))
    page.close()


def cold_run(c, timeout_s, stress=False):
    """Restart every service as after a host reboot (no workspace containers), then the
    first chat of a user with a terminal. Returns a dict of what was observed.
    timeout_s is AIOHTTP_CLIENT_TIMEOUT_TOOL_SERVER_DATA, or "stock" to leave it unset
    as a stock Open WebUI does (10 s tool-server data, 60 s terminal machine calls).
    A number also sets the machine-call timeout, so "10" would test a setting that
    neither a stock Open WebUI nor the documented deployment uses."""
    import datetime
    t_start = time.time()
    since = datetime.datetime.fromtimestamp(t_start - 2, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S")
    tag = "%s%s" % (timeout_s if timeout_s == "stock" else "t%d" % timeout_s, "_stress" if stress else "")
    L.op("stack-restart", env={"OWUI_TOOL_TIMEOUT": str(timeout_s), "COLD_STRESS": "1" if stress else "0"})
    t_up = time.time()
    # The first user signs in (Keycloak may still be settling) and starts a chat.
    for _ in range(120):  # Keycloak is a JVM: it may still be starting
        if L.http("GET", L.SSO + "/realms/termiplus/.well-known/openid-configuration")[0] == 200:
            break
        time.sleep(2)
    t_kc = time.time()
    for attempt in range(3):
        try:
            ctx, _ = L.sso_login(S["browser"], "alice", timeout=240)
            break
        except Exception:
            if attempt == 2:
                raise
            time.sleep(5)
    t_login = time.time()
    page = ctx.new_page()
    page.goto(L.CHAT + "/?models=stub")
    page.wait_for_selector("#chat-input", timeout=60000)
    L.remember_terminal(page, "tp-default")
    page.goto(L.CHAT + "/?models=stub")
    page.wait_for_selector("#chat-input", timeout=60000)
    page.wait_for_timeout(800)
    t_chat0 = time.time()
    txt = L.send(page, run_cmd_script("echo COLD-OK-$((20+22))"), timeout=150)
    t_done = time.time()
    img = L.shot(page, "04_cold_first_chat_%s" % tag)
    gw = L.sh("docker logs -t --since %s %s-gateway-1 2>&1 | grep -E 'created|started|ensure|proxy|no longer' | tail -12" % (since, L.PROJECT))[1]
    ow = L.sh("docker logs -t --since %s tp-owui 2>&1 | grep -i -E 'terminal|timed out|Timeout|spec' | grep -v 'version.json' | tail -12" % since)[1]
    open("%s/cold_%s.log" % (L.OUT, tag), "w").write("gateway:\n%s\n\nopen-webui:\n%s\n" % (gw, ow))
    ctx.close()
    ok = "COLD-OK-42" in txt
    bad = re.findall(r"[^\n]*(?:unavailable|no available tools|not found|Failed|failed)[^\n]*", txt)
    return {"ok": ok, "bad": bad[:3], "stack_up_s": round(t_up - t_start, 1), "login_s": round(t_login - t_up, 1), "keycloak_ready_s": round(t_kc - t_up, 1),
            "first_chat_s": round(t_done - t_chat0, 1), "img": img, "gateway": gw, "owui": ow, "tail": done_text(txt)[:200]}


@check("04_cold_start", "First chat after a cold stack: no 'Terminal unavailable'; spec-sandbox timing")
def cold_start(c):
    res = {}
    # Stock Open WebUI timeouts and the documented deployment setting (60 s).
    for t, stress in (("stock", False), (60, False), ("stock", True), (60, True)):
        label = "%s%s" % ("stock Open WebUI timeouts" if t == "stock" else "%ds" % t, ", cold cache + busy CPUs" if stress else "")
        res[(t, stress)] = cold_run(c, t, stress)
        r = res[(t, stress)]
        c.note("[%s] stack restart %.1fs, SSO login %.1fs (Keycloak ready after %.1fs), first chat with terminal %.1fs, ok=%s, errors=%s" % (
            label, r["stack_up_s"], r["login_s"], r["keycloak_ready_s"], r["first_chat_s"], r["ok"], r["bad"]))
        c.note("  gateway: %s" % r["gateway"].replace("\n", " | ")[:700])
        c.note("  open-webui: %s" % r["owui"].replace("\n", " | ")[:700])
        c.ok("[%s] the first chat after a cold stack starts its terminal (no 'Terminal unavailable')" % label,
             r["ok"] and not r["bad"], "first chat %.1fs; %s %s" % (r["first_chat_s"], r["tail"], r["img"]))
        if stress:
            time.sleep(60)  # let the burners end before the next run
    S["ctx-alice"] = None
    S.pop("ctx-alice")
    S.pop("con-alice", None)
    # Leave the stack as the other checks expect it (60 s).


@check("13_mcp_transport", "MCP responses through oauth2-proxy arrive complete (backs the panel's 'MCP app request failed')")
def mcp_transport(c):
    import http.client as hc
    tok = L.kc_token("alice")
    ids = uid("alice")
    bad, n, kinds = 0, int(os.environ.get("TRANSPORT_N", "3000")), {}
    since = L.sh("date -u +%Y-%m-%dT%H:%M:%S")[1].strip()
    fails = []
    for i in range(n):
        try:
            con = hc.HTTPConnection("mcp-auth", 4180, timeout=30)
            con.request("POST", "/", json.dumps({"jsonrpc": "2.0", "id": 1, "method": "resources/read", "params": {"uri": "ui://termiplus/workspaces"}}),
                        {"Authorization": "Bearer " + tok, "X-Termiplus-Owui-Key": L.PLUGIN_KEY, "X-Termiplus-Owui-User": ids, "Content-Type": "application/json"})
            r = con.getresponse()
            body = r.read()
            json.loads(body)
            if i == 0:
                c.note("resources/read: HTTP %s, %s bytes, Content-Length=%s, Transfer-Encoding=%s" % (r.status, len(body), r.getheader("Content-Length"), r.getheader("Transfer-Encoding")))
        except Exception as e:
            bad += 1
            kinds[type(e).__name__] = kinds.get(type(e).__name__, 0) + 1
            if len(fails) < 5:
                fails.append("#%d %s: %s" % (i, type(e).__name__, e))
    logs = ""
    if bad:
        # What the front, the proxy and the MCP server really logged during the loop.
        logs = L.sh("for s in mcp-auth mcp-oidc mcp; do docker logs -t --since %s %s-$s-1 2>&1 | grep -i -E 'error|closed|broken|reset|EOF|panic|timeout' | tail -8 | sed \"s/^/$s: /\"; done" % (since, L.PROJECT))[1].strip()
    c.ok("%d sequential resources/read calls (16 KB) through mcp-auth all arrive complete" % n, bad == 0,
         "%d of %d truncated %s; %s; logs: %s" % (bad, n, kinds, "; ".join(fails), logs or "(none)"))


CONSOLE_URL = "https://desk.test/ui/"


def default_cid(alice):
    """Docker id of alice's persistent default container ('' when none)."""
    pc = [x for x in L.containers_of(alice) if x["policy"] == "default"]
    return L.sh("docker inspect -f '{{.Id}}' %s" % pc[0]["name"])[1].strip() if pc else ""


def console_default_session():
    """Session id of alice's persistent default workspace as the console lists it."""
    code, text = console_api("alice", "GET", "sessions")
    try:
        rows = as_list(json.loads(text), "sessions")
    except ValueError:
        return None
    return next((x.get("session_id") for x in rows if x.get("workspace") == "default" and x.get("persistent")), None)


def console_reload(sid):
    """Reload the console; returns (page, alice's session card for sid)."""
    page = console_page("alice")
    page.goto(CONSOLE_URL)
    card = page.locator('li.session-card[data-session="%s"]' % sid)
    card.wait_for(timeout=30000)
    page.wait_for_timeout(1000)
    return page, card


def console_dialog(page, accept=True):
    """Answer the console's own dialog (ui/app.js ask(): a Cancel button and a submit button)."""
    dlg = page.locator("dialog[open]")
    dlg.wait_for(timeout=10000)
    dlg.locator("button[type=submit]" if accept else "button:has-text('Cancel')").first.click()


US_DATE = re.compile(r"\b\d{1,2}/\d{1,2}/\d{4}\b")


def console_shot(page, name):
    """Full-page screenshot of the console (it scrolls), after the desktop previews had time to paint."""
    try:
        page.wait_for_function("""() => [...document.querySelectorAll('.desktop-preview')].every(
            b => b.classList.contains('has-preview') || /Stopped|unavailable/.test(b.textContent))""", timeout=40000)
    except Exception:
        pass
    page.evaluate("window.scrollTo(0, 0)")
    black = page.evaluate("""() => [...document.querySelectorAll('.desktop-preview img')].filter(i => !i.hidden && i.complete && i.naturalWidth > 0).filter(i => {
        const c = document.createElement('canvas'); c.width = Math.min(i.naturalWidth, 64); c.height = Math.min(i.naturalHeight, 40);
        const x = c.getContext('2d'); x.drawImage(i, 0, 0, c.width, c.height);
        const d = x.getImageData(0, 0, c.width, c.height).data; let bright = 0;
        for (let k = 0; k < d.length; k += 4) if (d[k] > 16 || d[k + 1] > 16 || d[k + 2] > 16) bright++;
        return bright * 100 < (d.length / 4) * 1; }).length""")
    assert black == 0, "console_shot %s: %d desktop preview(s) are solid black" % (name, black)
    return L.shot(page, name, full=True)


def danger_confirm(page):
    """True when the open dialog's submit button has the danger style (class and a red fill)."""
    return page.evaluate("""() => { const b = document.querySelector('dialog[open] button[type=submit]');
        if (!b) return false; const c = getComputedStyle(b).backgroundColor.match(/\\d+/g).map(Number);
        return b.classList.contains('danger') && c[0] > c[1] + 50 && c[0] > c[2] + 50; }""")


def is_home_remove(text, want):
    return ('"home_remove":%s' % ("true" if want else "false")) in text.replace(" ", "")


@check("14_console_actions", "Console Reset/Wipe-home buttons and the panel's console fallback after a failed Restart")
def console_actions(c):
    alice = uid("alice")
    marker = "~/e2e-14-marker.txt"
    L.mcp("alice", alice, "open_workspaces")  # links alice's sign-in to her Open WebUI id (the console needs it)
    out = L.run_in(alice, "default", "echo keep-14 > %s && cat %s" % (marker, marker))
    c.ok("a persistent default workspace is running with a marker file in the home", "keep-14" in out, out[:200])
    sid = console_default_session()
    c.ok("the console lists alice's persistent default session", bool(sid), sid)
    if not sid:
        return
    try:
        # 1. Console Reset (the console's restart: fresh container, home kept)
        cid0 = default_cid(alice)
        page, card = console_reload(sid)
        reset = card.get_by_role("button", name="Reset", exact=True)
        c.ok("the console offers Reset for the session", reset.count() == 1)
        reset.click()
        console_dialog(page)
        try:
            page.get_by_text("Reset Desktop.", exact=True).wait_for(timeout=120000)
        except Exception:
            pass
        console_shot(page, "14_console_reset")
        c.ok("console Reset shows 'Reset Desktop.' in the visible status", page.locator("#status").is_visible() and "Reset Desktop." in page.locator("#status").inner_text())
        out = L.run_in(alice, "default", "cat %s" % marker)
        cid1 = default_cid(alice)
        c.ok("console Reset: new container, home marker survives", bool(cid0) and bool(cid1) and cid1 != cid0 and "keep-14" in out,
             "%s -> %s; %s" % (cid0[:12], cid1[:12], out[:100]))

        # 2. Wipe home: absent by default, offered with ALLOW_HOME_REMOVE=1 (never confirmed here; 03b wipes)
        code, text = console_api("alice", "GET", "me")
        page, card = console_reload(sid)
        c.ok("default: /me says home_remove=false and the console has no Wipe home button",
             is_home_remove(text, False) and card.get_by_role("button", name="Wipe home").count() == 0, text[:200])
        code, text = console_api("alice", "POST", "sessions/%s/wipe-home" % sid)
        c.ok("default: the wipe-home route is not there (404)", code == 404, "%s %s" % (code, text[:200]))
        L.op("home-remove", "on")
        try:
            L.run_in(alice, "default", "echo keep-14 > %s; cat %s" % (marker, marker))
            sid = console_default_session() or sid
            code, text = console_api("alice", "GET", "me")
            page, card = console_reload(sid)
            wipe = card.get_by_role("button", name="Wipe home")
            c.ok("opt-in: /me says home_remove=true and the console offers Wipe home", is_home_remove(text, True) and wipe.count() == 1, text[:200])
            console_shot(page, "14_console_wipe_offered")
            snaps0 = count_snaps(alice)
            wipe.click()
            page.locator("dialog[open]").wait_for(timeout=10000)
            c.ok("the Wipe home dialog is titled 'Wipe home?' and its confirm button has the danger style",
                 page.locator("dialog[open] h2").inner_text() == "Wipe home?" and danger_confirm(page))
            console_dialog(page, accept=False)
            page.wait_for_timeout(1500)
            out = L.run_in(alice, "default", "cat %s" % marker)
            snaps1 = count_snaps(alice)
            c.ok("opt-in: cancelling the Wipe home dialog changes nothing (home intact, no snapshot)",
                 "keep-14" in out and snaps1 == snaps0, "%s snapshots %s -> %s" % (out[:100], snaps0, snaps1))
        finally:
            L.op("home-remove", "off")
        code, text = console_api("alice", "GET", "me")
        c.ok("the stack is back to the default (home_remove=false)", is_home_remove(text, False), text[:200])

        # 3. Panel: Restart fails in a host that masks the confirmation, and the panel points at the console
        sid = console_default_session() or sid
        L.run_in(alice, "default", "echo keep-14 > %s; cat %s" % (marker, marker))
        cid2 = default_cid(alice)
        page, txt, _ = chat("alice", "@@call open_workspaces {}")
        f = panel_frame(page)
        row = f.locator("div.row").filter(has=f.get_by_text("Desktop", exact=True))
        # The label changes to "Confirm restart" once armed, so match both states.
        restart = row.get_by_role("button", name=re.compile(r"^(confirm )?restart$", re.I)).first
        restart.wait_for(timeout=20000)
        restart.click()  # arm
        page.wait_for_timeout(500)
        armed = restart.inner_text()
        c.ok("the panel's Restart arms first (label reads Confirm restart)", "confirm" in armed.lower(), armed)
        restart.click()  # confirm in the panel
        dlg = host_dialog(page)
        c.ok("the host asks before the panel's Restart (Tool call dialog naming reset_workspace)", "reset_workspace" in dlg, dlg[-200:])
        # The one Open console button of the panel header is the fallback; the
        # status line says the chat cannot confirm when the host masked it.
        masked = False
        for _ in range(30):
            if "management console" in f.locator("#status").inner_text():
                masked = True
                break
            page.wait_for_timeout(1000)
        fallback = f.get_by_role("button", name="Open console")
        page.wait_for_timeout(2000)
        L.shot(page, "14_panel_restart")
        cid3 = default_cid(alice)
        if masked:
            c.ok("host masked the confirmation: the panel points at the console and offers Open console once",
                 fallback.count() == 1 and "management console" in f.locator("#status").inner_text(), f.locator("#status").inner_text())
            c.ok("nothing was restarted without a confirmation the server accepts", cid3 == cid2, "%s -> %s" % (cid2[:12], cid3[:12]))
            try:
                with page.expect_popup(timeout=10000) as pop:
                    fallback.click()
                tab = pop.value
                tab.wait_for_url(re.compile(r"desk\.test|/realms/termiplus"), timeout=20000)
                c.ok("'Open console' opens the console (desk.test, possibly through the sign-in)", True, tab.url)
                tab.close()
            except Exception as e:
                c.note("the host opened no new tab for 'Open console' (%s); checking the URL the server gives the panel" % str(e)[:100])
                code, res = L.mcp("alice", alice, "open_workspaces")
                c.ok("the panel's console_url points at the console", isinstance(res, dict) and res.get("console_url") == CONSOLE_URL, str(res)[:200])
            # following the link: the person confirms there and the action works
            code, text = console_api("alice", "POST", "sessions/%s/reset" % sid)
            out = L.run_in(alice, "default", "cat %s" % marker)
            cid4 = default_cid(alice)
            c.ok("the same action in the console works (new container, home kept)",
                 code == 200 and cid4 != cid2 and "keep-14" in out, "%s %s -> %s %s" % (code, cid2[:12], cid4[:12], out[:80]))
        else:
            c.note("Open WebUI did not mask the panel's confirmation: Restart ran in the panel (the host passes _meta now)")
            out = L.run_in(alice, "default", "cat %s" % marker)
            c.ok("panel Restart succeeded: new container, home kept", cid3 != cid2 and "keep-14" in out,
                 "%s -> %s %s %s" % (cid2[:12], cid3[:12], out[:80], f.locator("#status").inner_text()))
        page.close()
    finally:
        L.run_in(alice, "default", "rm -f %s" % marker)


@check("20_offboarding", "Removing a user: Keycloak ends the console and MCP, Open WebUI grants end the native connection")
def offboarding(c):
    """The steps of docs/deploy-alpha.md, "Remove the access of a user", for bob."""
    def kc(cmd):
        # The container has the bootstrap password in its environment.
        rc, out = L.sh(["docker", "exec", L.PROJECT + "-keycloak-1", "sh", "-c",
                        "K=/opt/keycloak/bin/kcadm.sh; KC_CLI_PASSWORD=$KC_BOOTSTRAP_ADMIN_PASSWORD $K config credentials "
                        "--server http://localhost:8080 --realm master --user admin >/dev/null 2>&1; " + cmd])
        if rc:
            raise RuntimeError("kcadm: " + out[-300:])
        return out

    def native(user):
        page = fresh_page(user)
        L.open_app(page)
        code, d = L.page_api(page, "GET", "/api/v1/machines/tp-default/files/cwd")
        page.close()
        return code, str(d)[:150]

    login("alice")
    code, d = native("bob")
    c.ok("control: bob uses the native connection", code == 200, "%s %s" % (code, d))
    bob_id = kc("$K get users -r termiplus -q username=bob -q exact=true --fields id --format csv --noquotes").split()[-1]
    tok = L.admin_token()
    try:
        kc("$K update users/%s -r termiplus -s enabled=false" % bob_id)
        try:
            L.kc_token("bob")
            refused = False
        except RuntimeError as e:
            refused = "disabled" in str(e)
        c.ok("a disabled user gets no token for the MCP tools", refused)
        ctx = S["browser"].new_context(ignore_https_errors=True)
        page = ctx.new_page()
        page.goto("https://desk.test/ui/")
        page.wait_for_url("**/realms/termiplus/**", timeout=30000)
        page.fill("#username", "bob"); page.fill("#password", L.PASSWORDS["bob"]); page.click("#kc-login")
        page.wait_for_timeout(3000)
        c.ok("a disabled user cannot sign in to the console", page.url.startswith(L.SSO), page.url[:100])
        ctx.close()
        code, d = native("bob")
        c.ok("as documented, Keycloak alone does not end the native connection", code == 200, "%s %s" % (code, d))
        grants = [{"principal_type": "user", "principal_id": uid("alice"), "permission": "read"}]
        L.register_connections(tok, mcp=False, grants=grants)
        code, d = native("bob")
        c.ok("without the access grant, Open WebUI refuses bob's native connection", code in (401, 403, 404), "%s %s" % (code, d))
        code, d = native("alice")
        c.ok("control: alice keeps her native connection", code == 200, "%s %s" % (code, d))
    finally:
        L.register_connections(tok, mcp=False)
        kc("$K update users/%s -r termiplus -s enabled=true" % bob_id)


def main():
    want = sys.argv[1:] or ORDER
    import os
    os.makedirs(L.OUT + "/shots", exist_ok=True)
    with sync_playwright() as p:
        S["browser"] = p.chromium.launch(args=["--no-sandbox"])
        try:
            for cid in ORDER:
                if cid in want or (cid == "00_bootstrap" and cid not in want and False):
                    run_check(cid)
        finally:
            S["browser"].close()
    print("\n==== summary")
    for r in RESULTS:
        print("%-8s %s" % (r["status"], r["title"]))
    return 1 if any(r["status"] == "FAIL" for r in RESULTS) else 0


if __name__ == "__main__":
    sys.exit(main())
