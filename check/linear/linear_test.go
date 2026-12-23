package linear

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
)

var t0 = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

func ms(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }

func reg(start, end int) Call {
	return Call{Kind: Register, Vehicle: "v", Start: ms(start), End: ms(end), Result: Result{Code: "OK", Version: 1}}
}

func assign(client int, key string, expected uint64, start, end int, r Result) Call {
	return Call{Client: client, Kind: Assign, Vehicle: "v", Key: key, Expected: expected, Start: ms(start), End: ms(end), Result: r}
}

func complete(client int, key string, token uint64, start, end int, r Result) Call {
	return Call{Client: client, Kind: Complete, Vehicle: "v", Key: key, Token: token, Start: ms(start), End: ms(end), Result: r}
}

func unknown(c Call) Call { c.Unknown, c.Result = true, Result{}; return c }

func ok(v, t uint64) Result { return Result{Code: "OK", Version: v, Token: t} }

func check(t *testing.T, calls []Call) porcupine.CheckResult {
	t.Helper()
	res, _ := Check(calls, 10*time.Second)
	return res
}

func TestLegalHistories(t *testing.T) {
	for _, c := range []struct {
		name  string
		calls []Call
	}{
		{"one ride", []Call{reg(0, 1), assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1))}},
		{"two riders race; one wins, the other learns the version", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 10, ok(2, 1)),
			assign(2, "b", 1, 3, 9, Result{Code: "CONFLICT", Version: 2}),
			complete(1, "c", 1, 11, 12, ok(3, 1)),
			assign(2, "b2", 3, 13, 14, ok(4, 2)),
		}},
		{"concurrent calls in either order: the conflict came first", []Call{
			reg(0, 1),
			assign(2, "b", 2, 2, 10, Result{Code: "CONFLICT", Version: 1}),
			assign(1, "a", 1, 3, 9, ok(2, 1)),
		}},
		{"a call with no result that took effect explains a later conflict", []Call{
			reg(0, 1),
			unknown(assign(1, "a", 1, 2, 3, Result{})),
			assign(2, "b", 1, 4, 5, Result{Code: "CONFLICT", Version: 2}),
		}},
		{"a call with no result that never took effect", []Call{
			reg(0, 1),
			unknown(assign(1, "a", 1, 2, 3, Result{})),
			assign(2, "b", 1, 4, 5, ok(2, 1)),
		}},
		{"a retry of a key gets its first result", []Call{
			reg(0, 1),
			unknown(assign(1, "a", 1, 2, 3, Result{})),
			assign(1, "a", 1, 4, 5, Result{Code: "OK", Version: 2, Token: 1, Retried: true}),
			complete(1, "c", 1, 6, 7, ok(3, 1)),
			assign(1, "a", 1, 8, 9, Result{Code: "OK", Version: 2, Token: 1, Retried: true}),
		}},
		{"a stale token", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1)),
			assign(2, "b", 3, 6, 7, ok(4, 2)),
			complete(3, "c2", 1, 8, 9, Result{Code: "STALE_TOKEN", Version: 4, Token: 1}), // another client holding the old token
			complete(2, "c3", 2, 10, 11, ok(5, 2)),                                        // the current holder completes
		}},
	} {
		if res := check(t, c.calls); res != porcupine.Ok {
			t.Errorf("%s: %s, want Ok", c.name, res)
		}
	}
}

