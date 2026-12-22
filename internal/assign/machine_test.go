package assign

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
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

// advance applies Expire commands until the machine's time reaches to, a lease at a
// time: the most one command may move the time.
func (a *applier) advance(to int64) {
	a.t.Helper()
	for a.m.now < to {
		a.do(Command{Kind: Expire, At: min(to, a.m.now+int64(a.m.cfg.Lease))})
	}
}

// encode is EncodeCommand for a command known to be encodable.
func encode(t testing.TB, c Command) []byte {
	t.Helper()
	b, err := EncodeCommand(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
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
		if r := a.do(retry); r.Code != OK || !r.Retried || r.Assignment.ID != first.Assignment.ID {
			t.Errorf("retry %+v: %+v, want assignment %s", retry, r, first.Assignment.ID)
		}
	}
	if r := a.do(Command{Kind: Complete, At: t0 + 3, AssignmentID: first.Assignment.ID, FencingToken: 1, IdempotencyKey: "k1"}); r.Code != Invalid {
		t.Errorf("a key reused by another kind of command: %v", r.Code)
	}
	// After the retention (and the skew allowance), the key is forgotten.
	keep := int64(DefaultConfig.KeyRetention + DefaultConfig.MaxClockSkew)
	a.do(Command{Kind: Complete, At: t0 + 4, AssignmentID: first.Assignment.ID, FencingToken: 1})
	a.advance(t0 + keep - 1)
	if _, ok := a.m.keys["k1"]; !ok {
		t.Error("the key was forgotten before its retention")
	}
	a.advance(t0 + keep)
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

// A rider may hold several active assignments at once: this is deliberate, and not an
// invariant. Assignments are sharded by vehicle, so a limit per rider would need the
// shards of the rider's vehicles to agree on every assign. Each request has its own
// key. The assignments stay active together: a renewal keeps each one past the lease
// the others' Expire would end, a completed one leaves the others active, and they
// survive a snapshot. (a.do runs the machine's own Check after every command.)
func TestRiderMayHoldSeveralAssignments(t *testing.T) {
	a := newApplier(t)
	vehicles := []string{"v1", "v2", "v3"}
	for _, v := range vehicles {
		a.do(update(v, 1, Available, t0))
	}
	var ids []string
	for i, v := range vehicles {
		r := a.do(assignCmd(v, "r1", fmt.Sprintf("k%d", i+1), 1, t0+int64(i)))
		if r.Code != OK || r.Retried || r.Assignment.RiderID != "r1" {
			t.Fatalf("assign %s to r1, who already holds %d: %+v", v, i, r)
		}
		ids = append(ids, r.Assignment.ID)
	}
	// Each lease ends at about t0+30 s. Renewed at t0+20 s, each lasts to t0+50 s, so the
	// Expire at t0+40 s, past the old end and the clock skew, must end none of them.
	lease := int64(DefaultConfig.Lease)
	for _, id := range ids {
		if r := a.do(Command{Kind: Renew, At: t0 + lease*2/3, AssignmentID: id, FencingToken: 1}); r.Code != OK {
			t.Fatalf("renew %s: %v", id, r.Code)
		}
	}
	a.do(Command{Kind: Expire, At: t0 + lease*4/3})
	active := func(m *Machine, when string, want []string) {
		t.Helper()
		for i, id := range ids {
			as, ok := m.Assignment(id)
			if slices.Contains(want, id) && (!ok || as.State != Active || as.RiderID != "r1" || as.VehicleID != vehicles[i]) {
				t.Errorf("%s, assignment %s: %+v, %v; want it active, on %s", when, id, as, ok, vehicles[i])
			}
		}
	}
	active(a.m, "after the renewals and an Expire", ids)
	// Completing one of the rider's rides leaves the others as they were.
	if r := a.do(Command{Kind: Complete, At: t0 + lease*4/3, AssignmentID: ids[0], FencingToken: 1}); r.Code != OK {
		t.Fatalf("complete %s: %v", ids[0], r.Code)
	}
	active(a.m, "after the first ride was completed", ids[1:])
	m, err := Restore(DefaultConfig, a.m.Snapshot())
	if err != nil {
		t.Fatalf("a snapshot with two active assignments of one rider: %v", err)
	}
	active(m, "after the snapshot", ids[1:])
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
	// A lease lapses once the time is past its expiry by the allowed clock skew.
	lapse := int64(DefaultConfig.Lease + DefaultConfig.MaxClockSkew)
	if e := a.do(Command{Kind: Expire, At: t0 + lapse - 1}); e.Expired != 0 {
		t.Errorf("expired %d before the lease and the skew allowance ran out", e.Expired)
	}
	if e := a.do(Command{Kind: Expire, At: t0 + lapse}); e.Expired != 1 {
		t.Errorf("expired %d when the lease ran out, want 1", e.Expired)
	}
	if v, _ := a.m.Vehicle("v1"); v.Status != Available {
		t.Errorf("vehicle after expiry: %+v", v)
	}
	if c := a.do(Command{Kind: Complete, At: t0 + lapse + 1, AssignmentID: r.Assignment.ID, FencingToken: 1}); c.Code != NotActive {
		t.Errorf("completing an expired assignment: %v", c.Code)
	}
}

// A lapsed lease is not revived by a renewal that arrives before the Expire that would
// end it, and is not completed either.
func TestLapsedLeaseIsNotRenewed(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	lapse := int64(DefaultConfig.Lease + DefaultConfig.MaxClockSkew)
	renew := Command{Kind: Renew, At: t0 + lapse - 1, AssignmentID: r.Assignment.ID, FencingToken: 1}
	if got := a.do(renew); got.Code != OK {
		t.Fatalf("a renewal within the lease and skew: %v", got.Code)
	}
	renewed := t0 + lapse - 1 + int64(DefaultConfig.Lease)
	a.do(update("v1", 2, Available, renewed)) // the time reaches the renewed lease's end
	for _, kind := range []Kind{Renew, Complete} {
		late := Command{Kind: kind, At: renewed + int64(DefaultConfig.MaxClockSkew), AssignmentID: r.Assignment.ID, FencingToken: 1}
		if got := a.do(late); got.Code != NotActive {
			t.Errorf("%v after the renewed lease lapsed: %v, want not_active", kind, got.Code)
		}
	}
}

// The machine's time never goes back: a command proposed by a replica whose clock is
// behind is applied at the latest time seen, so it can't shorten a lease or date a new
// assignment in the past, and an Expire from it ends what the latest time has lapsed.
func TestTimeNeverGoesBack(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	a.do(update("v2", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0+10*int64(time.Second)))
	lease := r.Assignment.LeaseExpiry
	got := a.do(Command{Kind: Renew, At: t0, AssignmentID: r.Assignment.ID, FencingToken: 1})
	if got.Code != OK || got.Assignment.LeaseExpiry != lease {
		t.Errorf("a renewal from a clock 10 s behind: %v, lease %d, want ok with the lease kept at %d", got.Code, got.Assignment.LeaseExpiry, lease)
	}
	r2 := a.do(assignCmd("v2", "r2", "k2", 1, t0))
	if r2.Assignment.CreatedAt != r.Assignment.CreatedAt {
		t.Errorf("an assign from a clock behind is dated %d, before the machine's time %d", r2.Assignment.CreatedAt, r.Assignment.CreatedAt)
	}
	// Move the time past both leases with location updates, then Expire from a clock
	// at t0: it must end both.
	lapse := lease + int64(DefaultConfig.MaxClockSkew)
	a.do(update("v1", 2, Available, lapse-int64(time.Second)))
	a.do(update("v1", 3, Available, lapse))
	if e := a.do(Command{Kind: Expire, At: t0}); e.Expired != 2 {
		t.Errorf("an Expire from a clock behind ended %d, want the 2 the latest time has lapsed", e.Expired)
	}
}

// One command from a clock far ahead moves the time by at most a lease, so it can't end
// every ride, or forget every key, at once.
func TestTimeJumpsAtMostALease(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	day := int64(25 * time.Hour)
	if e := a.do(Command{Kind: Expire, At: t0 + day}); e.Expired != 0 || a.m.now != t0+int64(DefaultConfig.Lease) {
		t.Errorf("an Expire from a clock a day ahead ended %d rides, at time t0+%v; want none, at t0+lease",
			e.Expired, time.Duration(a.m.now-t0))
	}
	if got := a.do(assignCmd("v1", "r1", "k1", 2, t0+day)); got.Code != OK || !got.Retried || got.Assignment.ID != r.Assignment.ID {
		t.Errorf("a retry after the jump: %+v, want the first assignment", got)
	}
}

// A refused command's time is recorded too: a lease a command found lapsed stays lapsed
// for a later command from a clock behind.
func TestRefusalRecordsTheTime(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	lapse := r.Assignment.LeaseExpiry + int64(DefaultConfig.MaxClockSkew)
	a.do(update("v1", 2, Available, r.Assignment.LeaseExpiry))
	late := Command{Kind: Complete, At: lapse, AssignmentID: r.Assignment.ID, FencingToken: 1}
	if got := a.do(late); got.Code != NotActive {
		t.Fatalf("a complete after the lease lapsed: %v", got.Code)
	}
	behind := Command{Kind: Renew, At: lapse - int64(time.Second)/2, AssignmentID: r.Assignment.ID, FencingToken: 1}
	if got := a.do(behind); got.Code != NotActive {
		t.Errorf("a renewal from a clock behind, after the lapse was seen: %v, want not_active", got.Code)
	}
}

// A retried assign gets its original result, as the outline's assign flow says, and also
// the assignment as it is now, so a retry after the ride ended can tell.
func TestRetryAfterTheRideEnded(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	a.do(Command{Kind: Complete, At: t0 + 1, AssignmentID: r.Assignment.ID, FencingToken: 1})
	got := a.do(assignCmd("v1", "r1", "k1", 2, t0+2))
	if got.Code != OK || !got.Retried || !reflect.DeepEqual(got.Assignment, r.Assignment) || !reflect.DeepEqual(got.Vehicle, r.Vehicle) {
		t.Errorf("a retry after the ride: %+v, want the original result %+v", got, r)
	}
	if got.Current == nil || got.Current.ID != r.Assignment.ID || got.Current.State != Completed {
		t.Errorf("a retry after the ride: current %+v, want %s completed", got.Current, r.Assignment.ID)
	}
	if v, _ := a.m.Vehicle("v1"); v.Status != Available {
		t.Errorf("the retry changed the vehicle: %+v", v)
	}
	// Once the assignment is forgotten, so is its key: a retry then is a new request.
	a.advance(t0 + int64(DefaultConfig.KeyRetention+DefaultConfig.MaxClockSkew))
	if got := a.do(assignCmd("v1", "r1", "k1", 2, a.m.now)); got.Retried {
		t.Errorf("a retry after the retention was answered from the forgotten key: %+v", got)
	}
}

// A result is the caller's copy: changing it changes neither the state nor what a retry
// with the same key returns.
func TestResultsAreCopies(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	before := a.m.Snapshot()
	r.Assignment.State, r.Assignment.RiderID, r.Vehicle.Status = Expired, "someone else", Offline
	if !bytes.Equal(before, a.m.Snapshot()) {
		t.Fatal("changing a result changed the state")
	}
	retry := a.do(assignCmd("v1", "r1", "k1", 2, t0+1))
	if retry.Assignment.State != Active || retry.Assignment.RiderID != "r1" || retry.Vehicle.Status != Assigned {
		t.Errorf("a retry returned the changed result: %+v %+v", retry.Assignment, retry.Vehicle)
	}
	retry.Assignment.RiderID, retry.Current.RiderID = "changed again", "changed again"
	if again := a.do(assignCmd("v1", "r1", "k1", 2, t0+1)); again.Assignment.RiderID != "r1" || again.Current.RiderID != "r1" {
		t.Errorf("a second retry returned what the first caller changed: %+v %+v", again.Assignment, again.Current)
	}
	c := a.do(Command{Kind: Complete, At: t0 + 2, AssignmentID: r.Assignment.ID, FencingToken: 1, IdempotencyKey: "c1"})
	c.Assignment.State = Active
	again := a.do(Command{Kind: Complete, At: t0 + 3, AssignmentID: r.Assignment.ID, FencingToken: 1, IdempotencyKey: "c1"})
	if again.Code != OK || again.Assignment.State != Completed {
		t.Errorf("a retried complete returned the changed result: %+v", again.Assignment)
	}
	again.Assignment.State = Expired
	if third := a.do(Command{Kind: Complete, At: t0 + 4, AssignmentID: r.Assignment.ID, FencingToken: 1, IdempotencyKey: "c1"}); third.Assignment.State != Completed {
		t.Errorf("a third complete returned what the second caller changed: %+v", third.Assignment)
	}
}

// Out-of-order and duplicate location updates change nothing (invariant 4).
func TestStaleSeq(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 5, Available, t0))
	before := stateOf(a.m)
	for _, seq := range []uint64{5, 4, 1} {
		if got := a.do(update("v1", seq, Offline, t0+1)); got.Code != StaleSeq {
			t.Errorf("seq %d after 5: %v, want stale_seq", seq, got.Code)
		}
	}
	if !bytes.Equal(before, stateOf(a.m)) {
		t.Error("a stale update changed the state")
	}
	if got := a.do(update("v1", 6, Offline, t0+2)); got.Code != OK || got.Vehicle.Status != Offline {
		t.Errorf("the next seq: %+v", got)
	}
}

