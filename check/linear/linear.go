// Package linear checks that a recorded history of assignment calls is linearizable:
// that some order of the calls, each taking effect at one instant between its start and
// its end, explains every result the shard gave. The checker is Porcupine; the model
// here is a sequential description of one vehicle in the assignment state machine,
// written from the outline's assign flow and not from internal/assign's code.
//
// What the model knows of a vehicle: whether it is registered, its version, whether it
// is available or assigned, the fencing token of its latest assignment, and the results
// of the idempotency keys that succeeded on it. A call whose outcome is unknown (the
// call failed without a result) may have taken effect at any time after it started, or
// not at all: it is given an end at the end of time, which lets Porcupine place it
// anywhere after its start, last of all included, where it changes nothing checked.
//
// Not modelled: lease expiry (a run must end before any lease runs out), offline
// vehicles, renew, and assignment IDs (the fencing token names an assignment of a
// vehicle as well: tokens rise with each assignment of it).
package linear

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/anishathalye/porcupine"
)

// Kind is the kind of a call.
type Kind string

// The calls the model knows.
const (
	Register Kind = "register" // the vehicle's first update, available
	Assign   Kind = "assign"
	Complete Kind = "complete"
)

// Call is one recorded call.
type Call struct {
	Client  int
	Kind    Kind
	Vehicle string
	Key     string // the idempotency key; "" for register
	// Expected is an assign's expected version; Token is a complete's fencing token.
	Expected, Token uint64
	Start, End      time.Time
	// Unknown is set when the call failed without a result; Result is then ignored.
	Unknown bool
	Result  Result
}

// Result is what the shard answered.
type Result struct {
	Code    string // "OK", "CONFLICT", "NOT_FOUND", "STALE_TOKEN", "NOT_ACTIVE", ...
	Version uint64 // the vehicle's version in the result
	Token   uint64 // the assignment's fencing token, for an assign or complete that has one
	Retried bool
}

type input struct {
	kind            Kind
	vehicle, key    string
	expected, token uint64
}

type output struct {
	unknown bool
	res     Result
}

// keys is an immutable list of the keys that succeeded, newest first.
type keys struct {
	key  string
	res  Result
	next *keys
}

func (k *keys) find(key string) (Result, bool) {
	for ; k != nil; k = k.next {
		if k.key == key {
			return k.res, true
		}
	}
	return Result{}, false
}

func (k *keys) len() int {
	n := 0
	for ; k != nil; k = k.next {
		n++
	}
	return n
}

// state is one vehicle. It is a value: a step returns a new one.
type state struct {
	registered bool
	version    uint64
	assigned   bool
	token      uint64
	keys       *keys
}

// apply is the vehicle's sequential behaviour: the result of a fresh call (one whose key
// has not succeeded before) and the state after it.
func apply(s state, in input) (Result, state) {
	switch in.kind {
	case Register:
		if s.registered {
			return Result{Code: "STALE_SEQ", Version: s.version}, s
		}
		s.registered, s.version = true, 1
		return Result{Code: "OK", Version: 1}, s
	case Assign:
		switch {
		case !s.registered:
			return Result{Code: "NOT_FOUND"}, s
		case s.assigned || s.version != in.expected:
			return Result{Code: "CONFLICT", Version: s.version}, s
		}
		s.assigned, s.token, s.version = true, s.token+1, s.version+1
		return Result{Code: "OK", Version: s.version, Token: s.token}, s
	case Complete:
		switch {
		case !s.registered || in.token == 0 || in.token > s.token:
			return Result{Code: "NOT_FOUND"}, s // no assignment has this token
		case in.token != s.token:
			return Result{Code: "STALE_TOKEN", Version: s.version, Token: in.token}, s
		case !s.assigned:
			return Result{Code: "NOT_ACTIVE", Version: s.version, Token: in.token}, s
		}
		s.assigned, s.version = false, s.version+1
		return Result{Code: "OK", Version: s.version, Token: s.token}, s
	}
	return Result{Code: "UNMODELLED"}, s
}

func step(st, in, out any) (bool, any) {
	s, i, o := st.(state), in.(input), out.(output)
	if i.key != "" {
		if r, ok := s.keys.find(i.key); ok {
			// A key that succeeded returns its first result, marked as a retry.
			r.Retried = true
			return o.unknown || o.res == r, s
		}
	}
	r, next := apply(s, i)
	if r.Code == "OK" && i.key != "" {
		next.keys = &keys{key: i.key, res: r, next: s.keys}
	}
	return o.unknown || o.res == r, next
}

