package raftnode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/suryatejb/geodispatch/internal/raftnode/wal"
)

// sameStorage reports how a Storage read back from its log differs from want, a
// MemoryStorage that was given the same Readies directly; "" if it does not.
func sameStorage(got, want *raft.MemoryStorage) string {
	ghs, gcs, gerr := got.InitialState()
	whs, wcs, werr := want.InitialState()
	if gerr != nil || werr != nil {
		return fmt.Sprintf("InitialState: %v, %v", gerr, werr)
	}
	if ghs.GetTerm() != whs.GetTerm() || ghs.GetVote() != whs.GetVote() || ghs.GetCommit() != whs.GetCommit() {
		return fmt.Sprintf("hard state %v, want %v", ghs, whs)
	}
	if !proto.Equal(gcs, wcs) {
		return fmt.Sprintf("configuration %v, want %v", gcs, wcs)
	}
	gs, _ := got.Snapshot()
	ws, _ := want.Snapshot()
	if !proto.Equal(gs, ws) {
		return fmt.Sprintf("snapshot %v, want %v", gs, ws)
	}
	gf, _ := got.FirstIndex()
	wf, _ := want.FirstIndex()
	gl, _ := got.LastIndex()
	wl, _ := want.LastIndex()
	if gf != wf || gl != wl {
		return fmt.Sprintf("entries %d..%d, want %d..%d", gf, gl, wf, wl)
	}
	if wl < wf {
		return ""
	}
	ge, gerr := got.Entries(gf, gl+1, 1<<62)
	we, werr := want.Entries(wf, wl+1, 1<<62)
	if gerr != nil || werr != nil {
		return fmt.Sprintf("Entries: %v, %v", gerr, werr)
	}
	for i := range we {
		if !sameEntry(ge[i], we[i]) {
			return fmt.Sprintf("entry %d: %v, want %v", we[i].GetIndex(), ge[i], we[i])
		}
	}
	return ""
}

// sameEntry compares entries by value, as Raft reads them (an unset type is a normal
// entry, and no data is empty data); proto.Equal would also compare which fields were set.
func sameEntry(a, b *pb.Entry) bool {
	return a.GetIndex() == b.GetIndex() && a.GetTerm() == b.GetTerm() && a.GetType() == b.GetType() && bytes.Equal(a.GetData(), b.GetData())
}

// mirror applies a Ready to a plain MemoryStorage, as Persist must leave its memory.
func mirror(ms *raft.MemoryStorage, rd raft.Ready) error {
	if !raft.IsEmptySnap(rd.Snapshot) {
		if err := ms.ApplySnapshot(rd.Snapshot); err != nil {
			return err
		}
	}
	if rd.HardState != nil && !raft.IsEmptyHardState(rd.HardState) {
		if err := ms.SetHardState(rd.HardState); err != nil {
			return err
		}
	}
	return ms.Append(rd.Entries)
}

type member struct {
	id      uint64
	dir     string
	st      *Storage
	rn      *raft.RawNode
	mirror  *raft.MemoryStorage
	applied [][]byte // the normal entries' data, in the order applied
}

func config(id uint64, st *Storage) *raft.Config {
	return &raft.Config{ID: id, ElectionTick: 10, HeartbeatTick: 1, Storage: st,
		MaxSizePerMsg: 1 << 20, MaxInflightMsgs: 64, Logger: &raft.DefaultLogger{Logger: discardLogger()}}
}

// handle runs one Ready: persist, then (as the node will) the messages, then apply.
func (m *member) handle(t *testing.T, out *[]*pb.Message) {
	t.Helper()
	rd := m.rn.Ready()
	if err := m.st.Persist(rd); err != nil {
		t.Fatalf("replica %d: Persist: %v", m.id, err)
	}
	if err := mirror(m.mirror, rd); err != nil {
		t.Fatalf("replica %d: mirror: %v", m.id, err)
	}
	*out = append(*out, rd.Messages...)
	for _, e := range rd.CommittedEntries {
		switch e.GetType() {
		case pb.EntryType_EntryConfChange:
			var cc pb.ConfChange
			if err := proto.Unmarshal(e.GetData(), &cc); err != nil {
				t.Fatal(err)
			}
			m.rn.ApplyConfChange(&cc)
		case pb.EntryType_EntryNormal:
			if len(e.GetData()) > 0 {
				m.applied = append(m.applied, e.GetData())
			}
		}
	}
	m.rn.Advance(rd)
}

