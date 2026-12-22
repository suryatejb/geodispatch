"""Check every relative link and image in the repository's Markdown files.

For each tracked *.md file, every link that is not a web or mail link must point to a
file that exists, and a #anchor must match a heading in the target file (GitHub's
heading-to-anchor rules). Links are [text](target) and ![alt](target), with or without
a "title" and with or without <angle brackets>; reference definitions ([name]: target);
and HTML href and src attributes. Code blocks and inline code are not checked. Exits
with 1 if anything is broken.

Run from anywhere inside the repository:  python tools/check_links.py
"""

from __future__ import annotations

import re
import subprocess
import sys
from urllib.parse import unquote
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
FENCE = re.compile(r"```.*?```", re.S)
CODE = re.compile(r"`[^`\n]*`")
TARGET = r"(<[^>\n]*>|[^\s)<>]+)"
TITLE = r"""(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?"""
LINKS = [
    re.compile(r"\]\(\s*" + TARGET + TITLE + r"\s*\)"),  # inline
    re.compile(r"^ {0,3}\[[^\]\n]+\]:\s*" + TARGET, re.M),  # reference definition
    re.compile(r"""\b(?:href|src)\s*=\s*(?:"([^"]*)"|'([^']*)')"""),  # HTML
]
HEADING = re.compile(r"^#{1,6}\s+(.*)$", re.M)


def markdown_files() -> list[Path]:
    out = subprocess.run(
        ["git", "ls-files", "-z", "*.md"], cwd=ROOT, capture_output=True, text=True, check=True
    ).stdout
    return [ROOT / f for f in out.split("\0") if f]


def slug(heading: str) -> str:
    """GitHub's anchor for a heading: lower case, punctuation dropped, spaces to hyphens."""
    text = heading.replace("`", "").strip().lower()
    text = re.sub(r"[^\w\- ]", "", text)
    return text.replace(" ", "-")


_anchors: dict[Path, set[str]] = {}


def anchors(path: Path) -> set[str]:
    if path not in _anchors:
        text = FENCE.sub("", path.read_text(encoding="utf-8"))
        seen: dict[str, int] = {}
        found = set()
        for match in HEADING.finditer(text):
            base = slug(match.group(1))
            n = seen.get(base, 0)
            seen[base] = n + 1
            found.add(base if n == 0 else f"{base}-{n}")
        _anchors[path] = found
    return _anchors[path]


def main() -> int:
    files = markdown_files()
    checked = 0
    broken = []
    for md in files:
        text = CODE.sub("", FENCE.sub("", md.read_text(encoding="utf-8")))
        targets = [t for link in LINKS for m in link.finditer(text) for t in m.groups() if t is not None]
        for target in targets:
            target = unquote(target[1:-1] if target.startswith("<") else target)
            if target.startswith(("http://", "https://", "mailto:")):
                continue
            checked += 1
            path, _, anchor = target.partition("#")
            dest = (md.parent / path).resolve() if path else md
            where = f"{md.relative_to(ROOT).as_posix()}: {target}"
            if not dest.exists():
                broken.append(f"missing file   {where}")
            elif anchor and dest.suffix == ".md" and anchor not in anchors(dest):
                broken.append(f"missing anchor {where}")
    for line in broken:
        print(line)
    print(f"{checked} links checked in {len(files)} files, {len(broken)} broken")
    return 1 if broken else 0


if __name__ == "__main__":
    sys.exit(main())
