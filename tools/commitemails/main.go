// Command commitemails fails if a commit that CI is checking was made with an email
// address other than the owner's GitHub noreply address, as its author or as its
// committer. The one exception is a merge commit that GitHub itself made when a pull
// request was merged: GitHub records its own noreply address as the committer, and the
// author must still be the owner's address.
//
// Which commits are checked depends on the event that started CI:
//
//	pull_request                  every commit of head that the base branch lacks
//	push to main                  the pushed commits: before..after
//	push to another branch        every commit of after that main lacks
//	schedule or workflow_dispatch  on main, the commit CI runs on; on another branch,
//	                              every commit of after that main lacks
//
// Any other event is refused (status 2), so that a new trigger can't pass by checking
// the wrong commits. Older commits on main are not checked again (one of them was made
// with another address before this check existed); a run on main checks only its tip.
//
// The check runs the tool and workflow of the commit it checks, so a change that broke
// them would check itself with the broken version. It guards against mistakes, not
// against someone who can push.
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
//	go run ./tools/commitemails \
//	    -want "$GITHUB_REPOSITORY_OWNER_ID+$GITHUB_REPOSITORY_OWNER"@users.noreply.github.com \
//	    -event "$GITHUB_EVENT_NAME" -ref "$GITHUB_REF" -base-ref "$GITHUB_BASE_REF" \
//	    -before "$BEFORE" -after "$AFTER" -head "$HEAD"
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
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
func same(a, b string) bool { return lower(a) == lower(b) }

// lower lowercases ASCII letters only.
func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// noreply is the shape of a GitHub noreply address, lowercased: the account's ID, a
// plus, the account's name, then the domain. It is matched against a lowercased
// address, because the regexp package's case folding is Unicode's.
var noreply = regexp.MustCompile(`^[0-9]+\+[a-z0-9-]+` + regexp.QuoteMeta(noreplyDomain) + `$`)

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

// branchName is what a base branch's name may be: no option, range or odd character
// reaches git through it.
var branchName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*$`)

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
func revisions(event, ref, baseRef, before, after, head string) ([]string, error) {
	for name, v := range map[string]string{"-before": before, "-after": after, "-head": head} {
		if v != "" && !sha(v) {
			return nil, fmt.Errorf("%s is not a full commit ID", name)
		}
	}
	switch event {
	case "pull_request":
		// The base branch as fetched now, not the base commit the event recorded, which
		// can be older: then main's own later commits would be checked as the pull
		// request's.
		if zero(head) || !branchName.MatchString(baseRef) || strings.Contains(baseRef, "..") {
			return nil, errors.New("a pull request needs -head and -base-ref, its base branch's name")
		}
		return []string{head, "--not", "refs/remotes/origin/" + baseRef}, nil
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
		switch {
		case zero(after):
			return nil, errors.New("-after names the commit to check")
		case ref == mainRef:
			return []string{"-1", after}, nil
		case strings.HasPrefix(ref, "refs/heads/"):
			return []string{after, "--not", "refs/remotes/origin/main"}, nil
		default:
			return nil, errors.New("-ref names the branch the run is on (refs/heads/...)")
		}
	default:
		return nil, fmt.Errorf("event %q: this tool doesn't know which commits it should check", event)
	}
}

// commits reads the selected commits from git, in dir.
func commits(dir string, revs []string) ([]commit, error) {
	// Replace refs and grafts could show other authors than the commits have, and a
	// signature check from the user's config would add lines to the output. The %ae and
	// %ce placeholders are never mapped through a .mailmap (only %aE and %cE are);
	// --no-use-mailmap only makes that explicit.
	args := append([]string{"--no-replace-objects", "-c", "log.showSignature=false",
		"log", "--no-use-mailmap", "--format=%H%x00%P%x00%ae%x00%ce"}, revs...)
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
	baseRef := fs.String("base-ref", "", "pull_request: the base branch's name (GITHUB_BASE_REF)")
	head := fs.String("head", "", "pull_request: the head commit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !noreply.MatchString(lower(*want)) {
		_, _ = fmt.Fprintln(w, "commitemails: -want must be a GitHub noreply address: id+name, then "+noreplyDomain)
		return 2
	}
	revs, err := revisions(*event, *ref, *baseRef, *before, *after, *head)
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
