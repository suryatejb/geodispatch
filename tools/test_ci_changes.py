"""Tests of tools/ci_changes.py and of the workflow rules that use it.

    python3 -m unittest -v tools/test_ci_changes.py
"""

from __future__ import annotations

import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_changes  # noqa: E402

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = ROOT / ".github" / "workflows" / "ci.yml"
LONG_JOBS = {"test", "long", "fuzz"}
SKIP_IF = "if: needs.changes.outputs.code != 'false'"
ALL_JOBS = {"changes", "test", "long", "fuzz", "proto", "lint", "security", "docs", "bench"}
LONG_JOB_ACTIONS = {
    "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",  # v7.0.1
    "./.github/actions/go",
    "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9",  # v7.0.2, failing inputs
}


class RuleTest(unittest.TestCase):
    def test_only_markdown_skips(self):
        self.assertFalse(ci_changes.needs_code_jobs(["README.md"]))
        self.assertFalse(ci_changes.needs_code_jobs(["docs/notes.md", "bench/README.MD"]))

    def test_any_other_file_runs(self):
        for paths in (
            ["main.go"],
            ["docs/notes.md", "main.go"],
            ["main.go", "docs/notes.md"],
            ["docs/a.md", "docs/b.md", ".github/workflows/ci.yml"],
            ["docs/diagram.png"],
            ["notes.md.go"],
            ["md"],
        ):
            with self.subTest(paths=paths):
                self.assertTrue(ci_changes.needs_code_jobs(paths))

    def test_no_change_runs(self):
        self.assertTrue(ci_changes.needs_code_jobs([]))

    def test_markdown_beside_go_or_in_testdata_runs(self):
        dirs = {"internal/assign", "cmd/assignd"}
        for paths in (["internal/assign/README.md"], ["cmd/assignd/notes.md"],
                      ["internal/x/testdata/case.md"], ["testdata/a.md"], ["docs/testdata/b.md"]):
            with self.subTest(paths=paths):
                self.assertTrue(ci_changes.needs_code_jobs(paths, dirs))
        self.assertFalse(ci_changes.needs_code_jobs(["internal/README.md", "docs/a.md"], dirs))


class GoReadsMarkdownTest(unittest.TestCase):
    """A text guard against Go code that names Markdown (see go_reads_markdown for what it
    does not catch)."""

    def test_known_bad_lines_are_found(self):
        for src in ('//go:embed README.md\nvar s string\n',
                    '//go:embed testdata\nvar fs embed.FS\n',
                    '\t//go:embed *\n',
                    'b, _ := os.ReadFile("../../docs/outline.md")\n',
                    'ok := strings.HasSuffix(name, ".md")\n',
                    'm, _ := filepath.Glob("testdata/*.MD")\n',
                    'p := `docs/notes.md`\n',
                    'f("x.md") // a comment\n'):
            with self.subTest(src=src):
                self.assertEqual(ci_changes.go_reads_markdown(src), [1])

    def test_comments_and_other_names_are_not_found(self):
        src = ('// see docs/engineering-notes.md\n'
               '\t// "README.md" in a comment\n'
               'x := "a.mdx"\n'
               'y := "cmd.go"\n')
        self.assertEqual(ci_changes.go_reads_markdown(src), [])

    def test_the_fuzz_script_names_no_markdown(self):
        # tools/fuzz.sh is the long jobs' one script: searched as Go is.
        text = (ROOT / "tools" / "fuzz.sh").read_text(encoding="utf-8")
        lines = [l for l in text.splitlines() if not l.lstrip().startswith("#")]
        self.assertEqual([l for l in lines if re.search(r"\.md\b", l, re.I)], [])

    def test_no_go_file_in_the_repository_reads_markdown(self):
        files = subprocess.run(["git", "ls-files", "-z", "*.go"], cwd=ROOT, capture_output=True,
                               text=True, check=True, timeout=60).stdout.split("\0")
        files = [f for f in files if f]
        self.assertGreater(len(files), 10)
        found = {f: ci_changes.go_reads_markdown((ROOT / f).read_text(encoding="utf-8")) for f in files}
        self.assertEqual({f: n for f, n in found.items() if n}, {})


