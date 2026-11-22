"""Static regression: the desktop oauth2-proxy sessions must expire and refresh.

oauth2-proxy v7 defaults to a 168h cookie and never refreshes it, so a user
removed from a group, or disabled in Keycloak, kept console and share access
for up to a week (audit item OIDC-01). Both cookie-session proxies must refresh
within minutes (the refresh re-reads the groups claim and fails for a disabled
user). Each refresh renews the cookie, so the absolute session limit is the
Keycloak realm's ssoSessionMaxLifespan, pinned here to a working day as well.
"""

import json
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
COMPOSE = ROOT / "deploy" / "docker-compose.desktop.yml"
REALM = ROOT / "deploy" / "keycloak" / "realm-termiplus.json.tmpl"
SERVICES = ("desk-auth", "desk-stream-auth")
MAX_REFRESH_S = 15 * 60
MAX_EXPIRE_S = 12 * 3600

_UNITS = {"s": 1, "m": 60, "h": 3600}


def duration(text):
    """Parse an oauth2-proxy (Go) duration such as 5m, 8h or 1h30m."""
    parts = re.findall(r"(\d+)([smh])", text)
    if not parts or "".join(n + u for n, u in parts) != text:
        raise ValueError(f"unsupported duration {text!r}")
    return sum(int(n) * _UNITS[u] for n, u in parts)


def service_commands(path):
    """Return {service: [command args]} from the compose file's top level services."""
    out, current, in_cmd = {}, None, False
    for line in path.read_text().splitlines():
        m = re.match(r"^  ([A-Za-z0-9_-]+):\s*$", line)
        if m:
            current, in_cmd = m.group(1), False
            out[current] = []
            continue
        if current is None:
            continue
        if re.match(r"^    command:\s*$", line):
            in_cmd = True
            continue
        if in_cmd:
            item = re.match(r"^      - (\S.*)$", line)
            if item:
                out[current].append(item.group(1).strip())
            elif re.match(r"^      #", line) or not line.strip():
                continue
            else:
                in_cmd = False
    return out


def flag(args, name):
    values = [a.split("=", 1)[1] for a in args if a.startswith(name + "=")]
    if len(values) != 1:
        raise AssertionError(f"{name} must be set exactly once, found {values}")
    return values[0]


class DesktopCookieLifetime(unittest.TestCase):
    def setUp(self):
        self.commands = service_commands(COMPOSE)

    def test_services_present(self):
        for svc in SERVICES:
            self.assertIn("--provider=oidc", self.commands.get(svc, []), svc)

    def test_refresh_and_expire_bounded(self):
        for svc in SERVICES:
            with self.subTest(service=svc):
                args = self.commands[svc]
                refresh = duration(flag(args, "--cookie-refresh"))
                expire = duration(flag(args, "--cookie-expire"))
                self.assertGreater(refresh, 0)
                self.assertLessEqual(refresh, MAX_REFRESH_S)
                self.assertLessEqual(expire, MAX_EXPIRE_S)
                # oauth2-proxy refuses to start unless refresh < expire.
                self.assertLess(refresh, expire)

    def test_realm_caps_session_age(self):
        # Refreshes renew the cookie; only the realm's SSO maximum ends an
        # active session. Keycloak's 10h default is not relied on.
        realm = json.loads(REALM.read_text())
        max_life = realm.get("ssoSessionMaxLifespan")
        idle = realm.get("ssoSessionIdleTimeout")
        self.assertIsInstance(max_life, int)
        self.assertIsInstance(idle, int)
        self.assertGreater(max_life, 0)
        self.assertLessEqual(max_life, MAX_EXPIRE_S)
        self.assertGreater(idle, MAX_REFRESH_S)
        self.assertLessEqual(idle, max_life)

    def test_duration_parser(self):
        self.assertEqual(duration("5m"), 300)
        self.assertEqual(duration("1h30m"), 5400)
        for bad in ("", "5", "5d", "-5m", "5m "):
            with self.assertRaises(ValueError):
                duration(bad)


if __name__ == "__main__":
    unittest.main()
