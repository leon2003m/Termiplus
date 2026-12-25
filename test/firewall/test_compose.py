"""HARD-01: container hardening in every deploy/docker-compose*.yml.

CI has only the Python standard library, so a small parser below reads the
YAML subset these files use: block mappings and lists, flow lists and maps,
quoted scalars, anchors with `<<:` merges and the `!override`/`!reset` tags.
"""
import json
import re
from pathlib import Path
import unittest

DEPLOY = Path(__file__).resolve().parents[2] / "deploy"
KEY = re.compile(r"^([A-Za-z0-9_.<-]+|\"[^\"]*\"|'[^']*'):(?: (.*))?$")


def strip_comment(line):
    quote = None
    for i, ch in enumerate(line):
        if quote:
            if ch == quote:
                quote = None
        elif ch in "\"'":
            quote = ch
        elif ch == "#" and (i == 0 or line[i - 1] in " \t"):
            return line[:i].rstrip()
    return line.rstrip()


def split_top(text, sep):
    parts, depth, quote, cur = [], 0, None, ""
    for ch in text:
        if quote:
            quote = None if ch == quote else quote
        elif ch in "\"'":
            quote = ch
        elif ch in "[{":
            depth += 1
        elif ch in "]}":
            depth -= 1
        elif ch == sep and depth == 0:
            parts.append(cur)
            cur = ""
            continue
        cur += ch
    if cur.strip():
        parts.append(cur)
    return parts


def scalar(text):
    text = text.strip()
    for tag in ("!override", "!reset"):
        if text.startswith(tag):
            text = text[len(tag):].strip()
    if text.startswith("[") and text.endswith("]"):
        return [scalar(p) for p in split_top(text[1:-1], ",")]
    if text.startswith("{") and text.endswith("}"):
        out = {}
        for part in split_top(text[1:-1], ","):
            k, _, v = part.partition(":")
            out[scalar(k)] = scalar(v)
        return out
    if len(text) >= 2 and text[0] == text[-1] and text[0] in "\"'":
        return text[1:-1]
    return {"true": True, "false": False, "": None}.get(text, text)


class Parser:
    def __init__(self, text):
        self.lines = []
        for raw in text.splitlines():
            line = strip_comment(raw)
            if line.strip():
                self.lines.append((len(line) - len(line.lstrip(" ")), line.strip()))
        self.anchors = {}
        self.pos = 0

    def parse(self):
        return self.block(0)

    def block(self, indent):
        if self.lines[self.pos][1].startswith("- ") or self.lines[self.pos][1] == "-":
            return self.seq(indent)
        return self.mapping(indent)

    def seq(self, indent):
        out = []
        while self.pos < len(self.lines):
            ind, text = self.lines[self.pos]
            if ind != indent or not text.startswith("-"):
                break
            rest = text[1:].strip()
            if KEY.match(rest) and not rest[0] in "\"'":
                # "- key: value" opens a mapping indented past the dash
                self.lines[self.pos] = (indent + 2, rest)
                out.append(self.mapping(indent + 2))
            else:
                self.pos += 1
                out.append(scalar(rest))
        return out

    def value(self, raw, indent):
        anchor = None
        if raw.startswith("&"):
            anchor, _, raw = raw.partition(" ")
            anchor = anchor[1:]
        if raw.startswith("*"):
            val = self.anchors[raw[1:]]
        elif raw.strip() in ("", "!override", "!reset"):
            nxt = self.lines[self.pos] if self.pos < len(self.lines) else None
            val = self.block(nxt[0]) if nxt and nxt[0] > indent else None
        else:
            val = scalar(raw)
        if anchor:
            self.anchors[anchor] = val
        return val

    def mapping(self, indent):
        out, merged = {}, {}
        while self.pos < len(self.lines):
            ind, text = self.lines[self.pos]
            if ind != indent:
                if ind > indent:
                    raise ValueError("unexpected indent: " + text)
                break
            m = KEY.match(text)
            if not m:
                raise ValueError("not a mapping line: " + text)
            self.pos += 1
            key = scalar(m.group(1))
            val = self.value(m.group(2) or "", indent)
            if key == "<<":
                merged.update(val)
            else:
                out[key] = val
        return {**merged, **out}


