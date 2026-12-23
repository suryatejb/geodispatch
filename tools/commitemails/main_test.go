package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// owner stands in for the owner's noreply address; other is a planted one, on a
// domain reserved for tests.
const (
	owner = "12345+someone" + noreplyDomain
	other = "planted" + "@example.test"
)

func TestProblems(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    commit
		want int
	}{
		{"the owner's address as both", commit{parents: 1, author: owner, committer: owner}, 0},
		{"the owner's address in other case", commit{parents: 1, author: strings.ToUpper(owner), committer: owner}, 0},
		{"the owner's address in other case as committer", commit{parents: 1, author: owner, committer: strings.ToUpper(owner)}, 0},
		{"a merge GitHub made, its address in other case", commit{parents: 2, author: owner, committer: strings.ToUpper(github)}, 0},
		{"another author", commit{parents: 1, author: other, committer: owner}, 1},
		{"another committer", commit{parents: 1, author: owner, committer: other}, 1},
		{"another author and committer", commit{parents: 1, author: other, committer: other}, 2},
		{"a merge GitHub made", commit{parents: 2, author: owner, committer: github}, 0},
		{"a merge GitHub made for another author", commit{parents: 2, author: other, committer: github}, 1},
		{"GitHub as the committer of a plain commit", commit{parents: 1, author: owner, committer: github}, 1},
		{"GitHub as the committer of a first commit", commit{parents: 0, author: owner, committer: github}, 1},
		{"no author address", commit{parents: 1, author: "", committer: owner}, 1},
		{"a look-alike of the owner's address", commit{parents: 1, author: "12345+\u017fomeone" + noreplyDomain, committer: owner}, 1},
		{"a look-alike committer", commit{parents: 1, author: owner, committer: "12345+someon\u0435" + noreplyDomain}, 1},
		{"an octopus merge with GitHub as its committer", commit{parents: 3, author: owner, committer: github}, 1},
	} {
		if got := problems(tc.c, owner); len(got) != tc.want {
			t.Errorf("%s: %d problems %q, want %d", tc.name, len(got), got, tc.want)
		}
	}
}

// repo is a throwaway git repository whose commits name their addresses.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("the test needs git:", err)
	}
	// Variables a git hook sets would point git, here and in the tool, at another
	// repository: at worst the one the tests run in.
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	r := &repo{t: t, dir: t.TempDir()}
	r.git(nil, "init", "-q", "-b", "main")
	return r
}

// git runs git in the repository, with no user or system configuration.
func (r *repo) git(env []string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "HOME="+r.dir)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func who(author, committer string) []string {
	return []string{"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=" + author, "GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=" + committer}
}

// commit makes a commit with these addresses and returns its SHA.
func (r *repo) commit(author, committer, msg string) string {
	r.t.Helper()
	r.git(who(author, committer), "commit", "-q", "--allow-empty", "-m", msg)
	return r.git(nil, "rev-parse", "HEAD")
}

// pr gives the arguments of a pull request from base to head, with base as the base
// branch that CI fetched.
func (r *repo) pr(base, head string) []string {
	r.t.Helper()
	r.git(nil, "update-ref", "refs/remotes/origin/main", base)
	return []string{"-event", "pull_request", "-base-ref", "main", "-head", head}
}

// check runs the tool in the repository.
func (r *repo) check(args ...string) (int, string) {
	r.t.Helper()
	var out bytes.Buffer
	status := run(append([]string{"-want", owner}, args...), r.dir, &out)
	return status, out.String()
}

// refuses runs the tool and wants it to refuse the planted commit, without printing the
// planted address.
func (r *repo) refuses(planted string, args ...string) {
	r.t.Helper()
	status, out := r.check(args...)
	if status != 1 || !strings.Contains(out, "commit "+planted) {
		r.t.Errorf("%v: status %d, want 1 naming %s:\n%s", args, status, planted, out)
	}
	if strings.Contains(out, other) {
		r.t.Errorf("%v: the output prints the refused address:\n%s", args, out)
	}
}

func (r *repo) accepts(args ...string) {
	r.t.Helper()
	if status, out := r.check(args...); status != 0 {
		r.t.Errorf("%v: status %d, want 0:\n%s", args, status, out)
	}
}

