// Package assign is the assignment tier's state machine: vehicle records and assignments,
// changed only by commands that every replica applies in the same order.
//
// It is deterministic: the result of a command depends only on the state and the
// command, never on a replica's own clock or on map order. Time comes in each command,
// from the replica that proposed it. That is what lets a Raft group replicate it, and a
// simulation replay it.
//
// Safety rests on three rules:
//   - An assignment is made only if the vehicle is available at the version the caller
//     expects (a conditional write).
//   - A command whose idempotency key already succeeded returns that first result again,
//     instead of being applied a second time.
//   - Completing or renewing an assignment needs its fencing token, and only the current
//     token of the vehicle is accepted, so a caller acting on an older assignment changes
//     nothing.
package assign

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// VehicleStatus is what the assignment tier knows about a vehicle.
type VehicleStatus uint8

// The statuses. Zero is not a valid status.
const (
	Available VehicleStatus = iota + 1
	Assigned
	Offline
)

func (s VehicleStatus) String() string {
	switch s {
	case Available:
		return "available"
	case Assigned:
		return "assigned"
	case Offline:
		return "offline"
	}
	return fmt.Sprintf("status(%d)", uint8(s))
}

// AssignmentState is where an assignment is in its life.
type AssignmentState uint8

// The states. Only an active assignment holds its vehicle.
const (
	Active AssignmentState = iota + 1
	Completed
	Expired
)

func (s AssignmentState) String() string {
	switch s {
	case Active:
		return "active"
	case Completed:
		return "completed"
	case Expired:
		return "expired"
	}
	return fmt.Sprintf("state(%d)", uint8(s))
}

// Vehicle is a vehicle's record.
type Vehicle struct {
	ID     string        `json:"id"`
	Status VehicleStatus `json:"status"`
	// Version rises by one each time the status or the assignment changes. An assign
	// names the version it expects. Location updates that change neither leave it alone,
	// so that a vehicle reporting its position every second doesn't make assigns fail.
	Version      uint64 `json:"version"`
	AssignmentID string `json:"assignment_id,omitempty"` // the active assignment, if Assigned
	// FencingToken is the token of the vehicle's latest assignment. Tokens rise with each
	// assignment of the vehicle, so an older one is always smaller.
	FencingToken uint64 `json:"fencing_token"`
	LeaseExpiry  int64  `json:"lease_expiry_unix_nano,omitempty"` // while Assigned
	LastSeq      uint64 `json:"last_seq"`                         // the highest location seq applied
}

// Assignment is one vehicle given to one rider.
type Assignment struct {
	ID             string          `json:"id"`
	IdempotencyKey string          `json:"idempotency_key"`
	RiderID        string          `json:"rider_id"`
	VehicleID      string          `json:"vehicle_id"`
	FencingToken   uint64          `json:"fencing_token"`
	CreatedAt      int64           `json:"created_at_unix_nano"`
	LeaseExpiry    int64           `json:"lease_expiry_unix_nano"`
	State          AssignmentState `json:"state"`
}

// Kind is the kind of a command.
type Kind uint8

// The commands.
const (
	// UpdateVehicle applies a location update's seq and status hint. It creates the
	// vehicle the first time. The hint can make a vehicle available or offline, but never
	// ends an assignment.
	UpdateVehicle Kind = iota + 1
	// Assign gives an available vehicle, at the expected version, to a rider.
	Assign
	// Complete ends an active assignment and makes the vehicle available again.
	Complete
	// Renew extends an active assignment's lease.
	Renew
	// Expire ends the assignments whose lease ran out by the command's time, and forgets
	// idempotency keys and ended assignments older than the retention.
	Expire
)

// Command is one change, as proposed to the Raft group. At is the proposing replica's
// clock, in Unix nanoseconds; every replica uses it instead of its own.
type Command struct {
	Kind            Kind          `json:"kind"`
	At              int64         `json:"at_unix_nano"`
	VehicleID       string        `json:"vehicle_id,omitempty"`
	Seq             uint64        `json:"seq,omitempty"`    // UpdateVehicle
	Status          VehicleStatus `json:"status,omitempty"` // UpdateVehicle: Available or Offline
	ExpectedVersion uint64        `json:"expected_version,omitempty"`
	RiderID         string        `json:"rider_id,omitempty"`
	IdempotencyKey  string        `json:"idempotency_key,omitempty"` // Assign, Complete
	AssignmentID    string        `json:"assignment_id,omitempty"`   // Complete, Renew
	FencingToken    uint64        `json:"fencing_token,omitempty"`   // Complete, Renew
}

