package main

import (
	"io"
	"strings"
	"testing"
	"time"
)

const (
	scan     = `{"config":{}}`
	called   = `{"finding":{"osv":"GO-1","trace":[{"module":"stdlib","version":"v1","function":"F"}]}}`
	imported = `{"finding":{"osv":"GO-2","trace":[{"module":"m","version":"v1"}]}}`
)

func TestRun(t *testing.T) {
	today := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name, in, list string
		ok             bool
	}{
		{"nothing found", scan, "", true},
		{"reachable", scan + called, "", false},
		{"only imported, never called", scan + imported, "", true},
		{"accepted", scan + called, "GO-1 2027-01-19 reason", true},
		{"accepted until today", scan + called, "GO-1 2026-12-20 reason", false},
		{"another one accepted", scan + called, "GO-2 2027-01-19 reason", false},
		{"accepted for 90 days", scan + called, "GO-1 2027-03-20 reason", true},
		{"accepted for 91 days", scan + called, "GO-1 2027-03-21 reason", false},
		{"entry without a reason", scan, "GO-1 2027-01-19", false},
		{"entry with a bad date", scan, "GO-1 soon reason", false},
		{"no scan in the input", "", "", false},
		{"not JSON", "No vulnerabilities found.", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(strings.NewReader(tt.in), tt.list, today, io.Discard)
			if (err == nil) != tt.ok {
				t.Errorf("err = %v, want ok = %v", err, tt.ok)
			}
		})
	}
}

func TestRunReportsUnusedEntries(t *testing.T) {
	var out strings.Builder
	today := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if err := run(strings.NewReader(scan), "GO-9 2027-01-19 reason", today, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unused: GO-9") {
		t.Errorf("output %q does not report the unused entry", out.String())
	}
}
