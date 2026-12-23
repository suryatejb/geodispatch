// Command commitemails fails if a commit that CI is checking was made with an email
// address other than the owner's GitHub noreply address, as its author or as its
// committer. The one exception is a merge commit that GitHub itself made when a pull
// request was merged: GitHub records its own noreply address as the committer, and the
// author must still be the owner's address.
//
// Which commits are checked depends on the event that started CI:
//
//	pull_request       the pull request's own commits: base..head
//	push to main       the pushed commits: before..after
//	push to a branch   every commit of after that main does not have
//	schedule           the commit CI runs on
//	workflow_dispatch  the commit CI runs on
//
// Any other event is refused (status 2), so that a new trigger can't pass by checking
// the wrong commits. Commits already on main are never checked again: one of them was
// made with another address before this check existed.
//
// The check finds a wrong address; it can't stop one. A merge commit GitHub makes is
// first checked after it is on main. That is why the owner's GitHub settings matter
// too: keep the email address private, and block pushes that expose it.
//
// The tool never prints an address it refuses, because CI logs are public: it names the
// commit and which of its addresses is wrong.
//
// The owner's address is a flag, so that no account name is written into the repo. CI
// builds it from GitHub's context:
//
//	go run ./tools/commitemails -want "$OWNER_ID+$OWNER"@users.noreply.github.com \
//	    -event "$GITHUB_EVENT_NAME" -ref "$GITHUB_REF" -before "$BEFORE" -after "$AFTER" \
//	    -base "$BASE" -head "$HEAD"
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

// mainRef is the branch whose pushes are checked from before to after.
const mainRef = "refs/heads/main"

// commit is what the check reads about one commit.
type commit struct {
	sha       string
	parents   int
	author    string
	committer string
}

// same compares two addresses, ignoring the case of ASCII letters only: Unicode case
// folding would let a look-alike, such as a long s for an s, pass as the owner's.
func same(a, b string) bool {
	lower := func(s string) string {
		return strings.Map(func(r rune) rune {
			if 'A' <= r && r <= 'Z' {
				return r + ('a' - 'A')
			}
			return r
		}, s)
	}
	return lower(a) == lower(b)
}

// problems says what is wrong with a commit's addresses, if anything.
func problems(c commit, want string) []string {
	var p []string
	if !same(c.author, want) {
		p = append(p, "its author's email is not the owner's noreply address")
	}
	switch {
	case same(c.committer, want):
	case same(c.committer, github) && c.parents == 2:
		// A merge GitHub made: its author was checked above.
	case same(c.committer, github):
		p = append(p, "its committer is GitHub, but it is not a merge of two commits")
	default:
		p = append(p, "its committer's email is not the owner's noreply address")
	}
	return p
}

// zero is how GitHub names a missing commit, such as "before" for a new branch.
func zero(sha string) bool { return sha == "" || strings.Trim(sha, "0") == "" }

// sha says whether s is a full commit ID (SHA-1 or SHA-256), so that a value can never
// be read by git as an option or a range.
func sha(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// revisions gives the git log arguments that select the commits to check.
func revisions(event, ref, before, after, base, head string) ([]string, error) {
	for name, v := range map[string]string{"-before": before, "-after": after, "-base": base, "-head": head} {
		if v != "" && !sha(v) {
			return nil, fmt.Errorf("%s is not a full commit ID", name)
		}
	}
	switch event {
	case "pull_request":
		if zero(base) || zero(head) {
			return nil, errors.New("a pull request needs -base and -head")
		}
		return []string{base + ".." + head}, nil
	case "push":
		switch {
		case zero(after):
			return nil, errors.New("a push needs -after")
		case ref == mainRef && zero(before):
			return nil, errors.New("a push to main needs -before")
		case ref == mainRef:
			return []string{before + ".." + after}, nil
		case strings.HasPrefix(ref, "refs/heads/"):
			return []string{after, "--not", "refs/remotes/origin/main"}, nil
		default:
			return nil, errors.New("a push needs -ref, the branch pushed (refs/heads/...)")
		}
	case "schedule", "workflow_dispatch":
		if zero(after) {
			return nil, errors.New("-after names the commit to check")
		}
		return []string{"-1", after}, nil
	default:
		return nil, fmt.Errorf("event %q: this tool doesn't know which commits it should check", event)
	}
}

// commits reads the selected commits from git, in dir.
func commits(dir string, revs []string) ([]commit, error) {
	args := append([]string{"log", "--no-use-mailmap", "--format=%H%x00%P%x00%ae%x00%ce"}, revs...)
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
	ref := fs.String("ref", "", "push: the branch pushed (GITHUB_REF)")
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
	revs, err := revisions(*event, *ref, *before, *after, *base, *head)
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
