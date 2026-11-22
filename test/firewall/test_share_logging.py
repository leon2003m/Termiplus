"""Static regression: share tokens must not land in the share proxy's logs.

A screen-share URL carries its bearer token in the path
(`/share/<token>/`) and the viewer polls it every five seconds. oauth2-proxy
logs every request URI by default, so `docker logs desk-stream-auth` held the
token of every viewed share (audit item OIDC-05). desk-stream-auth must keep
request logging off; auth events (no URI) stay on.
"""

import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
COMPOSE = ROOT / "deploy" / "docker-compose.desktop.yml"


def command(path, service):
    """Return the command args of one top level compose service."""
    args, current, in_cmd = [], None, False
    for line in path.read_text().splitlines():
        m = re.match(r"^  ([A-Za-z0-9_-]+):\s*$", line)
        if m:
            current, in_cmd = m.group(1), False
            continue
        if current != service:
            continue
        if re.match(r"^    command:\s*$", line):
            in_cmd = True
            continue
        if in_cmd:
            item = re.match(r"^      - (\S.*)$", line)
            if item:
                args.append(item.group(1).strip())
            elif re.match(r"^      #", line) or not line.strip():
                continue
            else:
                in_cmd = False
    return args


class ShareProxyLogging(unittest.TestCase):
    def test_request_logging_off(self):
        args = command(COMPOSE, "desk-stream-auth")
        self.assertIn("--upstream=http://mcp:8093/share/", args)
        values = [a for a in args if a.startswith("--request-logging")]
        self.assertEqual(values, ["--request-logging=false"])

    def test_no_uri_in_custom_formats(self):
        # A custom auth or standard log format must not reintroduce the URI.
        for a in command(COMPOSE, "desk-stream-auth"):
            if a.startswith(("--auth-logging-format", "--standard-logging-format")):
                self.assertNotIn("RequestURI", a)
                self.assertNotIn(".URL", a)


if __name__ == "__main__":
    unittest.main()
