"""Decide whether a CI run needs the long jobs (tests, long tests, fuzzing).

Prints "code=true" or "code=false" for $GITHUB_OUTPUT, and the reason on stderr.
"code=false" only when every changed file is Markdown (*.md, any case): no test, fuzz
target or build reads a Markdown file (the bench job, which checks a generated
Markdown summary, always runs). In every case it can't be sure of, it says "code=true":
an event other than a pull request or a push, a push with no earlier commit (a new
branch), a pull request checked out without its merge commit, an empty change, or git
failing.

    python3 tools/ci_changes.py pull_request          # HEAD is the pull request's merge commit
    python3 tools/ci_changes.py push <before-sha>     # HEAD is the pushed commit

Renames are listed as a deletion and an addition (--no-renames), so moving a Go file to
a Markdown name still counts the Go file.
"""

from __future__ import annotations

import subprocess
import sys

DOCS_SUFFIX = ".md"


def needs_code_jobs(paths: list[str]) -> bool:
    """True unless there is at least one path and every path is a Markdown file."""
    if not paths:
        return True
    return any(not p.lower().endswith(DOCS_SUFFIX) for p in paths)


def _git(cwd: str | None, *args: str) -> str:
    return subprocess.run(
        ["git", *args], cwd=cwd, capture_output=True, text=True, check=True, timeout=60
    ).stdout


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
    except (subprocess.SubprocessError, OSError) as e:
        return None, f"git failed: {e}"
    return [p for p in out.split("\0") if p], f"compared {base} with HEAD"


def decide(event: str, before: str, cwd: str | None = None) -> tuple[bool, str]:
    paths, why = changed_paths(event, before, cwd)
    if paths is None:
        return True, why
    code = needs_code_jobs(paths)
    kind = "a file other than Markdown changed" if code else "only Markdown files changed"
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
