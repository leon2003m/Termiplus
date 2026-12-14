#!/usr/bin/env python3
"""Check the `path:line (Symbol)` citations in map/**/*.md against the source.

Format (as the cards use it):
  `internal/pkg/file.go:12` (Symbol)       a line
  `internal/pkg/file.go:12-30` (Symbol)    a range
  `:40` (Other), `:50-60` (A, B)           same file as the last path on the line
A parenthesised group is checked only when every comma part is a plain
identifier. Each such symbol must appear as a whole word on the cited line or
range, or within WINDOW lines of it. Every cited path must exist. A bare file
name (no directory) must match exactly one tracked file.
Run from the repository root: python3 scripts/check-map-citations.py
"""
import re
import subprocess
import sys
from pathlib import Path

WINDOW = 5
SKIP = {"map/AGENTS.md", "map/routing.md"}  # generated twins of map/CLAUDE.md
PATH = r"[\w./-]+\.[A-Za-z]\w*"
SPAN = re.compile(r"`(?:(" + PATH + r")|(" + PATH + r")?:(\d+)(?:-(\d+))?)`(?:\s*\(([^)]*)\))?")
IDENT = re.compile(r"^[A-Za-z_][\w.]*$")

root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).strip())
tracked = subprocess.check_output(["git", "-C", str(root), "ls-files"], text=True).splitlines()


def resolve(name):
    if "/" in name:
        return name if (root / name).is_file() else None
    hits = [t for t in tracked if t.rsplit("/", 1)[-1] == name]
    return hits[0] if len(hits) == 1 else None


errors = []
count = 0
for card in sorted((root / "map").rglob("*.md")):
    rel = card.relative_to(root).as_posix()
    if rel in SKIP:
        continue
    for n, text in enumerate(card.read_text().splitlines(), 1):
        current = None
        for m in SPAN.finditer(text):
            if m.group(1):  # a plain path without a line sets the current file
                current = resolve(m.group(1)) or current
                continue
            path, first, last, group = m.group(2), int(m.group(3)), m.group(4), m.group(5)
            last = int(last) if last else first
            if path:
                current = resolve(path)
                if current is None:
                    errors.append(f"{rel}:{n}: {path} is missing or not unique")
                    continue
            if current is None:
                errors.append(f"{rel}:{n}: `:{first}` has no file before it")
                continue
            if not group:
                continue
            parts = [p.strip().strip("`") for p in group.split(",")]
            if not all(IDENT.match(p) for p in parts):
                continue
            lines = (root / current).read_text(errors="replace").splitlines()
            near = "\n".join(lines[max(first - 1 - WINDOW, 0):last + WINDOW])
            for sym in parts:
                count += 1
                if not re.search(r"(?<![\w])" + re.escape(sym) + r"(?![\w])", near):
                    errors.append(f"{rel}:{n}: {current}:{first}-{last} ({sym}) not found within {WINDOW} lines")

for e in errors:
    print(e)
if errors:
    print(f"{len(errors)} stale map citations (checked {count} symbols)")
    sys.exit(1)
print(f"map citations ok ({count} symbols)")
