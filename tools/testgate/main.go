// Command testgate reads the output of "go test -json" and fails if any test failed,
// any test was skipped, or no test ran at all. A skipped test looks green in CI while
// checking nothing, so here it counts as a failure. Tests that are too slow for every
// run use build tags instead of t.Skip.
//
// "No test ran" is judged over the whole run, not per package, because CI also runs
// filtered subsets (-run) in which most packages match nothing. A package whose TestMain
// returns without calling m.Run therefore isn't caught here; none of ours has a TestMain.
//
// A test's log line whose text starts with "report: " is printed whether the test
// passes or not, so that a test can show what it measured on a CI runner.
//
//	go test -json ./... | go run ./tools/testgate
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
)

// reportLine is a test's log line (t.Logf: indented, then file:line) that starts with
// "report: ".
var reportLine = regexp.MustCompile(`^\s+[A-Za-z0-9_]+\.go:[0-9]+: report: `)

// event is the part of a "go test -json" line that the gate needs.
type event struct {
	Action     string
	Package    string
	ImportPath string // set instead of Package on build output
	Test       string
	Output     string
}

type result struct {
	passed  int
	failed  []string
	skipped []string
}

func (r result) ok() bool {
	return len(r.failed) == 0 && len(r.skipped) == 0 && r.passed > 0
}

// check reads events from in, and writes to out the report lines as they come and the
// output of everything that failed.
func check(in io.Reader, out io.Writer) (result, error) {
	var r result
	logs := map[string]*strings.Builder{}
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for lines.Scan() {
		if len(strings.TrimSpace(lines.Text())) == 0 {
			continue
		}
		var e event
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			return r, fmt.Errorf("not go test -json output: %q", lines.Text())
		}
		name := e.Package + e.ImportPath
		if e.Test != "" {
			name += " " + e.Test
		}
		switch e.Action {
		case "output", "build-output":
			if logs[name] == nil {
				logs[name] = &strings.Builder{}
			}
			logs[name].WriteString(e.Output)
			if reportLine.MatchString(e.Output) {
				if _, err := io.WriteString(out, name+":"+e.Output); err != nil {
					return r, err
				}
			}
		case "pass":
			if e.Test != "" {
				r.passed++
			}
		case "fail", "build-fail":
			r.failed = append(r.failed, name)
			if log := logs[name]; log != nil {
				if _, err := io.WriteString(out, log.String()); err != nil {
					return r, err
				}
			}
		case "skip":
			// Without a test name this only means "package has no test files".
			if e.Test != "" {
				r.skipped = append(r.skipped, name)
			}
		}
	}
	sort.Strings(r.failed)
	sort.Strings(r.skipped)
	return r, lines.Err()
}

func main() {
	r, err := check(os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testgate:", err)
		os.Exit(2)
	}
	for _, name := range r.failed {
		fmt.Println("FAILED ", name)
	}
	for _, name := range r.skipped {
		fmt.Println("SKIPPED", name)
	}
	fmt.Printf("testgate: %d passed, %d failed, %d skipped\n", r.passed, len(r.failed), len(r.skipped))
	if !r.ok() {
		if r.passed == 0 {
			fmt.Println("testgate: no test passed, so nothing was checked")
		}
		os.Exit(1)
	}
}