// Code says how a command ended.
type Code uint8

// The codes. Everything but OK left the state as it was.
const (
	OK Code = iota + 1
	// Invalid: the command itself is malformed.
	Invalid
	// NotFound: no such vehicle or assignment.
	NotFound
	// Conflict: the vehicle is not available, or not at the expected version.
	Conflict
	// StaleSeq: the location update is not newer than the last one applied.
	StaleSeq
	// StaleToken: the fencing token is not the vehicle's current one.
	StaleToken
	// NotActive: the assignment has already ended.
	NotActive
)

func (c Code) String() string {
	switch c {
	case OK:
		return "ok"
	case Invalid:
		return "invalid"
	case NotFound:
		return "not_found"
	case Conflict:
		return "conflict"
	case StaleSeq:
		return "stale_seq"
	case StaleToken:
		return "stale_token"
	case NotActive:
		return "not_active"
	}
	return fmt.Sprintf("code(%d)", uint8(c))
}

// Result is the outcome of a command. Vehicle and Assignment are copies, as they were
// after the command.
type Result struct {
	Code       Code        `json:"code"`
	Reason     string      `json:"reason,omitempty"`
	Vehicle    *Vehicle    `json:"vehicle,omitempty"`
	Assignment *Assignment `json:"assignment,omitempty"`
	// Expired counts the assignments an Expire command ended.
	Expired int `json:"expired,omitempty"`
}

// Limits on what a command may carry.
const (
	MaxIDLength = 64 // vehicle, rider and idempotency key IDs, in code points
)

// Config sets the timing rules. Every replica must use the same.
type Config struct {
	Lease        time.Duration // how long an assignment holds its vehicle without a renewal
	KeyRetention time.Duration // how long an idempotency key is remembered
}

// DefaultConfig is a 30 s lease and a day of idempotency keys.
var DefaultConfig = Config{Lease: 30 * time.Second, KeyRetention: 24 * time.Hour}

// keyed is the first result of a command with an idempotency key.
type keyed struct {
	At     int64  `json:"at_unix_nano"`
	Kind   Kind   `json:"kind"`
	Result Result `json:"result"`
}

// ErrAlreadyApplied is returned for a log index at or below the last one applied: a
// replica replaying its log after a restart must not apply an entry twice.
var ErrAlreadyApplied = errors.New("assign: log index already applied")

// ErrGap is returned for a log index that skips one: entries must come in order.
var ErrGap = errors.New("assign: log index skips an entry")

// Machine is the state. It is not safe for concurrent use: the Raft node applies
// commands one at a time.
type Machine struct {
	cfg          Config
	vehicles     map[string]*Vehicle
	assignments  map[string]*Assignment
	keys         map[string]keyed
	created      uint64 // assignments made so far; the next ID is derived from it
	appliedIndex uint64
}

// New returns an empty machine.
func New(cfg Config) (*Machine, error) {
	if cfg.Lease <= 0 || cfg.KeyRetention <= 0 {
		return nil, fmt.Errorf("assign: lease %v and key retention %v must be positive", cfg.Lease, cfg.KeyRetention)
	}
	return &Machine{
		cfg: cfg, vehicles: map[string]*Vehicle{}, assignments: map[string]*Assignment{}, keys: map[string]keyed{},
	}, nil
}

// AppliedIndex is the log index of the last command applied.
func (m *Machine) AppliedIndex() uint64 { return m.appliedIndex }

// Vehicle returns a copy of a vehicle's record.
func (m *Machine) Vehicle(id string) (Vehicle, bool) {
	v, ok := m.vehicles[id]
	if !ok {
		return Vehicle{}, false
	}
	return *v, true
}

// Assignment returns a copy of an assignment.
func (m *Machine) Assignment(id string) (Assignment, bool) {
	a, ok := m.assignments[id]
	if !ok {
		return Assignment{}, false
	}
	return *a, true
}

