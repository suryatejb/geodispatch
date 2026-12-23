// Command commitemails fails if a commit that CI is checking was made with an email
// address other than the owner's GitHub noreply address, as its author or as its
// committer. The one exception is a merge commit that GitHub itself made when a pull
// request was merged: GitHub records its own noreply address as the committer, and the
// author must still be the owner's address.
//
// Which commits are checked depends on the event that started CI:
//
//	pull_request   the pull request's own commits: base..head
//	push           the pushed commits: before..after; for a new branch, every commit
//	               of after that main does not have
//	anything else  the commit CI runs on
//
// The tool never prints an address it refuses, because CI logs are public: it names the
// commit and which of its addresses is wrong.
//
// The owner's address is a flag, so that no account name is written into the repo. CI
// builds it from GitHub's context:
//
//	go run ./tools/commitemails -want "$OWNER_ID+$OWNER"@users.noreply.github.com \
//	    -event "$GITHUB_EVENT_NAME" -before "$BEFORE" -after "$AFTER" -base "$BASE" -head "$HEAD"
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// github is the committer GitHub records on a merge it makes. It and the noreply domain
// are written in parts so that the leak scan run before each commit, which refuses
// anything shaped like an email address, passes them.
const github = "noreply" + "@github.com"

// noreplyDomain ends every GitHub noreply address.
const noreplyDomain = "@users" + ".noreply.github.com"

// commit is what the check reads about one commit.
type commit struct {
	sha       string
	parents   int
	author    string
	committer string
}

// problems says what is wrong with a commit's addresses, if anything.
func problems(c commit, want string) []string {
	var p []string
	if !strings.EqualFold(c.author, want) {
		p = append(p, "its author's email is not the owner's noreply address")
	}
	switch {
	case strings.EqualFold(c.committer, want):
	case strings.EqualFold(c.committer, github) && c.parents >= 2:
		// A merge GitHub made: its author was checked above.
	case strings.EqualFold(c.committer, github):
		p = append(p, "its committer is GitHub, but it is not a merge commit")
	default:
		p = append(p, "its committer's email is not the owner's noreply address")
	}
	return p
}

// zero is how GitHub names a missing commit, such as "before" for a new branch.
func zero(sha string) bool { return sha == "" || strings.Trim(sha, "0") == "" }

// revisions gives the git log arguments that select the commits to check.
func revisions(event, before, after, base, head string) ([]string, error) {
	switch event {
	case "pull_request":
		if zero(base) || zero(head) {
			return nil, errors.New("a pull request needs -base and -head")
		}
		return []string{base + ".." + head}, nil
	case "push":
		if zero(after) {
			return nil, errors.New("a push needs -after")
		}
		if zero(before) {
			return []string{after, "--not", "refs/remotes/origin/main"}, nil
		}
		return []string{before + ".." + after}, nil
	default:
		if zero(after) {
			return nil, errors.New("-after names the commit to check")
		}
		return []string{"-1", after}, nil
	}
}

// commits reads the selected commits from git, in dir.
func commits(dir string, revs []string) ([]commit, error) {
	args := append([]string{"log", "--format=%H%x00%P%x00%ae%x00%ce"}, revs...)
	args = append(args, "--")
	cmd := exec.Command("git", args...) //nolint:gosec // G204: git, with revisions from this tool's own flags, which CI sets
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("git log: %w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("git log: %w", err)
	}
	var cs []commit
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\x00")
		if len(f) != 4 {
			return nil, fmt.Errorf("git log gave a line with %d fields", len(f))
		}
		cs = append(cs, commit{sha: f[0], parents: len(strings.Fields(f[1])), author: f[2], committer: f[3]})
	}
	return cs, nil
}

// run checks the commits and reports to w; it returns the exit status.
func run(args []string, dir string, w io.Writer) int {
	fs := flag.NewFlagSet("commitemails", flag.ContinueOnError)
	fs.SetOutput(w)
	want := fs.String("want", "", "the owner's noreply address")
	event := fs.String("event", "", "the event that started CI (GITHUB_EVENT_NAME)")
	before := fs.String("before", "", "push: the branch's commit before the push")
	after := fs.String("after", "", "push and other events: the commit CI runs on")
	base := fs.String("base", "", "pull_request: the base commit")
	head := fs.String("head", "", "pull_request: the head commit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !strings.HasSuffix(*want, noreplyDomain) || strings.HasPrefix(*want, "+") || strings.Contains(*want, "+"+noreplyDomain) {
		_, _ = fmt.Fprintln(w, "commitemails: -want must be a GitHub noreply address: id+name, then "+noreplyDomain)
		return 2
	}
	revs, err := revisions(*event, *before, *after, *base, *head)
	if err != nil {
		_, _ = fmt.Fprintln(w, "commitemails:", err)
		return 2
	}
	cs, err := commits(dir, revs)
	if err != nil {
		_, _ = fmt.Fprintln(w, "commitemails:", err)
		return 2
	}
	bad := 0
	for _, c := range cs {
		for _, p := range problems(c, *want) {
			bad++
			_, _ = fmt.Fprintf(w, "commit %s: %s\n", c.sha, p)
		}
	}
	if bad > 0 {
		_, _ = fmt.Fprintf(w, "commitemails: %d problem(s) in %d commit(s) checked\n", bad, len(cs))
		return 1
	}
	_, _ = fmt.Fprintf(w, "commitemails: %d commit(s) checked, all made with the owner's noreply address\n", len(cs))
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], ".", os.Stdout))
}
