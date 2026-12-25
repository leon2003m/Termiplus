"""Image build step: let Open Terminal's desktop size come from the environment.

Open Terminal hardcodes the screen size. Replace that one line in the installed,
root-owned router.py, and fail the build unless it is there exactly once. The
value is OPEN_TERMINAL_DESKTOP_SIZE, set by the gateway; a missing or malformed
one keeps upstream's 1280x800.
"""
from pathlib import Path
import py_compile
import sys

UPSTREAM = "WIDTH, HEIGHT = 1280, 800\n"
PATCHED = UPSTREAM + '''_size = __import__("re").fullmatch(r"([1-9][0-9]{2,3})x([1-9][0-9]{2,3})",
                                  os.environ.get("OPEN_TERMINAL_DESKTOP_SIZE", ""))
if (_size and 1024 <= int(_size[1]) <= 2560 and 720 <= int(_size[2]) <= 1600
        and int(_size[1]) % 2 == 0 and int(_size[2]) % 2 == 0):
    WIDTH, HEIGHT = int(_size[1]), int(_size[2])
'''


def patch(path):
    lines = path.read_text().splitlines(keepends=True)
    if lines.count(UPSTREAM) != 1 or "import os\n" not in lines[:lines.index(UPSTREAM)]:
        sys.exit(f"{path}: expected 'import os' and then exactly one {UPSTREAM.strip()!r}")
    if any("OPEN_TERMINAL_DESKTOP_SIZE" in line for line in lines):
        sys.exit(f"{path}: already patched, or upstream now reads the size itself")
    lines[lines.index(UPSTREAM)] = PATCHED
    path.write_text("".join(lines))
    py_compile.compile(str(path), doraise=True)


if __name__ == "__main__":
    patch(Path(sys.argv[1]))
