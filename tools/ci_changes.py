"""Decide whether a CI run needs the long jobs (tests, long tests, fuzzing).

Prints "code=true" or "code=false" for $GITHUB_OUTPUT, and the reason on stderr.
"code=false" only when every changed file is documentation: a Markdown file (*.md, any
case) that is not under a testdata directory and not in a directory that holds Go files.
That rests on nothing the long jobs run reading a Markdown file, which is true today.
Text guards in tools/test_ci_changes.py keep it from changing by accident: Go files and
tools/fuzz.sh are searched for names of Markdown files (go_reads_markdown), and the long
jobs may only run Go and use a fixed set of actions. The bench job, which checks a
generated Markdown summary, always runs. In every case it can't be sure of, it says
"code=true": an event other than a pull request or a push, a push with no earlier commit
(a new branch), a pull request checked out without its merge commit, an empty change, or
git failing.

    python3 tools/ci_changes.py pull_request          # HEAD is the pull request's merge commit
    python3 tools/ci_changes.py push <before-sha>     # HEAD is the pushed commit

Renames are listed as a deletion and an addition (--no-renames), so moving a Go file to
a Markdown name still counts the Go file.
"""

from __future__ import annotations

import posixpath
import re
import subprocess
import sys

DOCS_SUFFIX = ".md"


def is_docs(path: str, go_dirs: set[str]) -> bool:
    """A Markdown file outside testdata and outside every directory that holds Go files."""
    if not path.lower().endswith(DOCS_SUFFIX):
        return False
    if "testdata" in path.split("/"):
        return False
    return posixpath.dirname(path) not in go_dirs


def needs_code_jobs(paths: list[str], go_dirs: set[str] = frozenset()) -> bool:
    """True unless there is at least one path and every path is documentation."""
    if not paths:
        return True
    return any(not is_docs(p, go_dirs) for p in paths)


# A Go source line that could make a Go test read a Markdown file: an embed directive
# (any embedded file could be one), or a string literal that names .md, such as a file
# name, a glob or a suffix to filter on. A line that is only a comment is skipped; any
# other line is searched whole, comment included, so a doubt counts as a hit.
# It is a guard against accidents, not a proof. It does not catch a directory walk
# (os.ReadDir, filepath.WalkDir) that reads every file, a name or suffix built in pieces
# ("." + ext, or "md" alone), a raw string spanning lines, or a script that a Go test
# starts.
_EMBED = re.compile(r"^\s*//go:embed\b")
_MD_LITERAL = re.compile(r"(\"[^\"\n]*\.md\b[^\"\n]*\"|`[^`\n]*\.md\b[^`\n]*`)", re.I)


def go_reads_markdown(source: str) -> list[int]:
    """The 1-based lines of a Go file that could make a Go test read Markdown."""
    bad = []
    for n, line in enumerate(source.splitlines(), 1):
        if _EMBED.match(line):
            bad.append(n)
        elif not line.lstrip().startswith("//") and _MD_LITERAL.search(line):
            bad.append(n)
    return bad


def _git(cwd: str | None, *args: str) -> str:
    # surrogateescape: a file name that is not UTF-8 is still read, never an error.
    return subprocess.run(
        ["git", *args], cwd=cwd, capture_output=True, encoding="utf-8",
        errors="surrogateescape", check=True, timeout=60,
    ).stdout


def go_dirs(cwd: str | None = None) -> set[str]:
    """The directories that hold Go files at HEAD."""
    out = _git(cwd, "ls-tree", "-r", "-z", "--name-only", "HEAD")
    return {posixpath.dirname(p) for p in out.split("\0") if p.endswith(".go")}


def changed_paths(event: str, before: str, cwd: str | None = None) -> tuple[list[str] | None, str]:
    """The paths the run's change touches, or None (with the reason) when it can't tell."""
    try:
        if event == "pull_request":
            parents = _git(cwd, "rev-list", "--parents", "-n", "1", "HEAD").split()
            if len(parents) != 3:
                return None, "HEAD is not a merge commit (not the pull request's merge ref)"
            base = "HEAD^1"
        elif event == "push":
            if not before or set(before) == {"0"}:
                return None, "the push has no earlier commit"
            _git(cwd, "cat-file", "-e", before + "^{commit}")
            base = before
        else:
            return None, f"event {event!r} always runs everything"
        out = _git(cwd, "diff", "--name-only", "--no-renames", "-z", base, "HEAD")
    except (subprocess.SubprocessError, OSError, ValueError) as e:
        return None, f"git failed: {e}"
    return [p for p in out.split("\0") if p], f"compared {base} with HEAD"


def decide(event: str, before: str, cwd: str | None = None) -> tuple[bool, str]:
    paths, why = changed_paths(event, before, cwd)
    if paths is None:
        return True, why
    try:
        dirs = go_dirs(cwd)
    except (subprocess.SubprocessError, OSError, ValueError) as e:
        return True, f"git failed: {e}"
    code = needs_code_jobs(paths, dirs)
    kind = "a file other than documentation changed" if code else "only documentation changed"
    if not paths:
        kind = "no file changed"
    return code, f"{why}: {len(paths)} file(s), {kind}"


def main(argv: list[str]) -> int:
    if len(argv) not in (2, 3):
        print(__doc__, file=sys.stderr)
        return 2
    code, why = decide(argv[1], argv[2] if len(argv) == 3 else "")
    print(f"code={'true' if code else 'false'}")
    print(f"ci_changes: code={'true' if code else 'false'} ({why})", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