def deep_merge(base, extra):
    for k, v in extra.items():
        if isinstance(v, dict) and isinstance(base.get(k), dict):
            deep_merge(base[k], v)
        elif isinstance(v, list) and isinstance(base.get(k), list):
            base[k] = base[k] + v
        else:
            base[k] = v
    return base


def as_list(v):
    if v is None:
        return []
    return list(v) if isinstance(v, (list, dict)) else [v]


# the base file first, as every deployment stacks it before its overlays
FILES = sorted(DEPLOY.glob("docker-compose*.yml"), key=lambda f: (f.name != "docker-compose.yml", f.name))
DOCS = {f.name: Parser(f.read_text()).parse() for f in FILES}
SERVICES, NETWORKS = {}, {}
for _doc in DOCS.values():
    for _name, _svc in (_doc.get("services") or {}).items():
        deep_merge(SERVICES.setdefault(_name, {}), json.loads(json.dumps(_svc)))
    for _name, _net in (_doc.get("networks") or {}).items():
        deep_merge(NETWORKS.setdefault(_name, {}), json.loads(json.dumps(_net or {})))
# services that run a container, as opposed to overrides of one
OWN = {n: s for n, s in SERVICES.items() if "image" in s or "build" in s}

# Stateful third-party images that need a writable root and start as their
# image's own user: keycloak (uid 1000) and postgres (drops root itself).
EXEMPT = {"keycloak": {"read_only", "user"}, "keycloak-db": {"read_only", "user"}}
CAP_ADD = {
    "dns-forwarder": ["NET_BIND_SERVICE"],
    "keycloak-db": ["CHOWN", "DAC_OVERRIDE", "FOWNER", "SETGID", "SETUID"],
}
INTERNAL = ["ot-control", "ot-mcp", "ot-mcp-auth", "ot-mcp-front", "ot-mcp-ui",
            "ot-mcp-kc", "kc-db", "ot-offline"]
# the only places a tag may replace or drop what the base file sets
TAGS = {("docker-compose.separate-vm.yml", "networks: !override"),
        ("docker-compose.separate-vm.yml", "owui: !reset {}")}
SIZE = re.compile(r"^(\d+(?:\.\d+)?)([bkmg]?)$", re.I)
LOOPBACK_PORT = re.compile(r"^(127\.0\.0\.1:|\$\{[A-Z_]+:-127\.0\.0\.1:[^}]*\}:)")


def positive(value, pattern):
    m = pattern.match(str(value).strip())
    return bool(m) and float(m.group(1)) > 0


CHECKS = {
    "read_only": lambda v: v is True,
    "cap_drop": lambda v: as_list(v) == ["ALL"],
    "no-new-privileges": lambda v: "no-new-privileges:true" in as_list(v),
    "user": lambda v: bool(v) and str(v).split(":")[0] not in ("0", "root"),
    "mem_limit": lambda v: positive(v, SIZE),
    "pids_limit": lambda v: positive(v, re.compile(r"^(\d+)$")),
    "cpus": lambda v: positive(v, re.compile(r"^(\d+(?:\.\d+)?)$")),
}
FIELD = {"no-new-privileges": "security_opt"}


def failed_checks(svc, only_present=False):
    failed = set()
    for name, ok in CHECKS.items():
        field = FIELD.get(name, name)
        if only_present and field not in svc:
            continue
        if not ok(svc.get(field)):
            failed.add(name)
    return failed


