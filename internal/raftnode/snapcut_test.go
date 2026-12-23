package raftnode

import (
	"fmt"
	"math"
	"path/filepath"
	"testing"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/assign"
	raftnodev1 "github.com/suryatejb/geodispatch/internal/raftnode/proto/geodispatch/raftnode/v1"
)

// cutEvery runs step once for each write it makes, with the power cut after that
// write, then once with no cut; after each run, check gets the log reopened. It
// returns the number of cuts made.
func cutEvery(t *testing.T, prepare func(*Storage), step func(*Storage) error, check func(st *Storage, cut bool)) int {
	t.Helper()
	for k := int64(1); k < 200; k++ {
		sw := &powerSwitch{}
		fs := newPowerFS(sw)
		dir := filepath.Join(t.TempDir(), "wal")
		st, err := OpenStorage(fs, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		prepare(st)
		sw.armed.Store(k)
		err = step(st)
		cut := sw.off.Load()
		if !cut && err != nil {
			t.Fatalf("with no cut: %v", err)
		}
		_ = st.Close() // fails with the power off
		if _, _, _, err := fs.restore(); err != nil {
			t.Fatal(err)
		}
		sw.off.Store(false)
		sw.armed.Store(0)
		st, err = OpenStorage(fs, dir, false)
		if err != nil {
			t.Fatalf("cut after write %d: reopening: %v", k, err)
		}
		check(st, cut)
		startsRaft(t, st, fmt.Sprintf("cut after write %d", k))
		_ = st.Close()
		if !cut {
			return int(k - 1)
		}
	}
	t.Fatal("the step still writes after 200 writes")
	return 0
}

// startsRaft checks that Raft starts from the log as Start would, from its snapshot.
func startsRaft(t *testing.T, st *Storage, what string) {
	t.Helper()
	snap, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: Raft can't start from the reopened log: %v", what, r)
		}
	}()
	if _, err := raft.NewRawNode(&raft.Config{ID: 1, ElectionTick: 10, HeartbeatTick: 1, Storage: st,
		Applied: snap.GetMetadata().GetIndex(), MaxSizePerMsg: maxSizePerMsg, MaxInflightMsgs: 256}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func entries(from, to, term uint64) []*pb.Entry {
	var es []*pb.Entry
	for i := from; i <= to; i++ {
		es = append(es, &pb.Entry{Index: proto.Uint64(i), Term: proto.Uint64(term), Type: pb.EntryType_EntryNormal.Enum(), Data: []byte("entry")})
	}
	return es
}

func hardState(term, vote, commit uint64) *pb.HardState {
	return &pb.HardState{Term: proto.Uint64(term), Vote: proto.Uint64(vote), Commit: proto.Uint64(commit)}
}

// A follower installs a leader's snapshot: the snapshot is saved, then the hard state.
// A power cut after any write leaves a log that reopens as either the follower's old
// log or the one with the snapshot, with its commit index at least the snapshot's, and
// Raft starts from it.
func TestPowerCutDuringASnapshotInstall(t *testing.T) {
	cs := &pb.ConfState{Voters: []uint64{1, 2, 3}}
	m, err := assign.New(assign.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	data, err := encodeSnapshot(cs, m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	snap := &pb.Snapshot{Data: data, Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(10), Term: proto.Uint64(2), ConfState: cs}}
	var installed, old int
	cuts := cutEvery(t,
		func(st *Storage) { // the follower: entries 1 to 3 of term 1, 2 committed
			if err := st.Persist(raft.Ready{HardState: hardState(1, 1, 2), Entries: entries(1, 3, 1)}); err != nil {
				t.Fatal(err)
			}
		},
		func(st *Storage) error { return st.Persist(raft.Ready{Snapshot: snap, HardState: hardState(2, 0, 10)}) },
		func(st *Storage, cut bool) {
			got, _ := st.Snapshot()
			hs, _, _ := st.InitialState()
			first, _ := st.FirstIndex()
			last, _ := st.LastIndex()
			switch i := got.GetMetadata().GetIndex(); {
			case i == 10 && hs.GetCommit() >= 10 && first == 11 && last == 10:
				installed++
				if _, err := restore(assign.DefaultConfig, got); err != nil {
					t.Errorf("the installed snapshot does not restore: %v", err)
				}
			case i == 0 && hs.GetCommit() == 2 && first == 1 && last == 3:
				old++
				if !cut {
					t.Error("with no cut, the snapshot is not in the log")
				}
			default:
				t.Errorf("reopened with snapshot %d, commit %d, entries %d to %d", i, hs.GetCommit(), first, last)
			}
		})
	t.Logf("%d cuts: %d reopened with the old log, %d with the snapshot (and the run with no cut)", cuts, old, installed-1)
	if cuts == 0 || old == 0 || installed < 2 {
		t.Fatalf("the cuts did not cover both sides of the install: %d cuts, %d old, %d installed", cuts, old, installed)
	}
}

// A replica takes a snapshot and compacts its log (TakeSnapshot). A power cut after any
// write loses no entry: the log reopens with every entry and the commit index, with or
// without the snapshot, and Raft starts from it.
func TestPowerCutDuringTakeSnapshot(t *testing.T) {
	cs := &pb.ConfState{Voters: []uint64{1, 2, 3}}
	m, err := assign.New(assign.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	data, err := encodeSnapshot(cs, m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var with, without int
	cuts := cutEvery(t,
		func(st *Storage) {
			if err := st.Persist(raft.Ready{HardState: hardState(1, 1, 50), Entries: entries(1, 50, 1)}); err != nil {
				t.Fatal(err)
			}
		},
		func(st *Storage) error { return st.TakeSnapshot(45, cs, data, 40) },
		func(st *Storage, cut bool) {
			got, _ := st.Snapshot()
			hs, _, _ := st.InitialState()
			first, _ := st.FirstIndex()
			last, _ := st.LastIndex()
			if hs.GetCommit() != 50 || last != 50 {
				t.Errorf("reopened with commit %d and entries to %d, want 50 and 50", hs.GetCommit(), last)
			}
			if es, err := st.Entries(first, last+1, math.MaxUint64); err != nil || uint64(len(es)) != last-first+1 {
				t.Errorf("entries %d to %d: %d read, %v", first, last, len(es), err)
			}
			switch got.GetMetadata().GetIndex() {
			case 45:
				with++
			case 0:
				without++
				if !cut {
					t.Error("with no cut, the snapshot is not in the log")
				}
			default:
				t.Errorf("reopened with a snapshot at %d", got.GetMetadata().GetIndex())
			}
		})
	t.Logf("%d cuts: %d reopened without the snapshot, %d with it (and the run with no cut)", cuts, without, with-1)
	if cuts == 0 || without == 0 || with < 2 {
		t.Fatalf("the cuts did not cover both sides of the snapshot: %d cuts, %d without, %d with", cuts, without, with)
	}
}

// The largest snapshot a replica takes fits in one message of the transport, with every
// other field of the message and of its metadata at its largest, in the SendRequest
// that carries it on the wire.
func TestLargestSnapshotFitsAMessage(t *testing.T) {
	big := proto.Uint64(math.MaxUint64)
	ids := make([]uint64, 9)
	for i := range ids {
		ids[i] = math.MaxUint64 - uint64(i)
	}
	m := &pb.Message{Type: pb.MessageType_MsgSnap.Enum(), To: big, From: big, Term: big, LogTerm: big, Index: big, Commit: big,
		Reject: proto.Bool(true), RejectHint: big,
		Snapshot: &pb.Snapshot{Data: make([]byte, maxSnapshot), Metadata: &pb.SnapshotMetadata{Index: big, Term: big,
			ConfState: &pb.ConfState{Voters: ids, Learners: ids, VotersOutgoing: ids, LearnersNext: ids, AutoLeave: proto.Bool(true)}}}}
	if n := proto.Size(&raftnodev1.SendRequest{Message: m}); n > MaxMessage {
		t.Fatalf("a request with the largest snapshot has %d bytes, over MaxMessage (%d)", n, MaxMessage)
	}
}