// Apply applies the command at the given log index, which must be the next one.
func (m *Machine) Apply(index uint64, c Command) (Result, error) {
	switch {
	case index <= m.appliedIndex:
		return Result{}, ErrAlreadyApplied
	case index != m.appliedIndex+1:
		return Result{}, fmt.Errorf("%w: got %d after %d", ErrGap, index, m.appliedIndex)
	}
	m.appliedIndex = index
	if reason := m.validate(c); reason != "" {
		return Result{Code: Invalid, Reason: reason}, nil
	}
	if c.IdempotencyKey != "" {
		if k, ok := m.keys[c.IdempotencyKey]; ok {
			if reason := sameRequest(k, c); reason != "" {
				return Result{Code: Invalid, Reason: reason}, nil
			}
			return k.Result, nil
		}
	}
	var r Result
	switch c.Kind {
	case UpdateVehicle:
		r = m.updateVehicle(c)
	case Assign:
		r = m.assign(c)
	case Complete:
		r = m.complete(c)
	case Renew:
		r = m.renew(c)
	case Expire:
		r = m.expire(c)
	}
	// Only a success is remembered. A ride request keeps its key while it tries one
	// candidate after another, so a conflict on one vehicle must not block the next; once
	// one succeeds, every retry gets that same assignment back.
	if c.IdempotencyKey != "" && r.Code == OK {
		m.keys[c.IdempotencyKey] = keyed{At: c.At, Kind: c.Kind, Result: r}
	}
	return r, nil
}

// sameRequest says why a command can't be a retry of the one that first used its key, or
// "". A retry may name another vehicle (the request tried candidates in turn), but not
// another rider or assignment: that is a client reusing a key, and it should hear so.
func sameRequest(k keyed, c Command) string {
	switch {
	case k.Kind != c.Kind:
		return "idempotency key already used by another kind of command"
	case c.Kind == Assign && k.Result.Assignment.RiderID != c.RiderID:
		return "idempotency key already used for another rider"
	case c.Kind == Complete && k.Result.Assignment.ID != c.AssignmentID:
		return "idempotency key already used for another assignment"
	}
	return ""
}

// validate returns why a command is malformed, or "".
func (m *Machine) validate(c Command) string {
	idOK := func(s string, required bool) bool {
		if s == "" {
			return !required
		}
		return utf8.ValidString(s) && utf8.RuneCountInString(s) <= MaxIDLength
	}
	switch {
	case c.At <= 0:
		return "no time"
	case c.At > math.MaxInt64-int64(max(m.cfg.Lease, m.cfg.KeyRetention)):
		return "time too far ahead" // a lease or retention added to it would overflow
	case !idOK(c.IdempotencyKey, c.Kind == Assign):
		return "idempotency key missing, too long or not UTF-8"
	}
	// Each kind carries only its own fields. Anything else set would be a client bug, and
	// would also be in the log without ever being checked: invalid UTF-8 there, for
	// example, would not survive encoding, so the entry would not decode to this command.
	rest := c
	rest.Kind, rest.At, rest.IdempotencyKey = 0, 0, ""
	switch c.Kind {
	case UpdateVehicle:
		rest.VehicleID, rest.Seq, rest.Status = "", 0, 0
	case Assign:
		rest.VehicleID, rest.RiderID, rest.ExpectedVersion = "", "", 0
	case Complete, Renew:
		rest.AssignmentID, rest.FencingToken = "", 0
	}
	if rest != (Command{}) {
		return "a field this kind of command does not use is set"
	}
	switch c.Kind {
	case UpdateVehicle:
		if !idOK(c.VehicleID, true) || c.Seq == 0 || (c.Status != Available && c.Status != Offline) {
			return "an update needs a vehicle ID, a seq above 0, and status available or offline"
		}
		if c.IdempotencyKey != "" {
			return "an update carries no idempotency key: its seq makes it idempotent"
		}
	case Assign:
		if !idOK(c.VehicleID, true) || !idOK(c.RiderID, true) || c.ExpectedVersion == 0 {
			return "an assign needs a vehicle ID, a rider ID and an expected version"
		}
	case Complete, Renew:
		if !idOK(c.AssignmentID, true) || c.FencingToken == 0 {
			return "needs an assignment ID and a fencing token"
		}
		if c.Kind == Renew && c.IdempotencyKey != "" {
			return "a renewal carries no idempotency key: renewing twice is harmless"
		}
	case Expire:
		if c.IdempotencyKey != "" {
			return "an expiry carries only its time"
		}
	default:
		return "unknown kind"
	}
	return ""
}

