#!/usr/bin/env python3
"""Deterministic OpenAI-compatible stub model for the Open WebUI browser test.

Python standard library only. It serves /v1/models and streaming (or plain)
/v1/chat/completions and never calls a model. The last user message is a
script, one directive per line:

    @@call <tool name> <json arguments>

The script may sit inside a fenced code block (three backticks). The tests send
it that way: Open WebUI then shows the prompt as a code block and does not read
"$...$" in a shell command as math. Backticks and backslashes around a
directive are ignored.

Step N of the script is issued as a tool call once N tool results followed the
user message; after the last step the stub answers with a text that starts with
STUB-DONE, names itself as a test stub and shows the final tool result (the
command output of run_command in a code block, other JSON as indented JSON in
a code block, only the markdown links of a text that has links, other text as
written; after open_workspaces only one line, because the MCP App panel shows
the result), so a test can wait for it.
A user
message without directives gets "STUB-REPLY". Tool names are resolved against
the tools the request offers (exact, then a suffix match, so Open WebUI's
prefixing does not matter). If the model was never offered the tool, the stub
says so (STUB-NOTOOL) instead of calling it, which is how a test proves that a
tool is hidden from the model.

Every request is appended to /logs/stub.jsonl (offered tool names, step, what
was answered), so a test can inspect what the model was shown.
"""
import json
import os
import re
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = os.environ.get("STUB_LOG", "/logs/stub.jsonl")
MODEL = "stub"
CALL = re.compile(r"^\s*@@call\s+(\S+)\s*(\{.*\})?\s*$")
MDLINK = re.compile(r"\[[^\]\n]+\]\(https?://[^)\s]+\)")
_lock = threading.Lock()
_counter = [0]


def log(entry):
    entry["t"] = time.time()
    try:
        with _lock, open(LOG, "a") as f:
            f.write(json.dumps(entry) + "\n")
    except OSError:
        pass