class ComposeHardening(unittest.TestCase):
    def test_parser_sees_every_file(self):
        self.assertGreaterEqual(len(FILES), 10)
        for name in ("sockproxy", "gateway", "mcp", "mcp-auth", "mcp-oidc", "desk-auth",
                     "dns-forwarder", "keycloak", "keycloak-db"):
            self.assertIn(name, OWN)
        # the anchor merge must reach the services that use it
        self.assertTrue(OWN["sockproxy"]["read_only"])
        self.assertEqual(OWN["gateway"]["cap_drop"], ["ALL"])

    def test_every_service_is_hardened(self):
        for name, svc in OWN.items():
            with self.subTest(service=name):
                self.assertEqual(failed_checks(svc), EXEMPT.get(name, set()))

    def test_overlays_never_weaken_a_service(self):
        # a later overlay replaces scalars, so each file must hold on its own
        for fname, doc in DOCS.items():
            for name, svc in (doc.get("services") or {}).items():
                with self.subTest(file=fname, service=name):
                    self.assertEqual(failed_checks(svc, only_present=True) - EXEMPT.get(name, set()), set())
            for line in (DEPLOY / fname).read_text().splitlines():
                code = strip_comment(line).strip()
                if "!override" in code or "!reset" in code:
                    self.assertIn((fname, code), TAGS)

    def test_limit_checks_refuse_unlimited_values(self):
        for value in ("0", "0m", "-1", "", None, "unlimited"):
            self.assertFalse(CHECKS["mem_limit"](value), value)
        for value in ("0", "-1", "", None, "64m"):
            self.assertFalse(CHECKS["pids_limit"](value), value)
        self.assertTrue(CHECKS["mem_limit"]("128m") and CHECKS["pids_limit"]("64"))

    def test_only_listed_services_add_capabilities(self):
        got = {n: as_list(s.get("cap_add")) for n, s in SERVICES.items() if s.get("cap_add")}
        self.assertEqual(got, CAP_ADD)

    def test_docker_socket_only_in_sockproxy(self):
        for fname, doc in DOCS.items():
            for name, svc in (doc.get("services") or {}).items():
                mounts = json.dumps(svc.get("volumes", [])) + json.dumps(svc.get("devices", []))
                if "docker.sock" in mounts:
                    self.assertEqual((fname, name), ("docker-compose.yml", "sockproxy"))
        self.assertIn("/var/run/docker.sock:/var/run/docker.sock", OWN["sockproxy"]["volumes"])

    def test_no_host_namespaces_or_privilege(self):
        for name, svc in SERVICES.items():
            with self.subTest(service=name):
                self.assertNotEqual(svc.get("privileged"), True)
                self.assertNotIn("devices", svc)
                for key in ("network_mode", "pid", "ipc", "userns_mode", "uts"):
                    self.assertNotEqual(str(svc.get(key, "")), "host", key)

    def test_published_ports_bind_loopback(self):
        seen = 0
        for fname, doc in DOCS.items():
            for name, svc in (doc.get("services") or {}).items():
                for port in as_list(svc.get("ports")):
                    seen += 1
                    with self.subTest(file=fname, service=name):
                        self.assertRegex(str(port), LOOPBACK_PORT)
                self.assertNotIn("expose", svc)
        self.assertGreaterEqual(seen, 3)

    def test_control_networks_are_internal(self):
        for net in INTERNAL:
            with self.subTest(network=net):
                self.assertIs(NETWORKS[net].get("internal"), True)

    def test_sandbox_bridges_isolate_workspaces(self):
        for net in ("ot-sandbox", "ot-offline"):
            opts = NETWORKS[net]["driver_opts"]
            self.assertEqual(opts["com.docker.network.bridge.enable_icc"], "false", net)
        self.assertEqual(as_list(SERVICES["sockproxy"]["networks"]), ["ot-control"])

    def test_mqtt_network_carries_only_the_gateway(self):
        # ot-mqtt reaches a broker on the LAN, so it cannot be internal; only
        # the gateway may sit on it, never the proxy or a sandbox service.
        members = {n for n, s in SERVICES.items() if "ot-mqtt" in as_list(s.get("networks"))}
        self.assertEqual(members, {"gateway"})

    def test_policy_runtimes_are_sandboxed(self):
        policies = json.loads((DEPLOY / "policies.json").read_text())
        self.assertTrue(policies)
        for name, policy in policies.items():
            self.assertIn(policy.get("runtime"), {"runsc", "sysbox-runc"}, name)


class EnvExample(unittest.TestCase):
    def test_lists_every_setting_with_its_default(self):
        used = {}
        for path in DEPLOY.glob("docker-compose*.yml"):
            for line in path.read_text().splitlines():
                for name, kind, value in re.findall(r"\$\{([A-Z0-9_]+)(?::?([-?])([^}]*))?\}", strip_comment(line)):
                    used.setdefault(name, set()).add(value if kind == "-" else "")
        example = dict(re.findall(r"^#([A-Z0-9_]+)=(.*)$", (DEPLOY / ".env.example").read_text(), re.M))
        self.assertEqual(sorted(example), sorted(used))
        for name, value in example.items():
            with self.subTest(setting=name):
                self.assertEqual({value}, used[name])


if __name__ == "__main__":
    unittest.main()