func (m *Machine) updateVehicle(c Command) Result {
	v, ok := m.vehicles[c.VehicleID]
	if !ok {
		v = &Vehicle{ID: c.VehicleID, Status: c.Status, Version: 1, LastSeq: c.Seq}
		m.vehicles[c.VehicleID] = v
		return Result{Code: OK, Vehicle: copyOf(v)}
	}
	if c.Seq <= v.LastSeq {
		return Result{Code: StaleSeq, Reason: fmt.Sprintf("seq %d is not above %d", c.Seq, v.LastSeq), Vehicle: copyOf(v)}
	}
	v.LastSeq = c.Seq
	if v.Status != Assigned && v.Status != c.Status {
		v.Status = c.Status
		v.Version++
	}
	return Result{Code: OK, Vehicle: copyOf(v)}
}

func (m *Machine) assign(c Command) Result {
	v, ok := m.vehicles[c.VehicleID]
	if !ok {
		return Result{Code: NotFound, Reason: "no such vehicle"}
	}
	if v.Status != Available || v.Version != c.ExpectedVersion {
		return Result{Code: Conflict, Reason: fmt.Sprintf("vehicle is %v at version %d, expected available at %d",
			v.Status, v.Version, c.ExpectedVersion), Vehicle: copyOf(v)}
	}
	m.created++
	a := &Assignment{
		ID: fmt.Sprintf("a%d", m.created), IdempotencyKey: c.IdempotencyKey, RiderID: c.RiderID,
		VehicleID: v.ID, FencingToken: v.FencingToken + 1, CreatedAt: c.At,
		LeaseExpiry: c.At + int64(m.cfg.Lease), State: Active,
	}
	m.assignments[a.ID] = a
	v.Status, v.AssignmentID, v.FencingToken, v.LeaseExpiry = Assigned, a.ID, a.FencingToken, a.LeaseExpiry
	v.Version++
	return Result{Code: OK, Vehicle: copyOf(v), Assignment: copyOfAssignment(a)}
}

// current finds an assignment and checks the caller's fencing token against its vehicle.
func (m *Machine) current(c Command) (*Assignment, *Vehicle, Result, bool) {
	a, ok := m.assignments[c.AssignmentID]
	if !ok {
		return nil, nil, Result{Code: NotFound, Reason: "no such assignment"}, false
	}
	v := m.vehicles[a.VehicleID]
	if c.FencingToken != v.FencingToken || c.FencingToken != a.FencingToken {
		return nil, nil, Result{Code: StaleToken, Reason: fmt.Sprintf("token %d, current %d", c.FencingToken, v.FencingToken),
			Vehicle: copyOf(v), Assignment: copyOfAssignment(a)}, false
	}
	if a.State != Active {
		return nil, nil, Result{Code: NotActive, Reason: "assignment is " + a.State.String(),
			Vehicle: copyOf(v), Assignment: copyOfAssignment(a)}, false
	}
	return a, v, Result{}, true
}

func (m *Machine) complete(c Command) Result {
	a, v, r, ok := m.current(c)
	if !ok {
		return r
	}
	a.State = Completed
	m.release(v)
	return Result{Code: OK, Vehicle: copyOf(v), Assignment: copyOfAssignment(a)}
}

func (m *Machine) renew(c Command) Result {
	a, v, r, ok := m.current(c)
	if !ok {
		return r
	}
	a.LeaseExpiry = c.At + int64(m.cfg.Lease)
	v.LeaseExpiry = a.LeaseExpiry
	return Result{Code: OK, Vehicle: copyOf(v), Assignment: copyOfAssignment(a)}
}

// release frees a vehicle whose assignment ended. It becomes available: the next
// location update can still make it offline.
func (m *Machine) release(v *Vehicle) {
	v.Status, v.AssignmentID, v.LeaseExpiry = Available, "", 0
	v.Version++
}

func (m *Machine) expire(c Command) Result {
	n := 0
	for _, id := range sortedKeys(m.assignments) {
		a := m.assignments[id]
		if a.State == Active && a.LeaseExpiry <= c.At {
			a.State = Expired
			m.release(m.vehicles[a.VehicleID])
			n++
		}
	}
	// Keys and ended assignments are kept for the retention, then forgotten. A retry
	// later than that is no longer recognised: the retention must be longer than any
	// client retries.
	for _, k := range sortedKeys(m.keys) {
		if m.keys[k].At+int64(m.cfg.KeyRetention) <= c.At && !m.holds(m.keys[k]) {
			delete(m.keys, k)
		}
	}
	for _, id := range sortedKeys(m.assignments) {
		if a := m.assignments[id]; a.State != Active && a.CreatedAt+int64(m.cfg.KeyRetention) <= c.At {
			delete(m.assignments, id)
		}
	}
	return Result{Code: OK, Expired: n}
}