class GitTest(unittest.TestCase):
    """The decision on a real repository, for both events."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = self.tmp.name
        who = "ci" + "@" + "example.invalid"
        self.env = dict(
            os.environ,
            GIT_AUTHOR_NAME="ci", GIT_AUTHOR_EMAIL=who,
            GIT_COMMITTER_NAME="ci", GIT_COMMITTER_EMAIL=who,
            GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1",
        )
        self.git("init", "-q", "-b", "main")
        # Go in a directory of its own, as in this repository: the root holds none.
        self.write("app/main.go", "package main\n")
        self.write("README.md", "# x\n")
        self.commit("base")

    def tearDown(self):
        self.tmp.cleanup()

    def git(self, *args: str) -> str:
        return subprocess.run(
            ["git", *args], cwd=self.dir, env=self.env, capture_output=True, text=True,
            check=True, timeout=60,
        ).stdout.strip()

    def write(self, name: str, text: str) -> None:
        p = Path(self.dir, name)
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def commit(self, msg: str) -> str:
        self.git("add", "-A")
        self.git("commit", "-q", "-m", msg)
        return self.git("rev-parse", "HEAD")

    def decide(self, event: str, before: str = "") -> bool:
        return ci_changes.decide(event, before, cwd=self.dir)[0]

    def script(self, *args: str) -> str:
        """Run the script as CI does and return its standard output."""
        p = subprocess.run([sys.executable, str(ROOT / "tools" / "ci_changes.py"), *args],
                           cwd=self.dir, env=self.env, capture_output=True, text=True, timeout=60)
        self.assertEqual(p.returncode, 0, p.stderr)
        return p.stdout

    def test_the_script_prints_exactly_one_answer(self):
        before = self.git("rev-parse", "HEAD")
        self.write("README.md", "# y\n")
        self.commit("docs")
        self.assertEqual(self.script("push", before), "code=false\n")
        self.write("app/main.go", "package main // changed\n")
        self.commit("code")
        self.assertEqual(self.script("push", before), "code=true\n")
        self.assertEqual(self.script("workflow_dispatch"), "code=true\n")

    def test_markdown_next_to_go_runs(self):
        before = self.git("rev-parse", "HEAD")
        self.write("pkg/a.go", "package pkg\n")
        self.commit("pkg")
        before = self.git("rev-parse", "HEAD")
        self.write("pkg/notes.md", "z\n")
        self.commit("notes beside Go")
        self.assertTrue(self.decide("push", before))

    def test_a_file_name_that_is_not_utf8_is_read(self):
        # Read without an error: Markdown is still documentation, Go still runs the jobs.
        for suffix, want in ((b".md", False), (b".go", True)):
            with self.subTest(suffix=suffix):
                before = self.git("rev-parse", "HEAD")
                with open(os.fsencode(self.dir) + b"/odd-\xff" + suffix, "wb") as f:
                    f.write(b"x\n")
                self.commit("odd name")
                code, why = ci_changes.decide("push", before, cwd=self.dir)
                self.assertEqual(code, want, why)
                self.assertNotIn("git failed", why)

    def pull_request(self) -> None:
        """Make HEAD the merge of the branch into main, as GitHub's merge ref is."""
        self.git("checkout", "-q", "main")
        self.git("merge", "-q", "--no-ff", "-m", "merge", "topic")

    def test_push_of_markdown_only_skips(self):
        before = self.git("rev-parse", "HEAD")
        self.write("README.md", "# y\n")
        self.write("docs/new.md", "z\n")
        self.commit("docs")
        self.assertFalse(self.decide("push", before))

    def test_push_over_several_commits_sees_all_of_them(self):
        before = self.git("rev-parse", "HEAD")
        self.write("app/main.go", "package main // changed\n")
        self.commit("code")
        self.write("README.md", "# y\n")
        self.commit("docs")
        self.assertTrue(self.decide("push", before))

    def test_push_of_code_runs(self):
        before = self.git("rev-parse", "HEAD")
        self.write("app/main.go", "package main // changed\n")
        self.commit("code")
        self.assertTrue(self.decide("push", before))

    def test_rename_of_code_to_markdown_runs(self):
        before = self.git("rev-parse", "HEAD")
        self.git("mv", "app/main.go", "app/main.md")
        self.commit("rename")
        self.assertTrue(self.decide("push", before))

    def test_deleted_code_runs(self):
        before = self.git("rev-parse", "HEAD")
        self.git("rm", "-q", "app/main.go")
        self.commit("delete")
        self.assertTrue(self.decide("push", before))

    def test_push_without_an_earlier_commit_runs(self):
        for before in ("", "0" * 40):
            with self.subTest(before=before):
                self.assertTrue(self.decide("push", before))

    def test_push_with_an_unknown_earlier_commit_runs(self):
        self.write("README.md", "# y\n")
        self.commit("docs")
        self.assertTrue(self.decide("push", "1" * 40))

    def test_pull_request_of_markdown_only_skips(self):
        self.git("checkout", "-q", "-b", "topic")
        self.write("docs/new.md", "z\n")
        self.commit("docs")
        self.pull_request()
        self.assertFalse(self.decide("pull_request"))

    def test_pull_request_of_code_runs(self):
        self.git("checkout", "-q", "-b", "topic")
        self.write("README.md", "# y\n")
        self.commit("docs")
        self.write("tools/x.sh", "true\n")
        self.commit("code")
        self.pull_request()
        self.assertTrue(self.decide("pull_request"))

    def test_pull_request_is_compared_with_the_base_it_is_merged_into(self):
        # main moves on with code after the branch was made; the pull request itself
        # changes Markdown only, so the merge's first parent is the right base.
        self.git("checkout", "-q", "-b", "topic")
        self.write("docs/new.md", "z\n")
        self.commit("docs")
        self.git("checkout", "-q", "main")
        self.write("app/main.go", "package main // on main\n")
        self.commit("main moves")
        self.git("checkout", "-q", "topic")
        self.pull_request()
        self.assertFalse(self.decide("pull_request"))

    def test_pull_request_without_its_merge_commit_runs(self):
        self.write("README.md", "# y\n")
        self.commit("docs")
        self.assertTrue(self.decide("pull_request"))

    def test_other_events_run(self):
        for event in ("workflow_dispatch", "schedule", "merge_group", ""):
            with self.subTest(event=event):
                self.assertTrue(self.decide(event))

    def test_go_dirs_failing_runs(self):
        before = self.git("rev-parse", "HEAD")
        self.write("README.md", "# y\n")
        self.commit("docs")
        real = ci_changes.go_dirs

        def broken(cwd=None):
            raise subprocess.CalledProcessError(128, "git ls-tree")

        ci_changes.go_dirs = broken
        try:
            code, why = ci_changes.decide("push", before, cwd=self.dir)
        finally:
            ci_changes.go_dirs = real
        self.assertTrue(code, why)

    def test_git_failing_runs(self):
        self.assertTrue(ci_changes.decide("push", "abc", cwd=os.path.join(self.dir, "missing"))[0])


