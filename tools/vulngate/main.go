// Command vulngate reads the output of "govulncheck -format json" and fails if the code
// can reach a known vulnerability that has not been accepted on purpose.
//
// Accepted findings are listed one per line as "ID expiry-date reason". An entry stops
// working on its expiry date, so an accepted risk has to be looked at again, and an
// expiry date more than 90 days ahead is refused. An entry that matches no finding is
// reported, so that it can be removed.
//
//	govulncheck -format json ./... | go run ./tools/vulngate .vulnaccept
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// message is the part of govulncheck's JSON stream that the gate needs.
type message struct {
	Config  *struct{} `json:"config"`
	Finding *struct {
		OSV   string `json:"osv"`
		Trace []struct {
			Module   string `json:"module"`
			Version  string `json:"version"`
			Function string `json:"function"`
		} `json:"trace"`
	} `json:"finding"`
}

// reachable returns the vulnerabilities whose vulnerable function the code can call, with
// the module each is in. This is the same rule govulncheck uses for its own exit code.
func reachable(in io.Reader) (map[string]string, error) {
	found := map[string]string{}
	scanned := false
	dec := json.NewDecoder(in)
	for {
		var m message
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("not govulncheck JSON: %w", err)
		}
		if m.Config != nil {
			scanned = true
		}
		if f := m.Finding; f != nil && len(f.Trace) > 0 && f.Trace[0].Function != "" {
			found[f.OSV] = f.Trace[0].Module + " " + f.Trace[0].Version
		}
	}
	if !scanned {
		return nil, errors.New("no scan in the input")
	}
	return found, nil
}

// MaxAcceptDays is how far ahead an expiry date may lie.
const MaxAcceptDays = 90

// accepted returns the entries that are still valid on the given day.
func accepted(list string, today time.Time) (map[string]bool, error) {
	latest := today.AddDate(0, 0, MaxAcceptDays)
	valid := map[string]bool{}
	for n, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return nil, fmt.Errorf("line %d: want ID, expiry date and reason", n+1)
		}
		expiry, err := time.Parse(time.DateOnly, fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		if expiry.After(latest) {
			return nil, fmt.Errorf("line %d: expiry %s is more than %d days ahead", n+1, fields[1], MaxAcceptDays)
		}
		if today.Before(expiry) {
			valid[fields[0]] = true
		}
	}
	return valid, nil
}

func run(in io.Reader, list string, today time.Time, out io.Writer) error {
	found, err := reachable(in)
	if err != nil {
		return err
	}
	valid, err := accepted(list, today)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	blocking := 0
	for _, id := range ids {
		state := "accepted"
		if !valid[id] {
			state = "BLOCKING"
			blocking++
		}
		if _, err := fmt.Fprintf(out, "%s %s %s https://pkg.go.dev/vuln/%s\n", state, id, found[id], id); err != nil {
			return err
		}
	}
	unused := make([]string, 0, len(valid))
	for id := range valid {
		if _, ok := found[id]; !ok {
			unused = append(unused, id)
		}
	}
	sort.Strings(unused)
	for _, id := range unused {
		if _, err := fmt.Fprintf(out, "unused: %s is accepted but not found; remove it from the list\n", id); err != nil {
			return err
		}
	}
	if blocking > 0 {
		return fmt.Errorf("%d reachable vulnerabilities are not accepted", blocking)
	}
	if len(ids) == 0 {
		_, err = fmt.Fprintln(out, "vulngate: no reachable vulnerabilities")
	} else {
		_, err = fmt.Fprintf(out, "vulngate: %d reachable, all accepted\n", len(ids))
	}
	return err
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: vulngate <accept-file>")
		os.Exit(2)
	}
	list, err := os.ReadFile(os.Args[1]) //nolint:gosec // G703: whoever runs this tool chooses the file
	if err == nil {
		err = run(os.Stdin, string(list), time.Now().UTC(), os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "vulngate:", err)
		os.Exit(1)
	}
}
