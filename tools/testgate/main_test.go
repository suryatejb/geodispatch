package main

import (
	"io"
	"strings"
	"testing"
)

const (
	passLine    = `{"Action":"pass","Package":"p","Test":"TestA"}` + "\n"
	noTestsLine = `{"Action":"skip","Package":"empty"}` + "\n"
)

func TestCheck(t *testing.T) {
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"all passed", passLine + `{"Action":"pass","Package":"p"}`, true},
		{"package without test files is fine", passLine + noTestsLine, true},
		{"skipped test", passLine + `{"Action":"skip","Package":"p","Test":"TestB"}`, false},
		{"skipped subtest", passLine + `{"Action":"skip","Package":"p","Test":"TestB/case"}`, false},
		{"failed test", passLine + `{"Action":"fail","Package":"p","Test":"TestB"}`, false},
		{"package failed outside a test", passLine + `{"Action":"fail","Package":"p"}`, false},
		{"build failure", passLine + `{"Action":"build-fail","ImportPath":"p"}`, false},
		{"no tests at all", noTestsLine, false},
		{"empty input", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := check(strings.NewReader(tt.in), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if r.ok() != tt.ok {
				t.Errorf("ok = %v, want %v (%+v)", r.ok(), tt.ok, r)
			}
		})
	}
}

func TestCheckRejectsOtherInput(t *testing.T) {
	if _, err := check(strings.NewReader("ok  p  0.1s\n"), io.Discard); err == nil {
		t.Error("plain go test output was accepted")
	}
}

func TestCheckPrintsOutputOfFailures(t *testing.T) {
	in := `{"Action":"output","Package":"p","Test":"TestB","Output":"want 1, got 2\n"}` + "\n" +
		`{"Action":"fail","Package":"p","Test":"TestB"}`
	var out strings.Builder
	if _, err := check(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "want 1, got 2") {
		t.Errorf("failure output missing: %q", out.String())
	}
}

func TestCheckPrintsReportLinesOfPassedTests(t *testing.T) {
	in := `{"Action":"output","Package":"p","Test":"TestA","Output":"    a_test.go:12: report: replica 1 is at term 3\n"}` + "\n" +
		`{"Action":"output","Package":"p","Test":"TestA","Output":"    a_test.go:13: an ordinary line\n"}` + "\n" +
		`{"Action":"output","Package":"p","Test":"TestA","Output":"report: not a test's log line\n"}` + "\n" + passLine
	var out strings.Builder
	r, err := check(strings.NewReader(in), &out)
	if err != nil || !r.ok() {
		t.Fatalf("%+v, %v", r, err)
	}
	if want := "p TestA:    a_test.go:12: report: replica 1 is at term 3\n"; out.String() != want {
		t.Errorf("printed %q, want only %q", out.String(), want)
	}
}