def jobs(text: str) -> dict[str, str]:
    """The workflow's jobs, by name, each as its block of text."""
    body = text.split("\njobs:\n", 1)[1]
    parts = re.split(r"^  ([A-Za-z0-9_-]+):[ \t]*(?:#.*)?\n", body, flags=re.M)
    return {parts[i]: parts[i + 1] for i in range(1, len(parts), 2)}


def top_block(text: str, key: str) -> str:
    m = re.search(rf"^{key}:\n((?:[ #].*\n|\n)*)", text, flags=re.M)
    if not m:
        raise AssertionError(f"no top-level {key}: in the workflow")
    return "\n".join(
        line for line in m.group(1).splitlines() if line.strip() and not line.lstrip().startswith("#")
    )


class WorkflowTest(unittest.TestCase):
    """ci.yml uses the decision as intended."""

    def setUp(self):
        self.text = WORKFLOW.read_text(encoding="utf-8")
        self.jobs = jobs(self.text)

    def test_triggers_are_pull_requests_and_pushes_to_main_and_phase0(self):
        self.assertEqual(
            top_block(self.text, "on"),
            '  pull_request:\n  push:\n    branches: [main, "phase0/**"]',
        )

    def test_the_shell_and_environment_of_every_job_are_pinned(self):
        # They apply to the long jobs too: a top-level shell or variable (BASH_ENV, say)
        # could make them run something other than Go.
        self.assertEqual(
            top_block(self.text, "env"),
            "  GOTOOLCHAIN: local # use the Go installed here; never download another one",
        )
        self.assertEqual(
            top_block(self.text, "defaults"),
            "  run:\n    shell: bash # with pipefail, so a failure on the left of a pipe counts",
        )

    def test_superseded_pull_request_runs_are_cancelled(self):
        # A pull request's runs share its ref's group; a push's group is its own commit.
        # The whole block is compared: anything added to the group could split it.
        self.assertEqual(
            top_block(self.text, "concurrency"),
            "  group: >-\n"
            "    ci-${{ github.event_name }}-${{ github.event_name == 'pull_request' && github.ref || github.sha }}\n"
            "  cancel-in-progress: ${{ github.event_name == 'pull_request' }}",
        )

    def test_nothing_is_allowed_to_fail_quietly(self):
        # A step or job that may fail without failing the run, or that can be switched
        # off, would let a broken decision or check pass.
        weekly = (WORKFLOW.parent / "weekly.yml").read_text(encoding="utf-8")
        for name, block in (("changes", self.jobs["changes"]), ("vulns", jobs(weekly)["vulns"])):
            with self.subTest(job=name):
                self.assertNotIn("continue-on-error", block)
                self.assertNotRegex(block, r"(?m)^\s+if:")

    def test_the_long_jobs_run_only_go(self):
        # Skipping them on documentation is sound only while they run nothing but Go
        # (bash tools/fuzz.sh runs go test) and use only these actions. A new kind of
        # step must be decided here.
        for name in LONG_JOBS:
            block = self.jobs[name]
            runs = re.findall(r"(?m)^\s+(?:- )?run:(.*)$", block)
            self.assertTrue(runs, name)
            with self.subTest(job=name):
                self.assert_only_known_lines(block)
            for line in runs:
                with self.subTest(job=name, run=line):
                    self.assertRegex(line, r"^ (go test |bash tools/fuzz\.sh )")
                    bare = re.sub(r"'[^']*'", "''", line)  # a quoted -run pattern may hold |
                    for chain in ("&", "|" + "|", ";", "$(", "`", ">", "<", '"'):
                        self.assertNotIn(chain, bare)
                    # Actions expands an expression before the shell reads the line,
                    # inside quotes too, so it is refused anywhere in it.
                    self.assertNotIn("${{", line)
                    self.assertNotRegex(line, r"(?i)\.md\b")
                    for part in bare.split("|")[1:]:
                        self.assertEqual(part.strip(), "go run ./tools/testgate")
            for use in re.findall(r"(?m)^\s+(?:- )?uses:\s*(\S+)", self.jobs[name]):
                with self.subTest(job=name, uses=use):
                    self.assertIn(use, LONG_JOB_ACTIONS)

    def assert_only_known_lines(self, block: str) -> None:
        """Each line of a long job has a shape this test knows, so every step is one it
        reads: the job's own keys; a step that starts with name, uses or run; a step's
        name, id, if, uses, with or run; and deeper lines only under with. That refuses a
        step's own shell or env (BASH_ENV, say), a job's env, a quoted or spaced key, a
        flow mapping ("- {run: ...}"), an alias ("- *step") and a run value continued
        on a more indented line, which YAML would join to it."""
        under_with = False
        for line in block.splitlines():
            if not line.strip() or line.lstrip().startswith("#"):
                continue
            indent = len(line) - len(line.lstrip())
            if indent > 8:
                self.assertTrue(under_with, f"a deeper line outside with: {line!r}")
                continue
            m = {
                4: re.fullmatch(r"    (name|needs|if|runs-on|timeout-minutes|steps):(?: (.*))?", line),
                6: re.fullmatch(r"      - (name|uses|run): (.*)", line),
                8: re.fullmatch(r"        (name|id|if|uses|with|run):(?: (.*))?", line),
            }.get(indent)
            self.assertTrue(m, f"a line of unknown shape: {line!r}")
            key, value = m.group(1), (m.group(2) or "").strip()
            # No anchor, alias, tag, flow collection or block scalar as a value.
            self.assertNotRegex(value, r"^[&*!{\[|>]", line)
            under_with = key == "with"
            if key in ("with", "steps"):
                self.assertEqual(value, "", line)

    def test_the_jobs_are_the_known_ones(self):
        # A new job must be added here, and so decided: wait for changes or always run.
        self.assertEqual(set(self.jobs), ALL_JOBS)

    def test_the_long_jobs_wait_for_the_decision(self):
        for name in LONG_JOBS:
            with self.subTest(job=name):
                block = self.jobs[name]
                self.assertRegex(block, r"(?m)^    needs: changes$")
                self.assertRegex(block, r"(?m)^    " + re.escape(SKIP_IF) + "$")

    def test_every_other_job_always_runs(self):
        others = set(self.jobs) - LONG_JOBS
        self.assertTrue({"changes", "proto", "lint", "security", "docs", "bench"} <= others)
        for name in others:
            with self.subTest(job=name):
                self.assertNotRegex(self.jobs[name], r"(?m)^    if:")
                self.assertNotRegex(self.jobs[name], r"(?m)^    needs:")
                self.assertNotIn("needs.changes", self.jobs[name])

    def test_the_decision_job_tests_itself_and_publishes_its_output(self):
        block = self.jobs["changes"]
        self.assertIn("code: ${{ steps.classify.outputs.code }}", block)
        self.assertRegex(block, r"(?m)^        id: classify$")
        self.assertIn("fetch-depth: 0", block)
        self.assertIn("python3 -m unittest -v tools/test_ci_changes.py", block)
        self.assertIn('python3 tools/ci_changes.py "$EVENT" "$BEFORE" >> "$GITHUB_OUTPUT"', block)
        self.assertIn("EVENT: ${{ github.event_name }}", block)
        self.assertIn("BEFORE: ${{ github.event.before }}", block)

    def test_the_weekly_vulnerability_check_stays(self):
        weekly = (WORKFLOW.parent / "weekly.yml").read_text(encoding="utf-8")
        self.assertIn('  schedule:\n    - cron: "0 6 * * 1"', top_block(weekly, "on"))
        vulns = jobs(weekly)["vulns"]
        for step in ("uses: actions/checkout@", "uses: ./.github/actions/go",
                     "bash tools/install-tools.sh govulncheck", 'echo "$PWD/.tools/bin" >> "$GITHUB_PATH"',
                     "govulncheck -format json ./... | go run ./tools/vulngate .vulnaccept"):
            self.assertIn(step, vulns)
        # and the same check still runs on every pull request and push
        self.assertIn(
            "govulncheck -format json ./... | go run ./tools/vulngate .vulnaccept",
            self.jobs["security"],
        )


if __name__ == "__main__":
    unittest.main()