// A commit with another author or committer is refused on every event, and the
// owner's own commits around it are accepted.
func TestPlantedCommitIsRefused(t *testing.T) {
	r := newRepo(t)
	first := r.commit(owner, owner, "first")
	good := r.commit(owner, owner, "good")
	r.accepts("-event", "push", "-ref", mainRef, "-before", first, "-after", good)
	r.accepts(r.pr(first, good)...)

	byAuthor := r.commit(other, owner, "planted author")
	r.refuses(byAuthor, "-event", "push", "-ref", mainRef, "-before", good, "-after", byAuthor)
	r.refuses(byAuthor, r.pr(first, byAuthor)...)
	r.refuses(byAuthor, "-event", "workflow_dispatch", "-ref", mainRef, "-after", byAuthor)

	byCommitter := r.commit(owner, other, "planted committer")
	r.refuses(byCommitter, "-event", "push", "-ref", mainRef, "-before", byAuthor, "-after", byCommitter)
	r.refuses(byCommitter, "-event", "schedule", "-ref", mainRef, "-after", byCommitter)

	// A planted commit deep in the range is found, not only the newest.
	last := r.commit(owner, owner, "after the planted ones")
	r.refuses(byAuthor, r.pr(first, last)...)
	r.refuses(byCommitter, r.pr(first, last)...)
	r.refuses(byAuthor, "-event", "push", "-ref", mainRef, "-before", first, "-after", last)
	r.accepts("-event", "workflow_dispatch", "-ref", mainRef, "-after", last)

	// Commits at or below the range's start are not checked again, as main's own older
	// commits must not be.
	r.accepts("-event", "push", "-ref", mainRef, "-before", byCommitter, "-after", last)
	r.accepts(r.pr(byCommitter, last)...)
}

// A pull request is checked against its own base branch, which need not be main.
func TestPullRequestToAnotherBranch(t *testing.T) {
	r := newRepo(t)
	first := r.commit(owner, owner, "first")
	planted := r.commit(other, owner, "planted")
	last := r.commit(owner, owner, "last")
	r.git(nil, "update-ref", "refs/remotes/origin/phase0/x", first)
	r.git(nil, "update-ref", "refs/remotes/origin/main", last) // main has the planted commit
	r.refuses(planted, "-event", "pull_request", "-base-ref", "phase0/x", "-head", last)
	r.accepts("-event", "pull_request", "-base-ref", "main", "-head", last)
}

// The selection refuses what it can't use before git sees it: a missing commit or
// branch, a commit that isn't a full ID, a branch name git would read as a range or an
// option, and an event it doesn't know.
func TestRevisionsRefuse(t *testing.T) {
	c := strings.Repeat("a", 40)
	zeros := strings.Repeat("0", 40)
	for _, tc := range []struct{ event, ref, baseRef, before, after, head string }{
		{"pull_request", "", "", "", "", c},
		{"pull_request", "", "main", "", "", ""},
		{"pull_request", "", "main", "", "", zeros},
		{"pull_request", "", "--all", "", "", c},
		{"pull_request", "", "-main", "", "", c},
		{"pull_request", "", "main..x", "", "", c},
		{"pull_request", "", "main...main", "", "", c},
		{"pull_request", "", "main~0", "", "", c},
		{"pull_request", "", "main^", "", "", c},
		{"pull_request", "", "main", "", "", c[:12]},
		{"pull_request", "", "main", "", "", "--all"},
		{"push", mainRef, "", zeros, c, ""},
		{"push", mainRef, "", c, "", ""},
		{"push", mainRef, "", "--all", c, ""},
		{"push", "", "", c, c, ""},
		{"push", "refs/tags/v1", "", c, c, ""},
		{"schedule", "", "", "", c, ""},
		{"schedule", mainRef, "", "", "", ""},
		{"workflow_dispatch", "refs/tags/v1", "", "", c, ""},
		{"workflow_dispatch", mainRef, "", "", "HEAD", ""},
		{"merge_group", mainRef, "", "", c, ""},
		{"pull_request_target", mainRef, "main", c, c, c},
		{"", mainRef, "", "", c, ""},
	} {
		if revs, err := revisions(tc.event, tc.ref, tc.baseRef, tc.before, tc.after, tc.head); err == nil {
			t.Errorf("%+v: accepted, as %q", tc, revs)
		}
	}
	for _, tc := range []struct {
		event, ref, baseRef, before, after, head string
		want                                     []string
	}{
		{"pull_request", "", "phase0/x", "", "", c, []string{c, "--not", "refs/remotes/origin/phase0/x"}},
		{"push", mainRef, "", zeros[:39] + "1", c, "", []string{zeros[:39] + "1.." + c}},
		{"push", "refs/heads/phase0/x", "", zeros, c, "", []string{c, "--not", "refs/remotes/origin/main"}},
		{"schedule", mainRef, "", "", c, "", []string{"-1", c}},
		{"workflow_dispatch", "refs/heads/phase0/x", "", "", c, "", []string{c, "--not", "refs/remotes/origin/main"}},
	} {
		revs, err := revisions(tc.event, tc.ref, tc.baseRef, tc.before, tc.after, tc.head)
		if err != nil || strings.Join(revs, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s %s: %q, %v; want %q", tc.event, tc.ref, revs, err, tc.want)
		}
	}
}