// restart closes the replica's log, opens it again, checks it against the mirror, and
// starts Raft on it as a restarted replica does: from the log, replaying the committed
// entries.
func (m *member) restart(t *testing.T) {
	t.Helper()
	if err := m.st.Close(); err != nil {
		t.Fatalf("replica %d: Close: %v", m.id, err)
	}
	st, err := OpenStorage(wal.OS{}, m.dir, false)
	if err != nil {
		t.Fatalf("replica %d: reopen: %v", m.id, err)
	}
	if d := sameStorage(st.MemoryStorage, m.mirror); d != "" {
		t.Fatalf("replica %d after a restart: %s", m.id, d)
	}
	rn, err := raft.NewRawNode(config(m.id, st))
	if err != nil {
		t.Fatalf("replica %d: restart: %v", m.id, err)
	}
	m.st, m.rn, m.applied = st, rn, nil
}

// TestReplicasRestartFromTheirLogs runs three replicas of etcd Raft on their logs, with
// messages dropped and replicas restarted at random. Each restart must read back what
// the replica had persisted, exactly; and no two replicas may ever apply different
// commands at the same position.
func TestReplicasRestartFromTheirLogs(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 99))
			peers := []raft.Peer{{ID: 1}, {ID: 2}, {ID: 3}}
			var ms []*member
			for _, p := range peers {
				dir := filepath.Join(t.TempDir(), "wal")
				st, err := OpenStorage(wal.OS{}, dir, true)
				if err != nil {
					t.Fatal(err)
				}
				rn, err := raft.NewRawNode(config(p.ID, st))
				if err != nil {
					t.Fatal(err)
				}
				if err := rn.Bootstrap(peers); err != nil {
					t.Fatal(err)
				}
				ms = append(ms, &member{id: p.ID, dir: dir, st: st, rn: rn, mirror: raft.NewMemoryStorage()})
			}
			t.Cleanup(func() {
				for _, m := range ms {
					_ = m.st.Close()
				}
			})
			proposed, restarts := 0, 0
			run := func(steps int, drop float64) {
				var msgs []*pb.Message
				for range steps {
					for _, m := range ms {
						if rng.IntN(3) == 0 {
							m.rn.Tick()
						}
						for m.rn.HasReady() {
							m.handle(t, &msgs)
						}
					}
					rng.Shuffle(len(msgs), func(i, j int) { msgs[i], msgs[j] = msgs[j], msgs[i] })
					for _, msg := range msgs {
						if rng.Float64() < drop {
							continue
						}
						_ = ms[msg.GetTo()-1].rn.Step(msg)
					}
					msgs = msgs[:0]
					if drop > 0 && rng.IntN(8) == 0 {
						m := ms[rng.IntN(len(ms))]
						if rn := m.rn.Status(); rn.Lead != 0 || rng.IntN(2) == 0 {
							_ = m.rn.Propose(fmt.Appendf(nil, "cmd %d", proposed))
							proposed++
						}
					}
					if drop > 0 && rng.IntN(25) == 0 {
						ms[rng.IntN(len(ms))].restart(t)
						restarts++
					}
				}
			}
			run(600, 0.15) // faults
			run(300, 0)    // then a quiet spell, in which everything committed reaches everyone
			if restarts == 0 || proposed == 0 {
				t.Fatalf("the run restarted %d replicas and proposed %d commands; it must do both", restarts, proposed)
			}
			longest := ms[0].applied
			for _, m := range ms {
				if len(m.applied) > len(longest) {
					longest = m.applied
				}
			}
			if len(longest) == 0 {
				t.Fatal("nothing was committed")
			}
			t.Logf("%d proposed, %d committed, %d restarts", proposed, len(longest), restarts)
			for _, m := range ms {
				if !slices.EqualFunc(m.applied, longest, bytes.Equal) {
					t.Fatalf("replica %d applied %d commands; another applied %d, or the same position differs", m.id, len(m.applied), len(longest))
				}
				m.restart(t) // and a last restart, once all is quiet
			}
		})
	}
}