// Each history breaks one rule, and the checker must say so. "a stale version
// accepted" is the outline's planted bug: an assign that skips the version check.
func TestIllegalHistories(t *testing.T) {
	for _, c := range []struct {
		name  string
		calls []Call
	}{
		{"a stale version accepted", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1)),
			assign(2, "b", 1, 6, 7, ok(4, 2)),
		}},
		{"two winners", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 10, ok(2, 1)),
			assign(2, "b", 1, 3, 9, ok(2, 1)),
		}},
		{"an assigned vehicle assigned again", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)),
			assign(2, "b", 2, 4, 5, ok(3, 2)),
		}},
		{"a token not raised", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1)),
			assign(2, "b", 3, 6, 7, ok(4, 1)),
		}},
		{"a conflict with no reason", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, Result{Code: "CONFLICT", Version: 1}),
		}},
		{"a write lost: the conflict reports the old version", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)),
			assign(2, "b", 1, 4, 5, Result{Code: "CONFLICT", Version: 1}),
		}},
		{"a retry with another result", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)),
			assign(1, "a", 1, 4, 5, Result{Code: "OK", Version: 2, Token: 2, Retried: true}),
		}},
		{"a retry not marked as one", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)),
			assign(1, "a", 1, 4, 5, ok(2, 1)),
		}},
		{"a key applied twice", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1)),
			assign(1, "a", 3, 6, 7, ok(4, 2)),
		}},
		{"a stale token accepted: a complete with the last ride's token", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1)),
			assign(2, "b", 3, 6, 7, ok(4, 2)),
			complete(1, "c2", 1, 8, 9, ok(5, 2)),
		}},
		{"a completed ride completed again with a fresh key", []Call{
			reg(0, 1),
			assign(1, "a", 1, 2, 3, ok(2, 1)), complete(1, "c", 1, 4, 5, ok(3, 1)),
			complete(1, "c2", 1, 6, 7, ok(4, 1)),
		}},
		{"a read of the past: the second call ends before the first began", []Call{
			reg(0, 1),
			assign(1, "a", 1, 5, 6, ok(2, 1)),
			assign(2, "b", 2, 2, 3, Result{Code: "CONFLICT", Version: 2}),
		}},
	} {
		if res := check(t, c.calls); res != porcupine.Illegal {
			t.Errorf("%s: %s, want Illegal", c.name, res)
		}
	}
}

// An unknown outcome is placed at the end of time.
func TestUnknownOutcomeEndsAtTheEndOfTime(t *testing.T) {
	ops := Operations([]Call{reg(5, 6), unknown(assign(1, "a", 1, 7, 8, Result{}))})
	if ops[0].Call != 0 || ops[0].Return != int64(time.Millisecond) || ops[1].Call != int64(2*time.Millisecond) || ops[1].Return < 1<<62 {
		t.Fatalf("operations %+v", ops)
	}
}

// Merge folds the tries of a key where a later result settles them, and keeps them
// open where it does not.
func TestMergeFoldsSettledTries(t *testing.T) {
	retried := Result{Code: "OK", Version: 2, Token: 1, Retried: true}
	calls := []Call{
		reg(0, 1),
		unknown(assign(1, "a", 1, 2, 3, Result{})),
		unknown(assign(1, "a", 1, 4, 5, Result{})),
		assign(1, "a", 1, 6, 7, retried), // one of the two succeeded: one call, 2 to 7
		complete(1, "k", 1, 8, 9, ok(3, 1)),
		unknown(assign(2, "b", 2, 10, 11, Result{})),
		assign(2, "b", 2, 12, 13, Result{Code: "CONFLICT", Version: 3}), // refused: the earlier try is dropped
		unknown(assign(3, "c", 3, 14, 15, Result{})),
		assign(3, "c", 3, 16, 17, ok(4, 2)),          // fresh: the earlier try is dropped
		unknown(assign(3, "d", 4, 18, 19, Result{})), // nothing after it: kept open
	}
	m := Merge(calls)
	var got []string
	for _, c := range m {
		got = append(got, fmt.Sprintf("%s %d-%d %v %s", c.Key, c.Start.Sub(t0).Milliseconds(), c.End.Sub(t0).Milliseconds(), c.Unknown, c.Result.Code))
	}
	want := []string{" 0-1 false OK", "a 6-7 false OK", "k 8-9 false OK", "b 12-13 false CONFLICT", "c 16-17 false OK", "d 18-19 true ", "a 2-7 false OK"}
	if !slices.Equal(got, want) {
		t.Fatalf("merged:\n%q\nwant\n%q", got, want)
	}
	if !m[1].Result.Retried || m[len(m)-1].Result.Retried {
		t.Fatal("the answer must stay a retry, and the success put back must not be one")
	}
	if res := check(t, calls); res != porcupine.Ok {
		t.Fatalf("the history is %s", res)
	}
}