def text_of(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "".join(p.get("text", "") for p in content if isinstance(p, dict) and p.get("type") == "text")
    return ""


def tool_names(req):
    out = []
    for t in req.get("tools") or []:
        fn = t.get("function") or {}
        if fn.get("name"):
            out.append(fn["name"])
    return out


# Tools Open WebUI calls itself to inject context; the stub never asked for them.
OWUI_HIDDEN = {"list_available_skills", "list_attached_knowledge", "recall_memories", "view_skill"}


def resolve(name, offered):
    if name in offered:
        return name
    for o in offered:
        if o.endswith("_" + name) or o.endswith("__" + name) or o.endswith("." + name) or o.endswith(":" + name):
            return o
    return None


def decide(req):
    """Return ("tool", name, args_json) or ("text", text)."""
    msgs = req.get("messages") or []
    users = [i for i, m in enumerate(msgs) if m.get("role") == "user"]
    if not users:
        return ("text", "STUB-REPLY")
    # The script is the last user message that carries directives; Open WebUI may
    # append its own user messages (an image from a screenshot tool, say) after it.
    scripted = [i for i in users if "@@call" in text_of(msgs[i].get("content"))]
    last_user = scripted[-1] if scripted else users[-1]
    prompt = text_of(msgs[last_user].get("content"))
    # Open WebUI's own task prompts (title, tags, follow-ups) get inert JSON.
    if "### Task:" in prompt:
        if "title" in prompt.lower():
            return ("text", '{"title": "E2E chat"}')
        if "follow" in prompt.lower():
            return ("text", '{"follow_ups": []}')
        if "tags" in prompt.lower():
            return ("text", '{"tags": ["e2e"]}')
        return ("text", "{}")
    calls = []
    for line in prompt.splitlines():
        m = CALL.match(line.strip().strip("`\\").strip())
        if m:
            calls.append((m.group(1), m.group(2) or "{}"))
    # Open WebUI 0.13.5+ appends hidden tool results of its own (the skill list,
    # memory recall) after the user message, sometimes without a matching
    # tool call. Count only results of tool calls whose name is one this
    # script asked for.
    offered = tool_names(req)
    wanted = {resolve(n, offered) or n for n, _ in calls}
    ours = set()
    for m in msgs[last_user + 1:]:
        for tc in m.get("tool_calls") or []:
            name = (tc.get("function") or {}).get("name")
            if name in wanted and name not in OWUI_HIDDEN:
                ours.add(tc.get("id"))
    tools = [m for m in msgs[last_user + 1:] if m.get("role") == "tool" and m.get("tool_call_id") in ours]
    step = len(tools)
    if not calls:
        return ("text", "STUB-REPLY")
    if step < len(calls):
        name, args = calls[step]
        real = resolve(name, tool_names(req))
        if real is None:
            return ("text", "STUB-NOTOOL Test stub: the model was not offered the tool %s.\n\nOffered tools:\n\n%s"
                    % (name, fence("\n".join(tool_names(req)) or "(none)")))
        return ("tool", real, args)
    last = text_of(tools[-1].get("content")) if tools else ""
    return ("text", answer(calls[-1][0], last))


def fence(text):
    """A fenced code block that the text cannot close early."""
    ticks = "```"
    while ticks in text:
        ticks += "`"
    return "%s\n%s\n%s" % (ticks, text.rstrip("\n"), ticks)


def parse_result(raw):
    """The tool result as a value: JSON (also JSON inside a JSON string), else the text."""
    value = raw
    for _ in range(2):
        if not isinstance(value, str):
            break
        try:
            value = json.loads(value)
        except ValueError:
            break
    return value


def command_output(value):
    """(output text, exit code) of a run_command result, or None for any other result."""
    if not isinstance(value, dict) or not isinstance(value.get("output"), list):
        return None
    parts = value["output"]
    if not all(isinstance(p, dict) and "data" in p for p in parts):
        return None
    code = next((value[k] for k in ("exit_code", "exitCode", "returncode") if k in value), None)
    return "".join(str(p["data"]) for p in parts), code


def answer(tool, raw):
    """The final answer: marker, a line that names the stub, then the result."""
    limit = 3000
    value = parse_result(raw)
    cmd = command_output(value)
    if cmd is not None:
        out, code = cmd
        head = "STUB-DONE Test stub: tool result of %s" % tool
        if len(out) > limit:
            out = out[:limit] + "\n... (cut)"
        return "%s\n\nCommand output:\n\n%s\n\nExit code: %s" % (head, fence(out or "(no output)"), "unknown" if code is None else code)
    head = "STUB-DONE Test stub: tool result of %s" % tool
    if tool.endswith("open_workspaces"):
        # An MCP App tool: the panel above the answer shows the result, as with a
        # real model. The raw JSON would only repeat it.
        return "%s. The panel above shows it." % head
    if isinstance(value, (dict, list)):
        body = json.dumps(value, indent=2, ensure_ascii=False)
        if len(body) > limit:
            body = body[:limit] + "\n... (cut)"
        return "%s\n\n%s" % (head, fence(body))
    # Plain text or markdown (for example the console link): show it as written,
    # so that links render as links.
    body = str(value)
    links = MDLINK.findall(body)
    if links:
        # A real model passes a link on and drops the instruction around it.
        return "%s\n\n%s" % (head, "\n\n".join(links))
    if len(body) > limit:
        body = body[:limit] + "\n... (cut)"
    return "%s\n\n%s" % (head, body)


def chunk(delta, finish=None):
    return {
        "id": "chatcmpl-stub", "object": "chat.completion.chunk", "created": int(time.time()), "model": MODEL,
        "choices": [{"index": 0, "delta": delta, "finish_reason": finish}],
    }


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):  # quiet
        pass

    def _json(self, code, obj):
        b = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self):
        if self.path.rstrip("/").endswith("/models"):
            self._json(200, {"object": "list", "data": [{"id": MODEL, "object": "model", "created": 0, "owned_by": "stub"}]})
        else:
            self._json(200, {"status": "ok"})

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        try:
            req = json.loads(self.rfile.read(n) or b"{}")
        except ValueError:
            return self._json(400, {"error": "bad json"})
        if not self.path.rstrip("/").endswith("/chat/completions"):
            return self._json(404, {"error": "not found"})
        d = decide(req)
        log({"offered": tool_names(req), "decision": d[:2] if d[0] == "tool" else ["text", d[1][:200]],
             "nmsgs": len(req.get("messages") or [])})
        stream = bool(req.get("stream"))
        if d[0] == "tool":
            with _lock:
                _counter[0] += 1
                cid = "call_%d" % _counter[0]
            message = {"role": "assistant", "content": None, "tool_calls": [
                {"id": cid, "type": "function", "function": {"name": d[1], "arguments": d[2]}}]}
            finish = "tool_calls"
            deltas = [chunk({"role": "assistant", "content": None, "tool_calls": [
                {"index": 0, "id": cid, "type": "function", "function": {"name": d[1], "arguments": d[2]}}]}),
                chunk({}, "tool_calls")]
        else:
            message = {"role": "assistant", "content": d[1]}
            finish = "stop"
            deltas = [chunk({"role": "assistant", "content": ""}), chunk({"content": d[1]}), chunk({}, "stop")]
        if not stream:
            return self._json(200, {"id": "chatcmpl-stub", "object": "chat.completion", "created": int(time.time()),
                                    "model": MODEL, "choices": [{"index": 0, "message": message, "finish_reason": finish}],
                                    "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Transfer-Encoding", "chunked")
        self.end_headers()
        body = b"".join(b"data: " + json.dumps(c).encode() + b"\n\n" for c in deltas) + b"data: [DONE]\n\n"
        self.wfile.write(("%x\r\n" % len(body)).encode() + body + b"\r\n0\r\n\r\n")
        self.wfile.flush()


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", 9000), H).serve_forever()