// holds says whether a key's assignment is still active. Such a key is kept past the
// retention: forgetting it would let a retry make a second assignment (invariant 3).
func (m *Machine) holds(k keyed) bool {
	if k.Kind != Assign {
		return false
	}
	a, ok := m.assignments[k.Result.Assignment.ID]
	return ok && a.State == Active
}

func copyOf(v *Vehicle) *Vehicle { c := *v; return &c }

func copyOfAssignment(a *Assignment) *Assignment { c := *a; return &c }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Check verifies the state's own consistency, invariant 1 of the outline among it: every
// assigned vehicle has exactly one active assignment, which names it and holds its current
// token, and every active assignment's vehicle is assigned to it. It also checks what a
// snapshot could get wrong: values out of range, and assignment IDs that a later assign
// would reuse. It returns the first problem found.
func (m *Machine) Check() error {
	for _, id := range sortedKeys(m.vehicles) {
		v := m.vehicles[id]
		switch {
		case v.ID != id:
			return fmt.Errorf("vehicle %s is filed under %s", v.ID, id)
		case v.Status < Available || v.Status > Offline:
			return fmt.Errorf("vehicle %s has %v", id, v.Status)
		case v.Version == 0 || v.LastSeq == 0:
			return fmt.Errorf("vehicle %s has version %d and seq %d; both start at 1", id, v.Version, v.LastSeq)
		case v.Status != Assigned && (v.AssignmentID != "" || v.LeaseExpiry != 0):
			return fmt.Errorf("vehicle %s is %v but holds assignment %q", id, v.Status, v.AssignmentID)
		}
	}
	active := map[string]string{}
	for _, id := range sortedKeys(m.assignments) {
		a := m.assignments[id]
		n, err := strconv.ParseUint(strings.TrimPrefix(id, "a"), 10, 64)
		v, ok := m.vehicles[a.VehicleID]
		switch {
		case a.ID != id:
			return fmt.Errorf("assignment %s is filed under %s", a.ID, id)
		case !strings.HasPrefix(id, "a") || err != nil || n == 0 || n > m.created || id != "a"+strconv.FormatUint(n, 10):
			return fmt.Errorf("assignment ID %s is not one of a1 to a%d", id, m.created)
		case a.State < Active || a.State > Expired:
			return fmt.Errorf("assignment %s has %v", id, a.State)
		case !ok:
			return fmt.Errorf("assignment %s names unknown vehicle %s", id, a.VehicleID)
		case a.FencingToken == 0 || a.FencingToken > v.FencingToken:
			return fmt.Errorf("assignment %s has token %d; its vehicle's is %d", id, a.FencingToken, v.FencingToken)
		case a.State != Active:
			continue
		case active[a.VehicleID] != "":
			return fmt.Errorf("vehicle %s has two active assignments, %s and %s", a.VehicleID, active[a.VehicleID], id)
		}
		active[a.VehicleID] = id
		if v.Status != Assigned || v.AssignmentID != id || v.FencingToken != a.FencingToken ||
			v.LeaseExpiry != a.LeaseExpiry || a.LeaseExpiry <= 0 {
			return fmt.Errorf("active assignment %s (token %d, lease %d), but vehicle %s is %v with assignment %q, token %d, lease %d",
				id, a.FencingToken, a.LeaseExpiry, v.ID, v.Status, v.AssignmentID, v.FencingToken, v.LeaseExpiry)
		}
	}
	for _, id := range sortedKeys(m.vehicles) {
		if v := m.vehicles[id]; v.Status == Assigned && active[id] != v.AssignmentID {
			return fmt.Errorf("vehicle %s is assigned to %s, which is not active", id, v.AssignmentID)
		}
	}
	for _, key := range sortedKeys(m.keys) {
		k := m.keys[key]
		if (k.Kind != Assign && k.Kind != Complete) || k.Result.Code != OK || k.Result.Assignment == nil {
			return fmt.Errorf("idempotency key %s holds a %v result of a kind-%d command", key, k.Result.Code, k.Kind)
		}
	}
	return nil
}
