package assign

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

// CommandFormat is the version of the command encoding. A replica refuses a command in a
// newer format than it knows, rather than guess at it. Every new kind of command, and
// every new field, needs a new format: an older replica would otherwise refuse as invalid
// what a newer one applies, and the two would diverge.
const CommandFormat = 1

// SnapshotFormat is the version of the snapshot encoding. A newer replica must keep
// reading every older format, so that it can restore a snapshot an older one wrote.
const SnapshotFormat = 1

type envelope struct {
	Format  int     `json:"format"`
	Command Command `json:"command"`
}

// EncodeCommand returns the bytes proposed to the Raft log. It refuses a command with a
// string that is not valid UTF-8: JSON would replace the bad bytes, so the entry would not
// decode to this command, and DecodeCommand would refuse it on every replica. Such a
// command is invalid anyway; it must be refused before it is proposed, not after.
func EncodeCommand(c Command) ([]byte, error) {
	for _, s := range []string{c.VehicleID, c.RiderID, c.IdempotencyKey, c.AssignmentID} {
		if !utf8.ValidString(s) {
			return nil, fmt.Errorf("assign: command has a string that is not valid UTF-8: %q", s)
		}
	}
	b, err := json.Marshal(envelope{Format: CommandFormat, Command: c})
	if err != nil {
		return nil, fmt.Errorf("assign: encoding a command: %w", err)
	}
	return b, nil
}

// DecodeCommand reads a command from the log. Only the exact bytes EncodeCommand writes
// are accepted: unknown fields, trailing data, field names in another case, a field given
// twice and extra spaces are all refused, so a command is never applied with parts of it
// ignored, and one command has one encoding.
func DecodeCommand(b []byte) (Command, error) {
	// No DisallowUnknownFields here: the canonical check below refuses unknown fields
	// too, since they are not in what EncodeCommand writes.
	var e envelope
	if err := json.Unmarshal(b, &e); err != nil {
		return Command{}, fmt.Errorf("assign: decoding a command: %w", err)
	}
	if e.Format != CommandFormat {
		return Command{}, fmt.Errorf("assign: command format %d, this replica reads %d", e.Format, CommandFormat)
	}
	if again, err := EncodeCommand(e.Command); err != nil || !bytes.Equal(again, b) {
		return Command{}, errors.New("assign: command is not in its canonical form")
	}
	return e.Command, nil
}

// snapshot is the whole state, with every list sorted, so that equal states give equal
// bytes on every replica.
type snapshot struct {
	Format       int           `json:"format"`
	Config       snapshotCfg   `json:"config"`
	AppliedIndex uint64        `json:"applied_index"`
	Now          int64         `json:"now_unix_nano"`
	Created      uint64        `json:"assignments_created"`
	Vehicles     []Vehicle     `json:"vehicles"`
	Assignments  []Assignment  `json:"assignments"`
	Keys         []snapshotKey `json:"idempotency_keys"`
}

// snapshotCfg is the timing rules a snapshot was made with, in nanoseconds.
type snapshotCfg struct {
	Lease        int64 `json:"lease_ns"`
	KeyRetention int64 `json:"key_retention_ns"`
	MaxClockSkew int64 `json:"max_clock_skew_ns"`
}

func cfgOf(c Config) snapshotCfg {
	return snapshotCfg{Lease: int64(c.Lease), KeyRetention: int64(c.KeyRetention), MaxClockSkew: int64(c.MaxClockSkew)}
}

type snapshotKey struct {
	Key string `json:"key"`
	keyed
}

// Snapshot encodes the state. Equal states give equal bytes.
func (m *Machine) Snapshot() []byte {
	s := snapshot{Format: SnapshotFormat, Config: cfgOf(m.cfg), AppliedIndex: m.appliedIndex, Now: m.now, Created: m.created,
		Vehicles: []Vehicle{}, Assignments: []Assignment{}, Keys: []snapshotKey{}}
	for _, id := range sortedKeys(m.vehicles) {
		s.Vehicles = append(s.Vehicles, *m.vehicles[id])
	}
	for _, id := range sortedKeys(m.assignments) {
		s.Assignments = append(s.Assignments, *m.assignments[id])
	}
	for _, k := range sortedKeys(m.keys) {
		s.Keys = append(s.Keys, snapshotKey{Key: k, keyed: m.keys[k]})
	}
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return b
}

// Restore rebuilds a machine from a snapshot, and checks it: a snapshot that breaks the
// state's own rules is refused rather than served.
func Restore(cfg Config, b []byte) (*Machine, error) {
	var s snapshot
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("assign: decoding a snapshot: %w", err)
	}
	if s.Format < 1 || s.Format > SnapshotFormat {
		return nil, fmt.Errorf("assign: snapshot format %d, this replica reads 1 to %d", s.Format, SnapshotFormat)
	}
	if s.Config != cfgOf(cfg) {
		// Replicas with other timing rules would end leases at other times, and diverge.
		return nil, fmt.Errorf("assign: snapshot made with %+v, this replica has %+v", s.Config, cfgOf(cfg))
	}
	m, err := New(cfg)
	if err != nil {
		return nil, err
	}
	m.appliedIndex, m.created, m.now = s.AppliedIndex, s.Created, s.Now
	for _, v := range s.Vehicles {
		if _, dup := m.vehicles[v.ID]; dup {
			return nil, fmt.Errorf("assign: snapshot has vehicle %s twice", v.ID)
		}
		m.vehicles[v.ID] = &v
	}
	for _, a := range s.Assignments {
		if _, dup := m.assignments[a.ID]; dup {
			return nil, fmt.Errorf("assign: snapshot has assignment %s twice", a.ID)
		}
		m.assignments[a.ID] = &a
	}
	for _, k := range s.Keys {
		if _, dup := m.keys[k.Key]; dup {
			return nil, fmt.Errorf("assign: snapshot has idempotency key %q twice", k.Key)
		}
		m.keys[k.Key] = k.keyed
	}
	if err := m.Check(); err != nil {
		return nil, fmt.Errorf("assign: snapshot is inconsistent: %w", err)
	}
	// A snapshot in the current format must be in its canonical form. (When a format 2
	// comes, a format-1 snapshot is checked against the format-1 encoding of what it
	// decoded to, not against format 2.)
	if s.Format == SnapshotFormat && !slices.Equal(m.Snapshot(), b) {
		return nil, errors.New("assign: snapshot is not in its canonical form")
	}
	return m, nil
}
