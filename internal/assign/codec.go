package assign

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// CommandFormat is the version of the command encoding. A replica refuses a command in a
// newer format than it knows, rather than guess at it.
const CommandFormat = 1

// SnapshotFormat is the version of the snapshot encoding. A newer replica must keep
// reading every older format, so that it can restore a snapshot an older one wrote.
const SnapshotFormat = 1

type envelope struct {
	Format  int     `json:"format"`
	Command Command `json:"command"`
}

// EncodeCommand returns the bytes proposed to the Raft log.
func EncodeCommand(c Command) []byte {
	b, err := json.Marshal(envelope{Format: CommandFormat, Command: c})
	if err != nil {
		panic(err) // a Command has only plain fields
	}
	return b
}

// DecodeCommand reads a command from the log. Unknown fields and trailing data are
// refused, so that a command is never applied with parts of it ignored.
func DecodeCommand(b []byte) (Command, error) {
	var e envelope
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return Command{}, fmt.Errorf("assign: decoding a command: %w", err)
	}
	if dec.More() {
		return Command{}, errors.New("assign: data after the command")
	}
	if e.Format != CommandFormat {
		return Command{}, fmt.Errorf("assign: command format %d, this replica reads %d", e.Format, CommandFormat)
	}
	return e.Command, nil
}

// snapshot is the whole state, with every list sorted, so that equal states give equal
// bytes on every replica.
type snapshot struct {
	Format       int           `json:"format"`
	AppliedIndex uint64        `json:"applied_index"`
	Created      uint64        `json:"assignments_created"`
	Vehicles     []Vehicle     `json:"vehicles"`
	Assignments  []Assignment  `json:"assignments"`
	Keys         []snapshotKey `json:"idempotency_keys"`
}

type snapshotKey struct {
	Key string `json:"key"`
	keyed
}

// Snapshot encodes the state. Equal states give equal bytes.
func (m *Machine) Snapshot() []byte {
	s := snapshot{Format: SnapshotFormat, AppliedIndex: m.appliedIndex, Created: m.created,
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
	m, err := New(cfg)
	if err != nil {
		return nil, err
	}
	m.appliedIndex, m.created = s.AppliedIndex, s.Created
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
		m.keys[k.Key] = k.keyed
	}
	if err := m.Check(); err != nil {
		return nil, fmt.Errorf("assign: snapshot is inconsistent: %w", err)
	}
	if !slices.Equal(m.Snapshot(), b) {
		return nil, errors.New("assign: snapshot is not in its canonical form")
	}
	return m, nil
}
