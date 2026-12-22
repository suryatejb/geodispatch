// Package raftnode runs one replica of an assignment shard: etcd Raft on the replica's
// write-ahead log, applying committed commands to the assignment state machine.
package raftnode

import (
	"errors"
	"fmt"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// ErrNotNew means the replica was started as new, but its log already holds state: a
// replica that has run before must not start again as new, which would bootstrap it a
// second time.
var ErrNotNew = errors.New("raftnode: the replica is started as new, but its log holds state")

// ErrNoLog means the replica was not started as new, and has no log. Its disk was lost
// or emptied, or it points at the wrong directory; starting it from an empty log could
// make it vote twice in one term. It must be replaced (removed from the group and added
// back as new), never restarted as new on its own.
var ErrNoLog = errors.New("raftnode: the replica is not new, and has no log")

// Storage is etcd Raft's storage for one replica. Raft reads it from memory (a
// raft.MemoryStorage); every change is made durable in the write-ahead log first.
//
// The log keeps a snapshot's index and term, and the snapshot as bytes; those bytes are
// the whole Raft snapshot (the cluster's configuration, ConfState, and the state
// machine's data), so a restart recovers the configuration with it.
type Storage struct {
	*raft.MemoryStorage
	log *wal.Log
}

// OpenStorage opens the replica's log in dir and loads it. isNew says that the replica
// is joining for the first time; only then may the log be created. A replica that is
// not new and has no log gets ErrNoLog; one that is new but has state gets ErrNotNew.
// Any other error from the log (wal.ErrCorrupt, wal.ErrInUse, wal.ErrUnsafe from its
// sync) is returned as it is: the replica must stop.
func OpenStorage(fsys wal.FS, dir string, isNew bool) (*Storage, error) {
	l, st, err := wal.Open(fsys, dir, wal.Options{Create: isNew})
	if errors.Is(err, wal.ErrNoLog) {
		return nil, fmt.Errorf("%w: %w", ErrNoLog, err)
	}
	if err != nil {
		return nil, err
	}
	s, err := load(l, st, isNew)
	if err != nil {
		return nil, errors.Join(err, l.Close())
	}
	return s, nil
}

func load(l *wal.Log, st wal.State, isNew bool) (*Storage, error) {
	if isNew && (st.HardState != (wal.HardState{}) || st.Snap != (wal.Snap{}) || len(st.Entries) > 0) {
		return nil, ErrNotNew
	}
	ms := raft.NewMemoryStorage()
	if st.Snap.Index > 0 {
		snap := &pb.Snapshot{}
		if err := proto.Unmarshal(st.SnapData, snap); err != nil {
			return nil, fmt.Errorf("%w: the snapshot at %d does not decode: %w", wal.ErrCorrupt, st.Snap.Index, err)
		}
		md := snap.GetMetadata()
		if md.GetIndex() != st.Snap.Index || md.GetTerm() != st.Snap.Term {
			return nil, fmt.Errorf("%w: the snapshot holds index %d, term %d; the log names index %d, term %d",
				wal.ErrCorrupt, md.GetIndex(), md.GetTerm(), st.Snap.Index, st.Snap.Term)
		}
		if err := ms.ApplySnapshot(snap); err != nil {
			return nil, err
		}
	}
	if err := ms.SetHardState(toPBState(st.HardState)); err != nil {
		return nil, err
	}
	if err := ms.Append(toPBEntries(st.Entries)); err != nil {
		return nil, err
	}
	return &Storage{MemoryStorage: ms, log: l}, nil
}

// Persist makes what a Ready asks to be durable durable, before the replica sends the
// Ready's messages: the leader's snapshot first, then the hard state and the entries.
// Only once the log has them does it update the memory Raft reads. Any error means the
// replica must stop (and, for wal.ErrUnsafe, not reopen the log before the machine
// restarts); the memory is then left as it was.
func (s *Storage) Persist(rd raft.Ready) error {
	snap := !raft.IsEmptySnap(rd.Snapshot)
	if snap {
		b, err := proto.Marshal(rd.Snapshot)
		if err != nil {
			return fmt.Errorf("raftnode: encoding the snapshot: %w", err)
		}
		md := rd.Snapshot.GetMetadata()
		if err := s.log.SaveSnapshot(wal.Snap{Index: md.GetIndex(), Term: md.GetTerm()}, b); err != nil {
			return err
		}
	}
	hs := rd.HardState != nil && !raft.IsEmptyHardState(rd.HardState)
	if hs || len(rd.Entries) > 0 {
		var w wal.HardState
		if hs {
			w = wal.HardState{Term: rd.HardState.GetTerm(), Vote: rd.HardState.GetVote(), Commit: rd.HardState.GetCommit()}
		}
		if err := s.log.Save(w, toWALEntries(rd.Entries)); err != nil {
			return err
		}
	}
	if snap {
		if err := s.ApplySnapshot(rd.Snapshot); err != nil {
			return err
		}
	}
	if hs {
		if err := s.SetHardState(rd.HardState); err != nil {
			return err
		}
	}
	return s.Append(rd.Entries)
}

// Close closes the log. The Storage must not be used after it.
func (s *Storage) Close() error { return s.log.Close() }

func toPBState(hs wal.HardState) *pb.HardState {
	return &pb.HardState{Term: proto.Uint64(hs.Term), Vote: proto.Uint64(hs.Vote), Commit: proto.Uint64(hs.Commit)}
}

func toPBEntries(ents []wal.Entry) []*pb.Entry {
	out := make([]*pb.Entry, len(ents))
	for i, e := range ents {
		out[i] = &pb.Entry{Index: proto.Uint64(e.Index), Term: proto.Uint64(e.Term),
			Type: pb.EntryType(int32(e.Type)).Enum(), Data: e.Data} //nolint:gosec // a Raft entry type, stored from one
	}
	return out
}

func toWALEntries(ents []*pb.Entry) []wal.Entry {
	out := make([]wal.Entry, len(ents))
	for i, e := range ents {
		out[i] = wal.Entry{Index: e.GetIndex(), Term: e.GetTerm(), Type: uint32(e.GetType()), Data: e.GetData()} //nolint:gosec // entry types are small and positive
	}
	return out
}