// A driver who goes offline during a ride is offline once it ends, not available.
func TestOfflineReportDuringARide(t *testing.T) {
	a := newApplier(t)
	a.do(update("v1", 1, Available, t0))
	r := a.do(assignCmd("v1", "r1", "k1", 1, t0))
	if got := a.do(update("v1", 2, Offline, t0+1)); got.Vehicle.Status != Assigned || got.Vehicle.Version != 2 {
		t.Errorf("an offline report during the ride: %+v, want still assigned at version 2", got.Vehicle)
	}
	a.do(Command{Kind: Complete, At: t0 + 2, AssignmentID: r.Assignment.ID, FencingToken: 1})
	if v, _ := a.m.Vehicle("v1"); v.Status != Offline || v.Version != 3 {
		t.Errorf("after the ride: %+v, want offline at version 3", v)
	}
	if got := a.do(assignCmd("v1", "r2", "k2", 3, t0+3)); got.Code != Conflict {
		t.Errorf("assigning the offline vehicle: %v", got.Code)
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
	limit := math.MaxInt64 - int64(max(DefaultConfig.Lease, DefaultConfig.KeyRetention)+DefaultConfig.MaxClockSkew)
	unused := "a field this kind of command does not use is set"
	for name, c := range map[string]struct {
		c    Command
		want string // in the reason
	}{
		"no time":                 {Command{Kind: UpdateVehicle, VehicleID: "v", Seq: 1, Status: Available}, "no time"},
		"negative time":           {update("v", 1, Available, -1), "no time"},
		"time too far ahead":      {update("v", 1, Available, limit+1), "too far ahead"},
		"unknown kind":            {Command{Kind: 99, At: t0}, "unknown kind"},
		"kind 0":                  {Command{Kind: 0, At: t0}, "unknown kind"},
		"update seq 0":            {update("v", 0, Available, t0), "seq above 0"},
		"update to assigned":      {update("v", 1, Assigned, t0), "available or offline"},
		"update status 0":         {update("v", 1, 0, t0), "available or offline"},
		"update with a key":       {Command{Kind: UpdateVehicle, At: t0, VehicleID: "v", Seq: 1, Status: Available, IdempotencyKey: "k"}, "no idempotency key"},
		"update with a rider":     {Command{Kind: UpdateVehicle, At: t0, VehicleID: "v", Seq: 1, Status: Available, RiderID: "r"}, unused},
		"vehicle ID too long":     {update(long, 1, Available, t0), "vehicle ID"},
		"vehicle ID not UTF-8":    {update("\xff", 1, Available, t0), "vehicle ID"},
		"assign without key":      {assignCmd("v", "r", "", 1, t0), "idempotency key missing"},
		"assign key too long":     {assignCmd("v", "r", long, 1, t0), "idempotency key missing, too long"},
		"assign without vehicle":  {assignCmd("", "r", "k", 1, t0), "vehicle ID"},
		"assign without rider":    {assignCmd("v", "", "k", 1, t0), "rider ID"},
		"assign rider too long":   {assignCmd("v", long, "k", 1, t0), "rider ID"},
		"assign version 0":        {assignCmd("v", "r", "k", 0, t0), "expected version"},
		"assign with a seq":       {Command{Kind: Assign, At: t0, VehicleID: "v", RiderID: "r", IdempotencyKey: "k", ExpectedVersion: 1, Seq: 3}, unused},
		"assign with a token":     {Command{Kind: Assign, At: t0, VehicleID: "v", RiderID: "r", IdempotencyKey: "k", ExpectedVersion: 1, FencingToken: 1}, unused},
		"complete no token":       {Command{Kind: Complete, At: t0, AssignmentID: "a1"}, "fencing token"},
		"complete no assignment":  {Command{Kind: Complete, At: t0, FencingToken: 1}, "assignment ID"},
		"renew token 0":           {Command{Kind: Renew, At: t0, AssignmentID: "a1"}, "fencing token"},
		"renew with a key":        {Command{Kind: Renew, At: t0, AssignmentID: "a1", FencingToken: 1, IdempotencyKey: "k"}, "renewal carries no idempotency key"},
		"renew with a version":    {Command{Kind: Renew, At: t0, AssignmentID: "a1", FencingToken: 1, ExpectedVersion: 1}, unused},
		"assignment ID not UTF-8": {Command{Kind: Renew, At: t0, AssignmentID: "\xff", FencingToken: 1}, "assignment ID"},
		"assignment ID too long":  {Command{Kind: Complete, At: t0, AssignmentID: long, FencingToken: 1}, "assignment ID"},
		// An unused field with invalid UTF-8: found by FuzzApply (testdata/fuzz/FuzzApply).
		"complete with vehicle": {Command{Kind: Complete, At: t0, AssignmentID: "a1", FencingToken: 1, VehicleID: "\xff"}, unused},
		"expire with vehicle":   {Command{Kind: Expire, At: t0, VehicleID: "v"}, unused},
		"expire with a key":     {Command{Kind: Expire, At: t0, IdempotencyKey: "k"}, "only its time"},
	} {
		a := newApplier(t)
		if r := a.do(c.c); r.Code != Invalid || !strings.Contains(r.Reason, c.want) {
			t.Errorf("%s: %v %q, want invalid with %q", name, r.Code, r.Reason, c.want)
		}
	}
	// Values exactly at the limits are accepted.
	most := strings.Repeat("é", MaxIDLength)
	for name, c := range map[string]Command{
		"latest time":           update("v", 1, Available, limit),
		"earliest time":         update("v", 1, Available, 1),
		"longest update":        update(most, math.MaxUint64, Offline, t0),
		"longest assignment ID": {Kind: Complete, At: t0, AssignmentID: most, FencingToken: 1},
	} {
		a := newApplier(t)
		if r := a.do(c); r.Code == Invalid {
			t.Errorf("%s: refused: %s", name, r.Reason)
		}
	}
	// The longest IDs are stored, and survive a snapshot.
	a := newApplier(t)
	a.do(update(most, 1, Available, t0))
	if r := a.do(assignCmd(most, most, most, 1, t0)); r.Code != OK {
		t.Fatalf("an assign with the longest IDs: %v %s", r.Code, r.Reason)
	}
	if _, err := Restore(DefaultConfig, a.m.Snapshot()); err != nil {
		t.Errorf("a snapshot with the longest IDs: %v", err)
	}
}

func TestCommandEncoding(t *testing.T) {
	c := assignCmd("v1", "r1", "k1", 3, t0)
	got, err := DecodeCommand(encode(t, c))
	if err != nil || got != c {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	if _, err := EncodeCommand(Command{Kind: Complete, At: t0, AssignmentID: "a1", FencingToken: 1, VehicleID: "\xf5"}); err == nil {
		t.Error("the encoder accepted invalid UTF-8, which would not decode")
	}
	enc := string(encode(t, c))
	for name, b := range map[string]string{
		"newer format":  `{"format":2,"command":{"kind":1}}`,
		"unknown field": `{"format":1,"command":{"kind":1,"color":"red"}}`,
		"trailing data": `{"format":1,"command":{"kind":1}} {}`,
		"not JSON":      `kind=1`,
		// What encoding/json would accept, but EncodeCommand never writes:
		"trailing brace":   enc + "}",
		"trailing bracket": enc + "]",
		"trailing space":   enc + " ",
		"name in capitals": strings.Replace(enc, `"kind"`, `"Kind"`, 1),
		"field twice":      strings.Replace(enc, `"kind":2`, `"kind":2,"kind":2`, 1),
		"spaces inside":    strings.Replace(enc, `"kind":2`, `"kind": 2`, 1),
	} {
		if _, err := DecodeCommand([]byte(b)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// stateOf is the snapshot without the applied index and the time, which every valid
// command advances, to compare states.
func stateOf(m *Machine) []byte {
	idx, now := m.appliedIndex, m.now
	m.appliedIndex, m.now = 0, 0
	defer func() { m.appliedIndex, m.now = idx, now }()
	return m.Snapshot()
}

// model restates the rules plainly, apart from Machine, so the property test can say what
// each command must have done, not only what it must not. It shares no code with Machine.
type model struct {
	cfg      Config
	now      int64
	created  int
	vehicles map[string]*mVehicle
	assigns  map[string]*mAssign
	keys     map[string]*mKey
}

type mVehicle struct {
	status, reported    VehicleStatus
	version, token, seq uint64
	assignment          string
	lease               int64
}

type mAssign struct {
	vehicle, rider, key string
	token               uint64
	created, lease      int64
	state               AssignmentState
}

type mKey struct {
	kind              Kind
	at                int64
	assignment, rider string
	first             mAssign // for an assign key, the assignment as it was made
}

func newModel(cfg Config) *model {
	return &model{cfg: cfg, vehicles: map[string]*mVehicle{}, assigns: map[string]*mAssign{}, keys: map[string]*mKey{}}
}

// apply returns the code the command must give, and the count an Expire must report.
func (md *model) apply(c Command) (Code, int) {
	skew, lease := int64(md.cfg.MaxClockSkew), int64(md.cfg.Lease)
	// The time: never back, and at most a lease forward per command; recorded for every
	// valid command, whatever its result.
	t := md.now
	if c.At > t {
		t = c.At
	}
	if md.now > 0 && t > md.now+lease {
		t = md.now + lease
	}
	md.now = t
	if k := md.keys[c.IdempotencyKey]; c.IdempotencyKey != "" && k != nil {
		if k.kind != c.Kind || (c.Kind == Assign && k.rider != c.RiderID) || (c.Kind == Complete && k.assignment != c.AssignmentID) {
			return Invalid, 0
		}
		return OK, 0 // the original result
	}
	release := func(v *mVehicle) {
		v.status, v.assignment, v.lease = v.reported, "", 0
		v.version++
	}
	code, expired, made := OK, 0, ""
	switch c.Kind {
	case UpdateVehicle:
		v := md.vehicles[c.VehicleID]
		switch {
		case v == nil:
			md.vehicles[c.VehicleID] = &mVehicle{status: c.Status, reported: c.Status, version: 1, seq: c.Seq}
		case c.Seq <= v.seq:
			code = StaleSeq
		default:
			v.seq, v.reported = c.Seq, c.Status
			if v.status != Assigned && v.status != c.Status {
				v.status = c.Status
				v.version++
			}
		}
	case Assign:
		v := md.vehicles[c.VehicleID]
		switch {
		case v == nil:
			code = NotFound
		case v.status != Available || v.version != c.ExpectedVersion:
			code = Conflict
		default:
			md.created++
			made = fmt.Sprintf("a%d", md.created)
			md.assigns[made] = &mAssign{vehicle: c.VehicleID, rider: c.RiderID, key: c.IdempotencyKey,
				token: v.token + 1, created: t, lease: t + lease, state: Active}
			v.status, v.assignment, v.token, v.lease = Assigned, made, v.token+1, t+lease
			v.version++
		}
	case Complete, Renew:
		a := md.assigns[c.AssignmentID]
		switch {
		case a == nil:
			code = NotFound
		case c.FencingToken != a.token || c.FencingToken != md.vehicles[a.vehicle].token:
			code = StaleToken
		case a.state != Active || t >= a.lease+skew:
			code = NotActive
		case c.Kind == Complete:
			a.state = Completed
			release(md.vehicles[a.vehicle])
		default:
			if t+lease > a.lease {
				a.lease = t + lease
			}
			md.vehicles[a.vehicle].lease = a.lease
		}
	case Expire:
		for _, a := range md.assigns {
			if a.state == Active && t >= a.lease+skew {
				a.state = Expired
				release(md.vehicles[a.vehicle])
				expired++
			}
		}
		keep := int64(md.cfg.KeyRetention) + skew
		for key, k := range md.keys {
			held := k.kind == Assign && md.assigns[k.assignment].state == Active
			if k.at+keep <= t && !held {
				delete(md.keys, key)
			}
		}
		for id, a := range md.assigns {
			if a.state != Active && a.created+keep <= t {
				delete(md.assigns, id)
			}
		}
	}
	if code == OK {
		if c.IdempotencyKey != "" {
			id := made
			if c.Kind == Complete {
				id = c.AssignmentID
			}
			k := &mKey{kind: c.Kind, at: t, assignment: id, rider: c.RiderID}
			if c.Kind == Assign {
				k.first = *md.assigns[made]
			}
			md.keys[c.IdempotencyKey] = k
		}
	}
	return code, expired
}

// differs says how the machine differs from the model, or "".
func (md *model) differs(m *Machine) string {
	if m.now != md.now || m.created != uint64(md.created) || len(m.vehicles) != len(md.vehicles) ||
		len(m.assignments) != len(md.assigns) || len(m.keys) != len(md.keys) {
		return fmt.Sprintf("time %d, %d made, %d vehicles, %d assignments, %d keys; model: %d, %d, %d, %d, %d", m.now, m.created,
			len(m.vehicles), len(m.assignments), len(m.keys), md.now, md.created, len(md.vehicles), len(md.assigns), len(md.keys))
	}
	for id, w := range md.vehicles {
		v, ok := m.Vehicle(id)
		if !ok || v.Status != w.status || v.Reported != w.reported || v.Version != w.version || v.FencingToken != w.token ||
			v.LastSeq != w.seq || v.AssignmentID != w.assignment || v.LeaseExpiry != w.lease {
			return fmt.Sprintf("vehicle %s is %+v; model: %+v", id, v, *w)
		}
	}
	for id, w := range md.assigns {
		a, ok := m.Assignment(id)
		if !ok || a.VehicleID != w.vehicle || a.RiderID != w.rider || a.IdempotencyKey != w.key || a.FencingToken != w.token ||
			a.CreatedAt != w.created || a.LeaseExpiry != w.lease || a.State != w.state {
			return fmt.Sprintf("assignment %s is %+v; model: %+v", id, a, *w)
		}
	}
	for key, w := range md.keys {
		k, ok := m.keys[key]
		if !ok || k.Kind != w.kind || k.At != w.at || k.Result.Assignment.ID != w.assignment ||
			(w.kind == Assign && k.Result.Assignment.RiderID != w.rider) {
			return fmt.Sprintf("key %s is %+v; model: %+v", key, k, *w)
		}
	}
	return ""
}

// The outline's invariants, on random command sequences over a few vehicles, riders and
// keys, with commands proposed by clocks up to 20 ns behind or ahead:
//   - after every command, the machine matches the model: the same code, and the same
//     vehicles, assignments, keys and time (so a command did all it must, and nothing
//     else; and a command that did not succeed changed nothing but the applied index);
//   - 1: a vehicle has at most one active assignment (Check, after every command);
//   - 3: one idempotency key never yields two different assignments;
//   - 4: a vehicle's applied seq never goes backwards;
//   - 6: a complete or renew with a token that is not current changes nothing.
//
// And a snapshot taken at any point restores to a machine that behaves the same from
// there on. The model is a second statement of the rules: a bug in both would pass, but
// a bug in one shows.
func TestInvariantsHoldForAnySequence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// A retention not much longer than the lease, so rides renewed past it are common.
		cfg := Config{Lease: 100, KeyRetention: 150, MaxClockSkew: 10}
		m, err := New(cfg)
		if err != nil {
			rt.Fatal(err)
		}
		md := newModel(cfg)
		var restored *Machine
		vehicles := []string{"v1", "v2", "v3"}
		keys := []string{"k1", "k2", "k3", "k4", "k5"}
		lastSeq := map[string]uint64{}
		byKey := map[string]string{}
		var ids []string
		wall := t0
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
			if rapid.IntRange(0, 9).Draw(rt, "a long gap") == 0 {
				wall += rapid.Int64Range(0, 400).Draw(rt, "gap") // more than a lease: the time catches up
			} else {
				wall += rapid.Int64Range(0, 40).Draw(rt, "dt")
			}
			at := wall + rapid.Int64Range(-20, 20).Draw(rt, "clock skew")
			v := rapid.SampledFrom(vehicles).Draw(rt, "vehicle")
			rider := rapid.SampledFrom([]string{"r1", "r2"}).Draw(rt, "rider")
			cur, _ := m.Vehicle(v)
			var c Command
			switch rapid.IntRange(0, 4).Draw(rt, "kind") {
			case 0:
				c = update(v, uint64(rapid.IntRange(1, 30).Draw(rt, "seq")), rapid.SampledFrom([]VehicleStatus{Available, Offline}).Draw(rt, "status"), at)
			case 1:
				version := max(cur.Version, 1) // 0 is invalid, and checked elsewhere
				if rapid.Bool().Draw(rt, "wrong version") {
					version = uint64(rapid.IntRange(1, 10).Draw(rt, "version"))
				}
				c = assignCmd(v, rider, rapid.SampledFrom(keys).Draw(rt, "key"), version, at)
			case 2, 3:
				id := "a0"
				if len(ids) > 0 {
					id = rapid.SampledFrom(ids).Draw(rt, "assignment")
				}
				token := uint64(rapid.IntRange(1, 5).Draw(rt, "token"))
				if a, ok := m.assignments[id]; ok && rapid.Bool().Draw(rt, "current token") {
					token = a.FencingToken
				}
				c = Command{Kind: Complete, At: at, AssignmentID: id, FencingToken: token}
				switch rapid.IntRange(0, 2).Draw(rt, "complete, keyed complete or renew") {
				case 1:
					c.IdempotencyKey = rapid.SampledFrom([]string{"c1", "c2", "k1"}).Draw(rt, "complete key")
				case 2:
					c.Kind = Renew
				}
			case 4:
				c = Command{Kind: Expire, At: at}
			}
			before := stateOf(m)
			var token uint64
			if a, ok := m.assignments[c.AssignmentID]; ok {
				token = a.FencingToken
			}
			_, keyKnown := m.keys[c.IdempotencyKey]
			wantCode, wantExpired := md.apply(c)
			r, err := m.Apply(m.AppliedIndex()+1, c)
			if err != nil {
				rt.Fatal(err)
			}
			if r.Code != wantCode || r.Expired != wantExpired {
				rt.Fatalf("%+v gave %v (%s), expired %d; the model says %v, expired %d", c, r.Code, r.Reason, r.Expired, wantCode, wantExpired)
			}
			if d := md.differs(m); d != "" {
				rt.Fatalf("after %+v (%v): %s", c, r.Code, d)
			}
			// What an assign returns is what the model made. A retry returns that same
			// first result, marked as a retry, and the assignment as it is now.
			if c.Kind == Assign && r.Code == OK {
				k, a := md.keys[c.IdempotencyKey], r.Assignment
				if k == nil || k.assignment != a.ID {
					rt.Fatalf("%+v returned %s; the model's key holds %+v", c, a.ID, k)
				}
				w := k.first
				if a.VehicleID != w.vehicle || a.RiderID != w.rider || a.FencingToken != w.token || a.CreatedAt != w.created ||
					a.LeaseExpiry != w.lease || a.State != Active || r.Vehicle.Status != Assigned {
					rt.Fatalf("%+v returned %+v, vehicle %v; the model made %+v", c, *a, r.Vehicle.Status, w)
				}
				now := md.assigns[a.ID]
				switch {
				case r.Retried != keyKnown:
					rt.Fatalf("%+v: retried %v, but the key was known before: %v", c, r.Retried, keyKnown)
				case !r.Retried && r.Current != nil:
					rt.Fatalf("%+v: a first success carries a current assignment %+v", c, *r.Current)
				case r.Retried && now == nil && r.Current != nil:
					rt.Fatalf("%+v: current %+v for an assignment the model has forgotten", c, *r.Current)
				case r.Retried && now != nil && (r.Current == nil || r.Current.ID != a.ID || r.Current.State != now.state ||
					r.Current.LeaseExpiry != now.lease):
					rt.Fatalf("%+v: current %+v; the model has %+v", c, r.Current, *now)
				}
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
			if (c.Kind == Complete || c.Kind == Renew) && token != 0 && c.FencingToken != token &&
				(!bytes.Equal(before, stateOf(m)) || (!keyKnown && r.Code != StaleToken)) {
				rt.Fatalf("invariant 6: token %d for %s (token %d) gave %v", c.FencingToken, c.AssignmentID, token, r.Code)
			}
			if c.Kind == Assign && r.Code == OK {
				if prev, seen := byKey[c.IdempotencyKey]; seen && prev != r.Assignment.ID {
					rt.Fatalf("invariant 3: key %s gave %s and then %s", c.IdempotencyKey, prev, r.Assignment.ID)
				}
				byKey[c.IdempotencyKey] = r.Assignment.ID
				ids = append(ids, r.Assignment.ID)
			}
			if c.Kind == Expire {
				for k := range byKey {
					// A key may be reused once it is forgotten; when it may be forgotten
					// is the model's rule, which differs checks.
					if _, kept := md.keys[k]; !kept {
						delete(byKey, k)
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
		"newer format":         {bytes.Replace(good, []byte(`"format":1`), []byte(`"format":2`), 1), "format 2"},
		"unknown field":        {bytes.Replace(good, []byte(`"format":1`), []byte(`"format":1,"x":0`), 1), "unknown field"},
		"not canonical":        {append(append([]byte{}, good...), ' '), "canonical"},
		"vehicle freed":        {changed(func(s *snapshot) { s.Vehicles[0].Status = Available }), "holds assignment"},
		"vehicle status 9":     {changed(func(s *snapshot) { s.Vehicles[1].Status = 9 }), "status(9)"},
		"vehicle version 0":    {changed(func(s *snapshot) { s.Vehicles[1].Version = 0 }), "version 0"},
		"assignment state 0":   {changed(func(s *snapshot) { s.Assignments[0].State = 0 }), "state(0)"},
		"counter set back":     {changed(func(s *snapshot) { s.Created = 0 }), "not one of a1 to a0"},
		"vehicle dropped":      {changed(func(s *snapshot) { s.Vehicles = s.Vehicles[1:] }), "unknown vehicle"},
		"assignment dropped":   {changed(func(s *snapshot) { s.Assignments = nil }), "not active"},
		"token above vehicle":  {changed(func(s *snapshot) { s.Assignments[0].FencingToken = 2 }), "token 2"},
		"lease differs":        {changed(func(s *snapshot) { s.Vehicles[0].LeaseExpiry++ }), "but vehicle v1"},
		"key of a failure":     {changed(func(s *snapshot) { s.Keys[0].Result.Code = Conflict }), `idempotency key "k1"`},
		"vehicle twice":        {changed(func(s *snapshot) { s.Vehicles[1] = s.Vehicles[0] }), "twice"},
		"other config":         {changed(func(s *snapshot) { s.Config.Lease++ }), "snapshot made with"},
		"key dropped":          {changed(func(s *snapshot) { s.Keys = nil }), "no idempotency key"},
		"key twice":            {changed(func(s *snapshot) { s.Keys = append(s.Keys, s.Keys[0]) }), "twice"},
		"key, another rider":   {changed(func(s *snapshot) { s.Keys[0].Result.Assignment.RiderID = "r2" }), "does not match"},
		"key, another vehicle": {changed(func(s *snapshot) { s.Keys[0].Result.Vehicle.ID = "v2" }), "names vehicle v2"},
		"key stored later":     {changed(func(s *snapshot) { s.Keys[0].At = s.Now + 1 }), "stored at"},
		"key empty":            {changed(func(s *snapshot) { s.Keys[0].Key = ""; s.Assignments[0].IdempotencyKey = "" }), "rider"},
		"time set back":        {changed(func(s *snapshot) { s.Now = t0 - 1 }), "the time is"},
		"time out of range":    {changed(func(s *snapshot) { s.Now = math.MaxInt64 }), "out of range"},
		"made at 0":            {changed(func(s *snapshot) { s.Assignments[0].CreatedAt = 0 }), "made at 0"},
		"lease past the time": {changed(func(s *snapshot) {
			s.Assignments[0].LeaseExpiry += 2 * int64(DefaultConfig.Lease)
			s.Vehicles[0].LeaseExpiry = s.Assignments[0].LeaseExpiry
		}), "with a lease to"},
		"vehicle ID too long": {changed(func(s *snapshot) { s.Vehicles[1].ID = strings.Repeat("v", MaxIDLength+1) }), "filed under"},
		"rider empty":         {changed(func(s *snapshot) { s.Assignments[0].RiderID = "" }), "rider"},
		"reported assigned":   {changed(func(s *snapshot) { s.Vehicles[1].Reported = Assigned }), "last reported"},
		"status not reported": {changed(func(s *snapshot) { s.Vehicles[1].Reported = Offline }), "last reported"},
		"version at limit":    {changed(func(s *snapshot) { s.Vehicles[1].Version = math.MaxUint64 }), "at their limit"},
		"token at limit":      {changed(func(s *snapshot) { s.Vehicles[1].FencingToken = math.MaxUint64 }), "at their limit"},
		"counter at limit":    {changed(func(s *snapshot) { s.Created = math.MaxUint64 }), "counter is at its limit"},
		"key result reason":   {changed(func(s *snapshot) { s.Keys[0].Result.Reason = "x" }), "a first success does not have"},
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
		// Every command must survive the log, refused or not: encoded, then decoded, it
		// is the same command, or the encoder refuses it before it can be proposed; and
		// one it refuses must be one the machine refuses too.
		b, err := EncodeCommand(c)
		if err != nil {
			if r.Code != Invalid {
				t.Fatalf("the encoder refused a command the machine accepted (%v): %+v", r.Code, c)
			}
			return
		}
		if got, err := DecodeCommand(b); err != nil || got != c {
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
		// Restore runs the two checks above itself, so they catch only a Restore that
		// skips them. What a restored machine must also do is keep working: commands on
		// every record it holds must leave a state that passes its checks.
		exercise(t, r)
	})
}

// exercise applies, to a restored machine, an update and then an assign for each vehicle,
// a renew and a complete for each assignment, a retry of each key, and an Expire far
// ahead, checking the state after each. Each command is built from the state the one
// before it left, so the assigns can succeed.
func exercise(t *testing.T, m *Machine) {
	t.Helper()
	if m.AppliedIndex() > math.MaxUint64-1000 {
		return
	}
	apply := func(c Command) {
		t.Helper()
		if _, err := m.Apply(m.AppliedIndex()+1, c); err != nil {
			t.Fatal(err)
		}
		if err := m.Check(); err != nil {
			t.Fatalf("after %+v on a restored machine: %v", c, err)
		}
	}
	at := m.now
	for i, id := range sortedKeys(m.vehicles) {
		apply(update(id, m.vehicles[id].LastSeq+1, Available, at))
		apply(assignCmd(id, "rz", fmt.Sprintf("kz%d", i), m.vehicles[id].Version, at))
	}
	for i, id := range sortedKeys(m.assignments) {
		token := m.assignments[id].FencingToken
		apply(Command{Kind: Renew, At: at, AssignmentID: id, FencingToken: token})
		apply(Command{Kind: Complete, At: at, AssignmentID: id, FencingToken: token, IdempotencyKey: fmt.Sprintf("cz%d", i)})
	}
	for _, key := range sortedKeys(m.keys) {
		k := m.keys[key]
		c := Command{Kind: k.Kind, At: at, IdempotencyKey: key}
		if a := k.Result.Assignment; a != nil && k.Kind == Assign {
			c.VehicleID, c.RiderID, c.ExpectedVersion = a.VehicleID, a.RiderID, 1
		} else if a != nil {
			c.AssignmentID, c.FencingToken = a.ID, a.FencingToken
		}
		apply(c)
	}
	for range 3 {
		apply(Command{Kind: Expire, At: math.MaxInt64 - m.horizon()})
	}
}

// Log entries may be damaged, or written by another version: DecodeCommand must refuse
// them or return a command that encodes back to the same bytes, and that a machine
// applies without breaking its rules.
func FuzzDecodeCommand(f *testing.F) {
	for _, c := range []Command{update("v1", 5, Available, t0), assignCmd("v1", "r1", "k1", 1, t0),
		{Kind: Complete, At: t0, AssignmentID: "a1", FencingToken: 1, IdempotencyKey: "c"},
		{Kind: Renew, At: t0, AssignmentID: "a1", FencingToken: 1}, {Kind: Expire, At: t0 + int64(time.Hour)}} {
		f.Add(encode(f, c))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := DecodeCommand(data)
		if err != nil {
			return
		}
		if again, err := EncodeCommand(c); err != nil || !bytes.Equal(again, data) {
			t.Fatalf("decoded %+v from bytes it does not encode to", c)
		}
		a := newApplier(t)
		a.do(update("v1", 1, Available, t0))
		a.do(assignCmd("v1", "r1", "k1", 1, t0))
		a.do(c) // fails the test if the state breaks its rules
	})
}
