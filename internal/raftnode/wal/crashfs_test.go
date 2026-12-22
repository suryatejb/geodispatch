package wal

import (
	"errors"
	"io/fs"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
)

// crashFS is an in-memory FS that can crash. On a crash, each file keeps what was synced
// plus, if a random source is given, a random part of what was written after (a torn
// write). A directory keeps the changes (files created, renamed, removed) made before it
// was last synced, and, with a random source, the first few of the changes made since,
// in order, as a journaling file system may write them out before it is asked to. That
// is what a real disk may do after a power cut, and it is how the tests show that the
// log syncs what it must, in the order it must.
type crashFS struct {
	live    map[string]*inode // the names as the running program sees them
	synced  map[string]*inode // the names as they are on disk
	pending []dirOp           // changes to names not yet synced, in order
	dirs    map[string]bool
	// calls, if above 0, counts down the calls that change something; at 0 the disk is
	// gone, as if the power failed there: every later call fails until crash.
	calls int
}

var errPowerCut = errors.New("crashFS: the power is cut")

// cut reports whether a changing call must fail.
func (c *crashFS) cut() bool {
	if c.calls == 0 {
		return false
	}
	if c.calls == 1 {
		return true
	}
	c.calls--
	return false
}

type inode struct {
	data   []byte
	synced int // how many bytes of data are durable
}

func newCrashFS() *crashFS {
	return &crashFS{live: map[string]*inode{}, synced: map[string]*inode{}, dirs: map[string]bool{}}
}

// crash loses what was not synced. With r, a file may keep a random prefix of its unsynced
// bytes, as a write cut short would leave.
func (c *crashFS) crash(r *rand.Rand) {
	c.calls = 0
	if r != nil {
		for _, op := range c.pending[:r.IntN(len(c.pending)+1)] {
			op.apply(c.synced)
		}
	}
	c.pending = nil
	c.live = map[string]*inode{}
	for name, n := range c.synced {
		keep := n.synced
		if r != nil && len(n.data) > keep {
			keep += r.IntN(len(n.data) - keep + 1)
		}
		n.data = n.data[:keep:keep]
		n.synced = keep
		c.live[name] = n
	}
}

func (c *crashFS) MkdirAll(dir string) error { c.dirs[path.Clean(dir)] = true; return nil }

func (c *crashFS) ReadDir(dir string) ([]string, error) {
	dir = path.Clean(dir)
	if !c.dirs[dir] {
		return nil, fs.ErrNotExist
	}
	var names []string
	for name := range c.live {
		if path.Dir(name) == dir {
			names = append(names, path.Base(name))
		}
	}
	slices.Sort(names)
	return names, nil
}

func (c *crashFS) ReadFile(name string) ([]byte, error) {
	n, ok := c.live[path.Clean(name)]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return slices.Clone(n.data), nil
}

func (c *crashFS) Create(name string) (File, error) {
	if c.cut() {
		return nil, errPowerCut
	}
	name = path.Clean(name)
	if _, ok := c.live[name]; ok {
		return nil, fs.ErrExist
	}
	if !c.dirs[path.Dir(name)] {
		return nil, fs.ErrNotExist
	}
	n := &inode{}
	c.live[name] = n
	c.pending = append(c.pending, dirOp{name: name, n: n})
	return &crashFile{n: n, fs: c}, nil
}

func (c *crashFS) OpenAppend(name string) (File, error) {
	n, ok := c.live[path.Clean(name)]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return &crashFile{n: n, fs: c}, nil
}

// Truncate is durable at once, as OS.Truncate syncs.
func (c *crashFS) Truncate(name string, size int64) error {
	if c.cut() {
		return errPowerCut
	}
	n, ok := c.live[path.Clean(name)]
	if !ok {
		return fs.ErrNotExist
	}
	if size < 0 || size > int64(len(n.data)) {
		return errors.New("crashFS: truncate beyond the end")
	}
	n.data = n.data[:size:size]
	n.synced = int(size)
	return nil
}

func (c *crashFS) Rename(oldName, newName string) error {
	if c.cut() {
		return errPowerCut
	}
	oldName, newName = path.Clean(oldName), path.Clean(newName)
	n, ok := c.live[oldName]
	if !ok {
		return fs.ErrNotExist
	}
	delete(c.live, oldName)
	c.live[newName] = n
	c.pending = append(c.pending, dirOp{from: oldName, name: newName, n: n})
	return nil
}

func (c *crashFS) Remove(name string) error {
	if c.cut() {
		return errPowerCut
	}
	name = path.Clean(name)
	if _, ok := c.live[name]; ok {
		delete(c.live, name)
		c.pending = append(c.pending, dirOp{from: name})
	}
	return nil
}

// SyncDir makes dir's live entries the durable ones.
func (c *crashFS) SyncDir(dir string) error {
	if c.cut() {
		return errPowerCut
	}
	dir = path.Clean(dir)
	var rest []dirOp
	for _, op := range c.pending {
		if op.dir() == dir {
			op.apply(c.synced)
		} else {
			rest = append(rest, op)
		}
	}
	c.pending = rest
	return nil
}

// dirOp is a change to a directory's names: a file created (name), renamed (from, name)
// or removed (from).
type dirOp struct {
	from, name string
	n          *inode
}

func (op dirOp) dir() string {
	if op.name != "" {
		return path.Dir(op.name)
	}
	return path.Dir(op.from)
}

func (op dirOp) apply(names map[string]*inode) {
	if op.from != "" {
		delete(names, op.from)
	}
	if op.name != "" {
		names[op.name] = op.n
	}
}

// files lists the live files, for test messages.
func (c *crashFS) files() string {
	var names []string
	for name, n := range c.live {
		names = append(names, name+":"+strings.Repeat("#", min(len(n.data)/64, 20)))
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

type crashFile struct {
	n      *inode
	fs     *crashFS
	closed bool
}

func (f *crashFile) Write(p []byte) (int, error) {
	if f.closed {
		return 0, fs.ErrClosed
	}
	if f.fs.cut() {
		// Part of the write may have reached the file before the power went.
		f.n.data = append(f.n.data, p[:len(p)/2]...)
		return 0, errPowerCut
	}
	f.n.data = append(f.n.data, p...)
	return len(p), nil
}

func (f *crashFile) Sync() error {
	if f.closed {
		return fs.ErrClosed
	}
	if f.fs.cut() {
		return errPowerCut
	}
	f.n.synced = len(f.n.data)
	return nil
}

func (f *crashFile) Close() error { f.closed = true; return nil }