// Model is the Porcupine model: one partition for each vehicle.
var Model = porcupine.Model{
	Partition: func(h []porcupine.Operation) [][]porcupine.Operation {
		by := map[string][]porcupine.Operation{}
		var order []string
		for _, op := range h {
			v := op.Input.(input).vehicle
			if _, ok := by[v]; !ok {
				order = append(order, v)
			}
			by[v] = append(by[v], op)
		}
		out := make([][]porcupine.Operation, 0, len(order))
		for _, v := range order {
			out = append(out, by[v])
		}
		return out
	},
	Init: func() any { return state{} },
	Step: step,
	Equal: func(a, b any) bool {
		x, y := a.(state), b.(state)
		if x.registered != y.registered || x.version != y.version || x.assigned != y.assigned || x.token != y.token || x.keys.len() != y.keys.len() {
			return false
		}
		for k := x.keys; k != nil; k = k.next {
			if r, ok := y.keys.find(k.key); !ok || r != k.res {
				return false
			}
		}
		return true
	},
	DescribeOperation: func(in, out any) string {
		i, o := in.(input), out.(output)
		res := "unknown"
		if !o.unknown {
			res = fmt.Sprintf("%s v%d t%d", o.res.Code, o.res.Version, o.res.Token)
			if o.res.Retried {
				res += " retried"
			}
		}
		switch i.kind {
		case Assign:
			return fmt.Sprintf("assign %s at v%d -> %s", i.key, i.expected, res)
		case Complete:
			return fmt.Sprintf("complete t%d -> %s", i.token, res)
		}
		return fmt.Sprintf("%s -> %s", i.kind, res)
	},
	DescribeState: func(st any) string {
		s := st.(state)
		return fmt.Sprintf("v%d assigned=%v t%d keys=%d", s.version, s.assigned, s.token, s.keys.len())
	},
}

// Operations turns the calls into Porcupine's operations. Times are nanoseconds after
// the earliest start; an unknown outcome ends at the end of time.
func Operations(calls []Call) []porcupine.Operation {
	var t0 time.Time
	for _, c := range calls {
		if t0.IsZero() || c.Start.Before(t0) {
			t0 = c.Start
		}
	}
	ops := make([]porcupine.Operation, 0, len(calls))
	for _, c := range calls {
		op := porcupine.Operation{
			ClientId: c.Client,
			Input:    input{kind: c.Kind, vehicle: c.Vehicle, key: c.Key, expected: c.Expected, token: c.Token},
			Call:     c.Start.Sub(t0).Nanoseconds(),
			Output:   output{unknown: c.Unknown, res: c.Result},
			Return:   c.End.Sub(t0).Nanoseconds(),
		}
		if c.Unknown {
			op.Return = math.MaxInt64
		}
		ops = append(ops, op)
	}
	return ops
}

// Merge folds the tries of one idempotency key together, where what a later try
// returned settles what the earlier ones did. Every try of a key carries the same
// request. When a try with a result follows tries without one:
//
//   - a fresh success: the earlier tries changed nothing (a refusal changes nothing; a
//     try applied after the success is a retry), so they are dropped;
//   - a retried success: exactly one earlier try succeeded, at some instant between
//     the first try's start and this try's end. The tries become one call over that
//     interval, with the result unmarked as a retry;
//   - a refusal: no earlier try succeeded before it (that would make this try a
//     retried success), and none can succeed after it: versions only rise, an assign
//     succeeds only at the version it names, and a token refused stays refused. In
//     the model, such a try changes nothing wherever it is placed, so dropping it
//     changes no verdict; the tries are dropped.
//
// A vehicle's registration tries are folded the same way: they carry the same request,
// which its seq makes idempotent, and a STALE_SEQ answer plays the part of a retried
// success (an earlier try registered the vehicle).
//
// Tries with no result and no later try with one stay open to the end of time. Each
// of those multiplies the orders Porcupine must try, which is why the rest are folded.
func Merge(calls []Call) []Call {
	byKey := map[string][]int{}
	for i, c := range calls {
		switch {
		case c.Kind == Register:
			byKey[c.Vehicle] = append(byKey[c.Vehicle], i)
		case c.Key != "":
			byKey[c.Vehicle+"\x00"+c.Key] = append(byKey[c.Vehicle+"\x00"+c.Key], i)
		}
	}
	drop := make([]bool, len(calls))
	merged := append([]Call(nil), calls...)
	for _, idx := range byKey {
		slices.SortFunc(idx, func(a, b int) int { return calls[a].Start.Compare(calls[b].Start) })
		first := -1 // the first try with no result since the last try with one
		for _, i := range idx {
			c := calls[i]
			if c.Unknown {
				if first < 0 {
					first = i
				}
				continue
			}
			if first >= 0 {
				for _, j := range idx {
					if calls[j].Unknown && !calls[j].Start.Before(calls[first].Start) && calls[j].Start.Before(c.Start) {
						drop[j] = true
					}
				}
				switch {
				case c.Result.Code == "OK" && c.Result.Retried:
					merged[i].Start = calls[first].Start
					merged[i].Result.Retried = false
				case c.Kind == Register && c.Result.Code == "STALE_SEQ":
					merged[i].Start = calls[first].Start
					merged[i].Result = Result{Code: "OK", Version: 1}
				}
			}
			first = -1
		}
	}
	out := make([]Call, 0, len(calls))
	for i, c := range merged {
		if !drop[i] {
			out = append(out, c)
		}
	}
	return out
}

// Check checks the calls, after Merge, for at most timeout. It returns Porcupine's verdict and what
// it needs to draw the history (porcupine.VisualizePath).
func Check(calls []Call, timeout time.Duration) (porcupine.CheckResult, porcupine.LinearizationInfo) {
	return porcupine.CheckOperationsVerbose(Model, Operations(Merge(calls)), timeout)
}