// snapReady is a Ready as a follower gets one when the leader sends it a snapshot, then
// entries after it.
func snapReady(index, term, vote uint64, voters []uint64, data string, ents ...*pb.Entry) raft.Ready {
	return raft.Ready{
		Snapshot: &pb.Snapshot{Data: []byte(data), Metadata: &pb.SnapshotMetadata{
			Index: proto.Uint64(index), Term: proto.Uint64(term), ConfState: &pb.ConfState{Voters: voters}}},
		HardState: &pb.HardState{Term: proto.Uint64(term), Vote: proto.Uint64(vote), Commit: proto.Uint64(index)},
		Entries:   ents,
	}
}

func entry(index, term uint64, data string) *pb.Entry {
	return &pb.Entry{Index: proto.Uint64(index), Term: proto.Uint64(term), Type: pb.EntryType_EntryNormal.Enum(), Data: []byte(data)}
}

func TestLeadersSnapshotSurvivesARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wal")
	st, err := OpenStorage(wal.OS{}, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	want := raft.NewMemoryStorage()
	cc := &pb.Entry{Index: proto.Uint64(12), Term: proto.Uint64(2), Type: pb.EntryType_EntryConfChange.Enum(), Data: []byte("cc")}
	for _, rd := range []raft.Ready{
		snapReady(10, 2, 0, []uint64{1, 2, 3}, "state at 10", entry(11, 2, "a"), cc),
		{HardState: &pb.HardState{Term: proto.Uint64(3), Vote: proto.Uint64(2), Commit: proto.Uint64(12)}},
		snapReady(20, 3, 2, []uint64{1, 2, 3, 4}, "state at 20", entry(21, 3, "b")), // past the log's end
	} {
		if err := st.Persist(rd); err != nil {
			t.Fatalf("Persist: %v", err)
		}
		if err := mirror(want, rd); err != nil {
			t.Fatal(err)
		}
		if d := sameStorage(st.MemoryStorage, want); d != "" {
			t.Fatalf("in memory: %s", d)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if st, err = OpenStorage(wal.OS{}, dir, false); err != nil {
			t.Fatal(err)
		}
		if d := sameStorage(st.MemoryStorage, want); d != "" {
			t.Fatalf("after a restart: %s", d)
		}
	}
	_, cs, _ := st.InitialState()
	if !slices.Equal(cs.GetVoters(), []uint64{1, 2, 3, 4}) {
		t.Errorf("the configuration after a restart: %v, want voters 1-4", cs)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestANewReplicaIsSaidSoExplicitly(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	if _, err := OpenStorage(wal.OS{}, missing, false); !errors.Is(err, ErrNoLog) || !errors.Is(err, wal.ErrNoLog) {
		t.Fatalf("not new, no directory: %v, want ErrNoLog", err)
	}
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(wal.OS{}, empty, false); !errors.Is(err, ErrNoLog) {
		t.Fatalf("not new, an empty directory: %v, want ErrNoLog", err)
	}
	st, err := OpenStorage(wal.OS{}, empty, true)
	if err != nil {
		t.Fatalf("new, an empty directory: %v", err)
	}
	if last, _ := st.LastIndex(); last != 0 {
		t.Fatalf("a new replica's log ends at %d", last)
	}
	if err := st.Persist(raft.Ready{HardState: &pb.HardState{Term: proto.Uint64(1), Vote: proto.Uint64(1), Commit: proto.Uint64(0)},
		Entries: []*pb.Entry{entry(1, 1, "")}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(wal.OS{}, empty, true); !errors.Is(err, ErrNotNew) {
		t.Fatalf("new, a log with state: %v, want ErrNotNew", err)
	}
	// ErrNotNew must not leave the log locked: the replica, started right, opens it.
	st, err = OpenStorage(wal.OS{}, empty, false)
	if err != nil {
		t.Fatalf("not new, after a refused start as new: %v", err)
	}
	if hs, _, _ := st.InitialState(); hs.GetTerm() != 1 || hs.GetVote() != 1 {
		t.Fatalf("the vote was not kept: %v", hs)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// A new replica whose first start acknowledged nothing may start as new again.
	fresh := filepath.Join(root, "fresh")
	st, err = OpenStorage(wal.OS{}, fresh, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err = OpenStorage(wal.OS{}, fresh, true); err != nil {
		t.Fatalf("new again, nothing saved: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLogErrorsStopTheReplica(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wal")
	st, err := OpenStorage(wal.OS{}, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(wal.OS{}, dir, false); !errors.Is(err, wal.ErrInUse) {
		t.Fatalf("a second open: %v, want wal.ErrInUse", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(wal.OS{}, dir, false); !errors.Is(err, wal.ErrCorrupt) {
		t.Fatalf("a damaged log: %v, want wal.ErrCorrupt", err)
	}
	// A snapshot whose bytes name another position than the log does.
	dir = filepath.Join(t.TempDir(), "wal")
	l, _, err := wal.Open(wal.OS{}, dir, wal.Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := proto.Marshal(&pb.Snapshot{Metadata: &pb.SnapshotMetadata{Index: proto.Uint64(5), Term: proto.Uint64(1), ConfState: &pb.ConfState{Voters: []uint64{1}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SaveSnapshot(wal.Snap{Index: 6, Term: 1}, b); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(wal.OS{}, dir, false); !errors.Is(err, wal.ErrCorrupt) {
		t.Fatalf("a snapshot at another position: %v, want wal.ErrCorrupt", err)
	}
	if _, err := OpenStorage(wal.OS{}, dir, false); !errors.Is(err, wal.ErrCorrupt) {
		t.Fatalf("again (the refused open must release the log): %v, want wal.ErrCorrupt", err)
	}
}

// syncFailFS is the real file system whose file syncs fail once failing is set.
type syncFailFS struct {
	wal.OS
	failing *atomic.Bool
}

type syncFailFile struct {
	wal.File
	failing *atomic.Bool
}

func (f syncFailFS) Create(name string) (wal.File, error) {
	file, err := f.OS.Create(name)
	return syncFailFile{file, f.failing}, err
}

func (f syncFailFS) OpenAppend(name string) (wal.File, error) {
	file, err := f.OS.OpenAppend(name)
	return syncFailFile{file, f.failing}, err
}

func (f syncFailFile) Sync() error {
	if f.failing.Load() {
		return errors.New("syncFailFS: input/output error")
	}
	return f.File.Sync()
}

var _ io.Closer = syncFailFile{}

func TestFailedPersistLeavesMemoryAsItWas(t *testing.T) {
	var failing atomic.Bool
	st, err := OpenStorage(syncFailFS{failing: &failing}, filepath.Join(t.TempDir(), "wal"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Persist(raft.Ready{HardState: &pb.HardState{Term: proto.Uint64(1), Vote: proto.Uint64(1), Commit: proto.Uint64(1)},
		Entries: []*pb.Entry{entry(1, 1, "a")}}); err != nil {
		t.Fatal(err)
	}
	want := raft.NewMemoryStorage()
	_ = want.SetHardState(&pb.HardState{Term: proto.Uint64(1), Vote: proto.Uint64(1), Commit: proto.Uint64(1)})
	_ = want.Append([]*pb.Entry{entry(1, 1, "a")})
	failing.Store(true)
	for _, rd := range []raft.Ready{
		{HardState: &pb.HardState{Term: proto.Uint64(2), Vote: proto.Uint64(2), Commit: proto.Uint64(2)}, Entries: []*pb.Entry{entry(2, 2, "b")}},
		snapReady(5, 2, 0, []uint64{1}, "state"),
	} {
		if err := st.Persist(rd); err == nil {
			t.Fatal("Persist with the disk failing returned nil")
		}
		if d := sameStorage(st.MemoryStorage, want); d != "" {
			t.Fatalf("after a failed Persist, the memory Raft reads changed: %s", d)
		}
	}
}