// Registration tries fold too: STALE_SEQ means an earlier try registered the vehicle.
func TestMergeFoldsRegistrationTries(t *testing.T) {
	calls := []Call{
		unknown(reg(0, 1)), unknown(reg(2, 3)),
		{Kind: Register, Vehicle: "v", Start: ms(4), End: ms(5), Result: Result{Code: "STALE_SEQ", Version: 1}},
		assign(1, "a", 1, 6, 7, ok(2, 1)),
	}
	m := Merge(calls)
	if len(m) != 3 || m[0].Result.Code != "STALE_SEQ" || m[2].Unknown || m[2].Start != ms(0) || m[2].End != ms(5) || m[2].Result != (Result{Code: "OK", Version: 1}) {
		t.Fatalf("merged %+v", m)
	}
	if res := check(t, calls); res != porcupine.Ok {
		t.Fatalf("the history is %s", res)
	}
	// A second registration after the first is answered STALE_SEQ and is not folded.
	calls = []Call{reg(0, 1), {Kind: Register, Vehicle: "v", Start: ms(2), End: ms(3), Result: Result{Code: "STALE_SEQ", Version: 1}}}
	if m := Merge(calls); len(m) != 2 || m[1].Result.Code != "STALE_SEQ" {
		t.Fatalf("merged %+v", m)
	}
}

// Folding must not hide a bad history: a retried success whose first try started
// after the vehicle was taken is still illegal.
func TestMergeKeepsIllegalHistoriesIllegal(t *testing.T) {
	calls := []Call{
		reg(0, 1),
		assign(1, "a", 1, 2, 3, ok(2, 1)),
		unknown(assign(2, "b", 1, 4, 5, Result{})),
		assign(2, "b", 1, 6, 7, Result{Code: "OK", Version: 2, Token: 1, Retried: true}),
	}
	if res := check(t, calls); res != porcupine.Illegal {
		t.Fatalf("the history is %s, want Illegal", res)
	}
	for _, c := range []struct {
		name  string
		calls []Call
	}{
		// A try of the key at another version cannot account for the success.
		{"a retried success after a try of another request", []Call{
			reg(0, 1),
			unknown(assign(1, "a", 5, 2, 3, Result{})),
			assign(1, "a", 1, 4, 5, Result{Code: "OK", Version: 2, Token: 1, Retried: true}),
		}},
		// The answer is still checked: STALE_SEQ must carry the vehicle's version.
		{"a STALE_SEQ with a wrong version", []Call{
			unknown(reg(0, 1)),
			{Kind: Register, Vehicle: "v", Start: ms(2), End: ms(3), Result: Result{Code: "STALE_SEQ", Version: 7}},
		}},
	} {
		if res := check(t, c.calls); res != porcupine.Illegal {
			t.Errorf("%s: %s, want Illegal", c.name, res)
		}
	}
}

// Nothing is put back for a request that already succeeded.
func TestMergeAfterASuccess(t *testing.T) {
	calls := []Call{
		reg(0, 1),
		assign(1, "a", 1, 2, 3, ok(2, 1)),
		unknown(assign(1, "a", 1, 4, 5, Result{})),
		assign(1, "a", 1, 6, 7, Result{Code: "OK", Version: 2, Token: 1, Retried: true}),
	}
	if res := check(t, calls); res != porcupine.Ok {
		t.Fatalf("the history is %s, want Ok", res)
	}
}
