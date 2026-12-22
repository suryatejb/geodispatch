package assign

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const t0 = int64(1_800_000_000) * int64(time.Second)

// applier applies commands at consecutive log indexes.
type applier struct {
	t *testing.T
	m *Machine
}

func newApplier(t *testing.T) *applier {
	t.Helper()
	m, err := New(DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	return &applier{t, m}
}

func (a *applier) do(c Command) Result {
	a.t.Helper()
	r, err := a.m.Apply(a.m.AppliedIndex()+1, c)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := a.m.Check(); err != nil {
		a.t.Fatalf("after %+v: %v", c, err)
	}
	return r
}

func update(id string, seq uint64, st VehicleStatus, at int64) Command {
	return Command{Kind: UpdateVehicle, At: at, VehicleID: id, Seq: seq, Status: st}
}

func assignCmd(id, rider, key string, version uint64, at int64) Command {
	return Command{Kind: Assign, At: at, VehicleID: id, RiderID: rider, IdempotencyKey: key, ExpectedVersion: version}
}

// The life of one assignment, and the conditions an assign must meet.
func TestAssignmentLife(t *testing.T) {
	a := newApplier(t)
	if r := a.do(assignCmd("v1", "r1", "k1", 1, t0)); r.Code != NotFound {
		t.Errorf("assign to an unknown vehicle: %v", r.Code)
	}
	a.do(update("v1", 1, Available, t0))
	if r := a.do(assignCmd("v1", "r1", "k1", 2, t0)); r.Code != Conflict {
		t.Errorf("assign at the wrong version: %v", r.Code)
	}
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	if r.Code != OK || r.Assignment.FencingToken != 1 || r.Vehicle.Status != Assigned || r.Vehicle.Version != 2 {
		t.Fatalf("assign: %+v", r)
	}
	id := r.Assignment.ID
	if r := a.do(assignCmd("v1", "r2", "k2", 2, t0)); r.Code != Conflict {
		t.Errorf("assigning an assigned vehicle: %v", r.Code)
	}
	// Location updates while assigned change neither the status nor the version.
	if r := a.do(update("v1", 2, Available, t0)); r.Vehicle.Status != Assigned || r.Vehicle.Version != 2 {
		t.Errorf("an update ended the assignment: %+v", r.Vehicle)
	}
	if r := a.do(Command{Kind: Renew, At: t0 + 10, AssignmentID: id, FencingToken: 1}); r.Code != OK ||
		r.Assignment.LeaseExpiry != t0+10+int64(DefaultConfig.Lease) {
		t.Errorf("renew: %+v", r)
	}
	if r := a.do(Command{Kind: Complete, At: t0 + 20, AssignmentID: id, FencingToken: 1, IdempotencyKey: "c1"}); r.Code != OK ||
		r.Vehicle.Status != Available || r.Vehicle.Version != 3 {
		t.Errorf("complete: %+v", r)
	}
	if r := a.do(Command{Kind: Complete, At: t0 + 30, AssignmentID: id, FencingToken: 1}); r.Code != NotActive {
		t.Errorf("completing twice without a key: %v", r.Code)
	}
	if r := a.do(Command{Kind: Complete, At: t0 + 30, AssignmentID: id, FencingToken: 1, IdempotencyKey: "c1"}); r.Code != OK {
		t.Errorf("a retried complete with its key: %v, want the first result", r.Code)
	}
	// The next assignment gets a higher token; the old one no longer works.
	r = a.do(assignCmd("v1", "r2", "k2", 3, t0+40))
	if r.Code != OK || r.Assignment.FencingToken != 2 {
		t.Fatalf("second assign: %+v", r)
	}
	if r := a.do(Command{Kind: Renew, At: t0 + 50, AssignmentID: id, FencingToken: 1}); r.Code != StaleToken {
		t.Errorf("renewing with the old token: %v", r.Code)
	}
	if r := a.do(Command{Kind: Complete, At: t0 + 50, AssignmentID: r.Assignment.ID, FencingToken: 1}); r.Code != StaleToken {
		t.Errorf("completing the new assignment with the old token: %v", r.Code)
	}
}

func TestIdempotencyKeys(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	a.do(update("v2", 1, Available, t0))
	// A conflict is not remembered: the same ride request tries the next candidate.
	a.do(assignCmd("v1", "r9", "busy", 1, t0))
	if r := a.do(assignCmd("v1", "r1", "k1", 1, t0)); r.Code != Conflict {
		t.Fatalf("v1 should be taken: %v", r.Code)
	}
	first := a.do(assignCmd("v2", "r1", "k1", 1, t0))
	if first.Code != OK {
		t.Fatalf("the next candidate: %v", first.Code)
	}
	// Any retry with the key gets the same assignment, whatever vehicle it names.
	for _, retry := range []Command{assignCmd("v2", "r1", "k1", 1, t0+1), assignCmd("v1", "r1", "k1", 2, t0+2)} {
		if r := a.do(retry); r.Code != OK || r.Assignment.ID != first.Assignment.ID {
			t.Errorf("retry %+v: %+v, want assignment %s", retry, r, first.Assignment.ID)
		}
	}
	if r := a.do(Command{Kind: Complete, At: t0 + 3, AssignmentID: first.Assignment.ID, FencingToken: 1, IdempotencyKey: "k1"}); r.Code != Invalid {
		t.Errorf("a key reused by another kind of command: %v", r.Code)
	}
	// After the retention, the key is forgotten.
	a.do(Command{Kind: Expire, At: t0 + int64(DefaultConfig.KeyRetention)})
	if _, ok := a.m.keys["k1"]; ok {
		t.Error("the key outlived its retention")
	}
}

// A key whose assignment is still active outlives the retention: forgetting it would let a
// retry make a second assignment.
func TestKeyOfAnActiveAssignmentIsKept(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	a.do(update("v2", 1, Available, t0))
	first := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	keep := int64(DefaultConfig.KeyRetention)
	for at := t0 + 20*int64(time.Second); at < t0+keep+int64(time.Minute); at += 20 * int64(time.Second) {
		if r := a.do(Command{Kind: Renew, At: at, AssignmentID: first.Assignment.ID, FencingToken: 1}); r.Code != OK {
			t.Fatalf("renew at +%v: %v", time.Duration(at-t0), r.Code)
		}
	}
	a.do(Command{Kind: Expire, At: t0 + keep + int64(time.Minute)})
	if r := a.do(assignCmd("v2", "r1", "k1", 1, t0+keep+int64(time.Minute))); r.Code != OK || r.Assignment.ID != first.Assignment.ID {
		t.Fatalf("a retry after the retention, while the first assignment is active: %+v", r)
	}
	if v, _ := a.m.Vehicle("v2"); v.Status != Available {
		t.Errorf("the retry took a second vehicle: %+v", v)
	}
}

// A key reused for another rider or assignment is a client's mistake, and is refused.
func TestKeyReusedForAnotherRequest(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	a.do(update("v2", 1, Available, t0))
	r1 := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	if r := a.do(assignCmd("v2", "r2", "k1", 1, t0)); r.Code != Invalid {
		t.Errorf("the key of r1's request used for r2: %v", r.Code)
	}
	r2 := a.do(assignCmd("v2", "r2", "k2", 1, t0))
	a.do(Command{Kind: Complete, At: t0 + 1, AssignmentID: r1.Assignment.ID, FencingToken: 1, IdempotencyKey: "c"})
	if r := a.do(Command{Kind: Complete, At: t0 + 2, AssignmentID: r2.Assignment.ID, FencingToken: 1, IdempotencyKey: "c"}); r.Code != Invalid {
		t.Errorf("a complete's key used for another assignment: %v", r.Code)
	}
	if v, _ := a.m.Vehicle("v2"); v.Status != Assigned {
		t.Errorf("the refused complete freed the vehicle: %+v", v)
	}
}

func TestLeasesExpire(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	lease := int64(DefaultConfig.Lease)
	if e := a.do(Command{Kind: Expire, At: t0 + lease - 1}); e.Expired != 0 {
		t.Errorf("expired %d before the lease ran out", e.Expired)
	}
	if e := a.do(Command{Kind: Expire, At: t0 + lease}); e.Expired != 1 {
		t.Errorf("expired %d when the lease ran out, want 1", e.Expired)
	}
	if v, _ := a.m.Vehicle("v1"); v.Status != Available {
		t.Errorf("vehicle after expiry: %+v", v)
	}
	if c := a.do(Command{Kind: Complete, At: t0 + lease + 1, AssignmentID: r.Assignment.ID, FencingToken: 1}); c.Code != NotActive {
		t.Errorf("completing an expired assignment: %v", c.Code)
	}
}

func TestApplyOrder(t *testing.T) {
	m, _ := New(DefaultConfig)
	if _, err := m.Apply(2, update("v1", 1, Available, t0)); !errors.Is(err, ErrGap) {
		t.Errorf("index 2 first: %v", err)
	}
	if _, err := m.Apply(1, update("v1", 1, Available, t0)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(1, update("v1", 2, Available, t0)); !errors.Is(err, ErrAlreadyApplied) {
		t.Errorf("index 1 again: %v", err)
	}
	if v, _ := m.Vehicle("v1"); v.LastSeq != 1 {
		t.Errorf("a replayed index changed the state: %+v", v)
	}
}

func TestInvalidCommands(t *testing.T) {
	long := strings.Repeat("é", MaxIDLength+1)
	for name, c := range map[string]Command{
		"no time":              {Kind: UpdateVehicle, VehicleID: "v", Seq: 1, Status: Available},
		"unknown kind":         {Kind: 99, At: t0},
		"update seq 0":         update("v", 0, Available, t0),
		"update to assigned":   update("v", 1, Assigned, t0),
		"update with a key":    {Kind: UpdateVehicle, At: t0, VehicleID: "v", Seq: 1, Status: Available, IdempotencyKey: "k"},
		"assign without key":   assignCmd("v", "r", "", 1, t0),
		"assign without rider": assignCmd("v", "", "k", 1, t0),
		"assign version 0":     assignCmd("v", "r", "k", 0, t0),
		"vehicle ID too long":  update(long, 1, Available, t0),
		"vehicle ID not UTF-8": update("\xff", 1, Available, t0),
		"complete no token":    {Kind: Complete, At: t0, AssignmentID: "a1"},
		"renew with a key":     {Kind: Renew, At: t0, AssignmentID: "a1", FencingToken: 1, IdempotencyKey: "k"},
		"expire with vehicle":  {Kind: Expire, At: t0, VehicleID: "v"},
		"expire with a key":    {Kind: Expire, At: t0, IdempotencyKey: "k"},
		"update with a rider":  {Kind: UpdateVehicle, At: t0, VehicleID: "v", Seq: 1, Status: Available, RiderID: "r"},
		"assign with a seq":    {Kind: Assign, At: t0, VehicleID: "v", RiderID: "r", IdempotencyKey: "k", ExpectedVersion: 1, Seq: 3},
		"assign with a token":  {Kind: Assign, At: t0, VehicleID: "v", RiderID: "r", IdempotencyKey: "k", ExpectedVersion: 1, FencingToken: 1},
		// An unused field with invalid UTF-8: found by FuzzApply (testdata/fuzz/FuzzApply).
		"complete with vehicle":   {Kind: Complete, At: t0, AssignmentID: "a1", FencingToken: 1, VehicleID: "\xff"},
		"renew with a version":    {Kind: Renew, At: t0, AssignmentID: "a1", FencingToken: 1, ExpectedVersion: 1},
		"assignment ID not UTF-8": {Kind: Renew, At: t0, AssignmentID: "\xff", FencingToken: 1},
		"assignment ID too long":  {Kind: Complete, At: t0, AssignmentID: long, FencingToken: 1},
		"time too far ahead":      update("v", 1, Available, math.MaxInt64-int64(DefaultConfig.KeyRetention)+1),
	} {
		a := newApplier(t)
		if r := a.do(c); r.Code != Invalid {
			t.Errorf("%s: %v, want invalid", name, r.Code)
		}
	}
}

func TestCommandEncoding(t *testing.T) {
	c := assignCmd("v1", "r1", "k1", 3, t0)
	got, err := DecodeCommand(EncodeCommand(c))
	if err != nil || got != c {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	for name, b := range map[string]string{
		"newer format":  `{"format":2,"command":{"kind":1}}`,
		"unknown field": `{"format":1,"command":{"kind":1,"color":"red"}}`,
		"trailing data": `{"format":1,"command":{"kind":1}} {}`,
		"not JSON":      `kind=1`,
	} {
		if _, err := DecodeCommand([]byte(b)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// stateOf is the snapshot without the applied index, to compare states.
func stateOf(m *Machine) []byte {
	idx := m.appliedIndex
	m.appliedIndex = 0
	defer func() { m.appliedIndex = idx }()
	return m.Snapshot()
}

// The outline's invariants, on random command sequences over a few vehicles, riders and
// keys:
//   - 1: a vehicle has at most one active assignment (Check, after every command);
//   - 3: one idempotency key never yields two different assignments;
//   - 4: a vehicle's applied seq never goes backwards;
//   - 6: a stale fencing token changes nothing.
//
// And: a command that doesn't succeed changes nothing; a snapshot taken at any point
// restores to a machine that behaves the same from there on.
func TestInvariantsHoldForAnySequence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m, _ := New(Config{Lease: 100, KeyRetention: 1000})
		var restored *Machine
		vehicles := []string{"v1", "v2", "v3"}
		keys := []string{"k1", "k2", "k3", "k4", "k5"}
		lastSeq := map[string]uint64{}
		byKey := map[string]string{}
		var ids []string
		now := t0
		steps := rapid.IntRange(1, 200).Draw(rt, "steps")
		snapAt := rapid.IntRange(0, steps).Draw(rt, "snapshot at")
		for i := range steps {
			if i == snapAt {
				r, err := Restore(m.cfg, m.Snapshot())
				if err != nil {
					rt.Fatalf("restore at step %d: %v", i, err)
				}
				restored = r
			}
			now += rapid.Int64Range(0, 40).Draw(rt, "dt")
			v := rapid.SampledFrom(vehicles).Draw(rt, "vehicle")
			rider := rapid.SampledFrom([]string{"r1", "r2"}).Draw(rt, "rider")
			cur, _ := m.Vehicle(v)
			var c Command
			switch rapid.IntRange(0, 4).Draw(rt, "kind") {
			case 0:
				c = update(v, uint64(rapid.IntRange(1, 30).Draw(rt, "seq")), rapid.SampledFrom([]VehicleStatus{Available, Offline}).Draw(rt, "status"), now)
			case 1:
				version := cur.Version
				if rapid.Bool().Draw(rt, "wrong version") {
					version = uint64(rapid.IntRange(1, 10).Draw(rt, "version"))
				}
				c = assignCmd(v, rider, rapid.SampledFrom(keys).Draw(rt, "key"), version, now)
			case 2, 3:
				kind := Complete
				if rapid.Bool().Draw(rt, "renew") {
					kind = Renew
				}
				id := "a0"
				if len(ids) > 0 {
					id = rapid.SampledFrom(ids).Draw(rt, "assignment")
				}
				c = Command{Kind: kind, At: now, AssignmentID: id, FencingToken: uint64(rapid.IntRange(1, 5).Draw(rt, "token"))}
			case 4:
				c = Command{Kind: Expire, At: now}
			}
			before := stateOf(m)
			r, err := m.Apply(m.AppliedIndex()+1, c)
			if err != nil {
				rt.Fatal(err)
			}
			if restored != nil {
				r2, err := restored.Apply(restored.AppliedIndex()+1, c)
				if err != nil || !resultsEqual(r, r2) {
					rt.Fatalf("restored machine gave %+v (%v), original %+v", r2, err, r)
				}
			}
			if err := m.Check(); err != nil {
				rt.Fatalf("invariant 1, after %+v: %v", c, err)
			}
			if r.Code != OK && !bytes.Equal(before, stateOf(m)) {
				rt.Fatalf("%v result changed the state: %+v", r.Code, c)
			}
			if c.Kind == Complete || c.Kind == Renew {
				if a, ok := m.assignments[c.AssignmentID]; ok && c.FencingToken != a.FencingToken && r.Code != StaleToken {
					rt.Fatalf("invariant 6: stale token %d for %s (token %d) gave %v", c.FencingToken, a.ID, a.FencingToken, r.Code)
				}
			}
			if c.Kind == Assign && r.Code == OK {
				prev, seen := byKey[c.IdempotencyKey]
				if seen && prev != r.Assignment.ID {
					rt.Fatalf("invariant 3: key %s gave %s and then %s", c.IdempotencyKey, prev, r.Assignment.ID)
				}
				// Only a key that already succeeded may answer OK for a vehicle that
				// wasn't available at the expected version.
				if !seen && (cur.Status != Available || cur.Version != c.ExpectedVersion) {
					rt.Fatalf("assigned %s although it was %v at %d, not at %d", v, cur.Status, cur.Version, c.ExpectedVersion)
				}
				byKey[c.IdempotencyKey] = r.Assignment.ID
				ids = append(ids, r.Assignment.ID)
			}
			if c.Kind == Expire {
				for k := range byKey {
					if _, kept := m.keys[k]; !kept {
						delete(byKey, k) // forgotten after the retention: a new assignment is allowed
					}
				}
			}
			for _, id := range vehicles {
				if got, _ := m.Vehicle(id); got.LastSeq < lastSeq[id] {
					rt.Fatalf("invariant 4: %s seq went from %d to %d", id, lastSeq[id], got.LastSeq)
				} else {
					lastSeq[id] = got.LastSeq
				}
			}
		}
		if restored != nil && !bytes.Equal(m.Snapshot(), restored.Snapshot()) {
			rt.Fatal("the restored machine ended in another state")
		}
	})
}

func resultsEqual(a, b Result) bool { return reflect.DeepEqual(a, b) }

func TestRestoreRefusesBadSnapshots(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	a.do(update("v2", 1, Available, t0))
	a.do(assignCmd("v1", "r1", "k1", 1, t0))
	good := a.m.Snapshot()
	if _, err := Restore(DefaultConfig, good); err != nil {
		t.Fatalf("a good snapshot: %v", err)
	}
	// Each change is made to the decoded snapshot and encoded again, so that it reaches
	// the state checks rather than failing on its form.
	changed := func(change func(*snapshot)) []byte {
		var s snapshot
		if err := json.Unmarshal(good, &s); err != nil {
			t.Fatal(err)
		}
		change(&s)
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, c := range map[string]struct {
		b    []byte
		want string // in the error
	}{
		"newer format":        {bytes.Replace(good, []byte(`"format":1`), []byte(`"format":2`), 1), "format 2"},
		"unknown field":       {bytes.Replace(good, []byte(`"format":1`), []byte(`"format":1,"x":0`), 1), "unknown field"},
		"not canonical":       {append(append([]byte{}, good...), ' '), "canonical"},
		"vehicle freed":       {changed(func(s *snapshot) { s.Vehicles[0].Status = Available }), "holds assignment"},
		"vehicle status 9":    {changed(func(s *snapshot) { s.Vehicles[1].Status = 9 }), "status(9)"},
		"vehicle version 0":   {changed(func(s *snapshot) { s.Vehicles[1].Version = 0 }), "version 0"},
		"assignment state 0":  {changed(func(s *snapshot) { s.Assignments[0].State = 0 }), "state(0)"},
		"counter set back":    {changed(func(s *snapshot) { s.Created = 0 }), "not one of a1 to a0"},
		"vehicle dropped":     {changed(func(s *snapshot) { s.Vehicles = s.Vehicles[1:] }), "unknown vehicle"},
		"assignment dropped":  {changed(func(s *snapshot) { s.Assignments = nil }), "not active"},
		"token above vehicle": {changed(func(s *snapshot) { s.Assignments[0].FencingToken = 2 }), "token 2"},
		"lease differs":       {changed(func(s *snapshot) { s.Assignments[0].LeaseExpiry++ }), "lease"},
		"key of a failure":    {changed(func(s *snapshot) { s.Keys[0].Result.Code = Conflict }), "idempotency key k1"},
		"vehicle twice":       {changed(func(s *snapshot) { s.Vehicles[1] = s.Vehicles[0] }), "twice"},
	} {
		_, err := Restore(DefaultConfig, c.b)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.want)
		}
	}
}

// Commands from the log may be anything: none may panic, break the state's rules, or
// change the state without succeeding. The fuzzer sets the command's fields directly, so
// that it reaches edge values (times near the limit, empty and long IDs) quickly.
func FuzzApply(f *testing.F) {
	f.Add(uint8(UpdateVehicle), t0, "v1", "", "", "", uint64(5), uint8(Available), uint64(0), uint64(0))
	f.Add(uint8(Assign), t0, "v1", "r1", "k1", "", uint64(0), uint8(0), uint64(1), uint64(0))
	f.Add(uint8(Assign), t0, "v2", "r1", "k0", "", uint64(0), uint8(0), uint64(1), uint64(0))
	f.Add(uint8(Complete), t0, "", "", "c", "a1", uint64(0), uint8(0), uint64(0), uint64(1))
	f.Add(uint8(Renew), t0, "", "", "", "a1", uint64(0), uint8(0), uint64(0), uint64(1))
	f.Add(uint8(Expire), t0+int64(time.Hour), "", "", "", "", uint64(0), uint8(0), uint64(0), uint64(0))
	f.Fuzz(func(t *testing.T, kind uint8, at int64, vehicle, rider, key, assignment string,
		seq uint64, status uint8, version, token uint64) {
		c := Command{Kind: Kind(kind), At: at, VehicleID: vehicle, RiderID: rider, IdempotencyKey: key,
			AssignmentID: assignment, Seq: seq, Status: VehicleStatus(status), ExpectedVersion: version, FencingToken: token}
		a := newApplier(t)
		a.do(update("v1", 1, Available, t0))
		a.do(update("v2", 1, Available, t0))
		a.do(assignCmd("v2", "r1", "k0", 1, t0))
		before := stateOf(a.m)
		r := a.do(c) // fails the test if the state breaks its rules
		if r.Code != OK && !bytes.Equal(before, stateOf(a.m)) {
			t.Fatalf("%v result changed the state: %+v", r.Code, c)
		}
		// A command that was not refused must also survive the log: encoded, then decoded,
		// it is the same command. (A refused one may not: JSON replaces invalid UTF-8.)
		if r.Code == Invalid {
			return
		}
		if got, err := DecodeCommand(EncodeCommand(c)); err != nil || got != c {
			t.Fatalf("encoding round trip: %+v, %v; want %+v", got, err, c)
		}
	})
}

// A snapshot from disk or from another replica may be anything: Restore must refuse it or
// return a machine that passes its checks and encodes back to the same bytes.
func FuzzRestore(f *testing.F) {
	m, _ := New(DefaultConfig)
	for i, c := range []Command{update("v1", 1, Available, t0), update("v2", 3, Offline, t0),
		assignCmd("v1", "r1", "k1", 1, t0)} {
		if _, err := m.Apply(uint64(i+1), c); err != nil {
			f.Fatal(err)
		}
	}
	f.Add(m.Snapshot())
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := Restore(DefaultConfig, data)
		if err != nil {
			return
		}
		if err := r.Check(); err != nil {
			t.Fatalf("restored a machine that fails its checks: %v", err)
		}
		if !bytes.Equal(r.Snapshot(), data) {
			t.Fatal("restored a snapshot that does not encode back to itself")
		}
	})
}