// A replace ref can't make a planted commit look like the owner's.
func TestReplaceRefDoesNotHideAnAddress(t *testing.T) {
	r := newRepo(t)
	first := r.commit(owner, owner, "first")
	planted := r.commit(other, other, "planted")
	copied := r.git(who(owner, owner), "commit-tree", planted+"^{tree}", "-p", first, "-m", "the owner's copy")
	r.git(nil, "replace", planted, copied)
	r.refuses(planted, r.pr(first, planted)...)
}

// The owner's address may come with capitals, as GitHub gives the account's name.
func TestCapitalsInTheOwnersAddress(t *testing.T) {
	r := newRepo(t)
	first := r.commit(owner, owner, "first")
	good := r.commit(owner, owner, "good")
	var out bytes.Buffer
	args := append([]string{"-want", "12345+SomeOne" + noreplyDomain}, r.pr(first, good)...)
	if status := run(args, r.dir, &out); status != 0 {
		t.Errorf("status %d, want 0:\n%s", status, out.String())
	}
}

// A .mailmap in the repository can't turn a planted address into the owner's.
func TestMailmapDoesNotHideAnAddress(t *testing.T) {
	r := newRepo(t)
	first := r.commit(owner, owner, "first")
	if err := os.WriteFile(r.dir+"/.mailmap", []byte("A <"+owner+"> <"+other+">\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git(nil, "add", ".mailmap")
	r.git(who(owner, owner), "commit", "-q", "-m", "a mailmap")
	planted := r.commit(other, other, "planted, and mapped")
	r.refuses(planted, r.pr(first, planted)...)
}

// A merge GitHub made is accepted with GitHub as its committer, but a plain commit with
// GitHub as its committer is not.
func TestGitHubMerges(t *testing.T) {
	r := newRepo(t)
	base := r.commit(owner, owner, "base")
	r.git(nil, "checkout", "-q", "-b", "feature")
	r.commit(owner, owner, "feature")
	r.git(nil, "checkout", "-q", "main")
	r.commit(owner, owner, "main moves on")
	r.git(who(owner, github), "merge", "-q", "--no-ff", "-m", "Merge pull request", "feature")
	merge := r.git(nil, "rev-parse", "HEAD")
	r.accepts("-event", "push", "-ref", mainRef, "-before", base, "-after", merge)

	plain := r.commit(owner, github, "GitHub as the committer, not a merge")
	r.refuses(plain, "-event", "push", "-ref", mainRef, "-before", merge, "-after", plain)
}

// A new branch is checked for the commits main does not have, so an older commit on
// main is not checked again.
func TestNewBranchIsCheckedAgainstMain(t *testing.T) {
	r := newRepo(t)
	r.commit(other, other, "an old commit on main")
	onMain := r.commit(owner, owner, "main")
	r.git(nil, "update-ref", "refs/remotes/origin/main", onMain)
	good := r.commit(owner, owner, "the new branch")
	zeros := strings.Repeat("0", 40)
	const branch = "refs/heads/phase0/new"
	r.accepts("-event", "push", "-ref", branch, "-before", zeros, "-after", good)
	planted := r.commit(other, owner, "planted on the new branch")
	r.refuses(planted, "-event", "push", "-ref", branch, "-before", zeros, "-after", planted)
	// Below the branch's tip too, and after a force-push, when before is any commit.
	top := r.commit(owner, owner, "the owner's commit on top")
	r.refuses(planted, "-event", "push", "-ref", branch, "-before", zeros, "-after", top)
	r.refuses(planted, "-event", "push", "-ref", branch, "-before", good, "-after", top)
	// before is ignored off main: a later push still finds a commit an earlier one held.
	r.refuses(planted, "-event", "push", "-ref", branch, "-before", planted, "-after", top)
	// A manual run on the branch checks the same commits; on main, only its tip.
	r.refuses(planted, "-event", "workflow_dispatch", "-ref", branch, "-after", top)
	r.accepts("-event", "workflow_dispatch", "-ref", mainRef, "-after", top)
}

// Missing or bad arguments, and a commit git can't find, fail with status 2: the check
// never passes on what it could not read.
func TestBadArgumentsFail(t *testing.T) {
	r := newRepo(t)
	c := r.commit(owner, owner, "first")
	// With main known, a range such as "c --not main" is valid: an argument must fail
	// because it is refused, not because git can't read the range.
	r.git(nil, "update-ref", "refs/remotes/origin/main", c)
	if status, out := r.check("-event", "push", "-ref", mainRef, "-before", strings.Repeat("0", 40), "-after", c); status != 2 || !strings.Contains(out, "a push to main needs -before") {
		t.Errorf("a push to main without before: status %d, want 2 saying so:\n%s", status, out)
	}
	for _, args := range [][]string{
		{"-event", "push", "-ref", mainRef, "-before", c},
		{"-event", "pull_request", "-base-ref", "main"},
		{"-event", "pull_request", "-head", c},
		{"-event", "pull_request", "-base-ref", "--all", "-head", c},
		{"-event", "pull_request", "-base-ref", "main..x", "-head", c},
		// Names git would read as a revision or a range, not a branch.
		{"-event", "pull_request", "-base-ref", "main~0", "-head", c},
		{"-event", "pull_request", "-base-ref", "main...main", "-head", c},
		{"-event", "pull_request", "-base-ref", "-main", "-head", c},
		{"-event", "schedule"},
		{"-event", "push", "-ref", mainRef, "-before", c, "-after", strings.Repeat("f", 40)},
		{"-event", "push", "-no-such-flag"},
		{"-event", "push", "-before", c, "-after", c},
		{"-event", "push", "-ref", "refs/tags/v1", "-before", c, "-after", c},
		{"-event", "merge_group", "-ref", mainRef, "-after", c},
		{"-event", "pull_request_target", "-ref", mainRef, "-base-ref", "main", "-head", c, "-after", c},
		{"-ref", mainRef, "-after", c},
		{"-event", "push", "-ref", mainRef, "-before", "--all", "-after", c},
		{"-event", "pull_request", "-base-ref", "main", "-head", c[:12]},
		{"-event", "workflow_dispatch", "-ref", "refs/tags/v1", "-after", c},
		{"-event", "schedule", "-ref", mainRef, "-after", "HEAD"},
	} {
		if status, out := r.check(args...); status != 2 {
			t.Errorf("%v: status %d, want 2:\n%s", args, status, out)
		}
	}
	for _, want := range []string{"", "someone" + "@example.test", "+someone" + noreplyDomain, "12345+" + noreplyDomain, noreplyDomain[1:], "someone" + noreplyDomain, "12345+some one" + noreplyDomain, "12345+\u017fomeone" + noreplyDomain, "x12345+someone" + noreplyDomain,
		// The Kelvin sign, which Unicode lowercases to an ASCII k.
		"12345+\u212aelvin" + noreplyDomain} {
		var out bytes.Buffer
		if status := run([]string{"-want", want, "-event", "schedule", "-ref", mainRef, "-after", c}, r.dir, &out); status != 2 {
			t.Errorf("-want %q: status %d, want 2:\n%s", want, status, out.String())
		}
	}
}
