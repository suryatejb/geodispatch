package wal

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	stdmaps "maps"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
)

// crashFS is an in-memory FS that can lose power, or have its process killed.
//
// A power cut (crash) loses what was not durable, the way a real disk may:
//   - A file keeps what was synced. Of what was written after, it keeps a random part:
//     up to a random length, with random 512-byte blocks in it never written (zeros), so
//     a write's later blocks may survive while its earlier ones don't.
//   - A directory keeps the changes (files created, renamed or removed, directories
//     made) made before it was last synced, and the first few of those made since, in
//     order, as a journaling file system may write them out before it is asked to.
//
// A killed process (kill) loses nothing: the kernel keeps what was written, synced or
// not, and a power cut later may still lose it.
//
// A call can be set to fail, as if the power went during it (calls); such a call may or
// may not have reached the disk. A file sync, a truncate or a remove can be set to fail
// with an I/O error instead (failSync, failTruncate, failRemove). A directory can be
// locked, as OS.Lock does; a kill or a power cut releases every lock.
type crashFS struct {
	live       map[string]*inode // the names as the running program sees them
	synced     map[string]*inode // the names as they are on disk
	dirs       map[string]bool   // the directories as the program sees them
	syncedDirs map[string]bool   // the directories on disk
	pending    []dirOp           // changes to names not yet synced, in order
	rnd        *rand.Rand        // if set, decides what a power cut keeps
	// calls, if above 0, counts down the calls that change something; at 0 the disk is
	// gone, as if the power failed there: every later call fails until crash.
	calls int
	// failSync, if above 0, counts down the file syncs; the one it reaches 0 at fails
	// with an I/O error, as a disk error makes fsync fail. Linux then marks the pages as
	// written: they still read back, a later sync reports success, but a power cut
	// loses them.
	failSync int
	// failTruncate and failRemove, if above 0, count down those calls the same way; the
	// one reaching 0 fails with an I/O error and changes nothing.
	failTruncate, failRemove int
	// locks holds each locked directory's holder; a kill or a power cut ends the
	// process, and with it every lock.
	locks map[string]*crashLock
}

type crashLock struct {
	c   *crashFS
	dir string
}

// Close releases the lock, if it is still this one's.
func (l *crashLock) Close() error {
	if l.c.locks[l.dir] == l {
		delete(l.c.locks, l.dir)
	}
	return nil
}

// Lock locks dir, as OS.Lock does.
func (c *crashFS) Lock(dir string) (io.Closer, error) {
	dir = path.Clean(dir)
	if !c.dirs[dir] {
		return nil, fs.ErrNotExist
	}
	if c.locks[dir] != nil {
		return nil, fmt.Errorf("%w: %s", ErrInUse, dir)
	}
	if c.locks == nil {
		c.locks = map[string]*crashLock{}
	}
	l := &crashLock{c: c, dir: dir}
	c.locks[dir] = l
	return l, nil
}

// failNow counts down one of the fail counters, and reports whether this call fails.
func failNow(n *int) bool {
	if *n > 0 {
		*n--
		return *n == 0
	}
	return false
}

var errIO = errors.New("crashFS: input/output error")

var errPowerCut = errors.New("crashFS: the power is cut")

type inode struct {
	data   []byte
	synced int      // how many bytes of data are durable
	lost   [][2]int // byte ranges a failed sync dropped: a power cut zeroes them
}

func newCrashFS() *crashFS {
	return &crashFS{live: map[string]*inode{}, synced: map[string]*inode{}, dirs: map[string]bool{"/": true},
		syncedDirs: map[string]bool{"/": true}}
}

// withFile returns a crashFS holding one durable file.
func withFile(name string, data []byte) *crashFS {
	c := newCrashFS()
	c.dirs[path.Dir(name)], c.syncedDirs[path.Dir(name)] = true, true
	n := &inode{data: slices.Clone(data), synced: len(data)}
	c.live[name], c.synced[name] = n, n
	return c
}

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

// mayLand reports whether a call cut short reached the disk anyway.
func (c *crashFS) mayLand() bool { return c.rnd != nil && c.rnd.IntN(2) == 0 }

// kill ends the process: nothing is lost, and calls work again.
func (c *crashFS) kill() { c.calls, c.locks = 0, nil }

// crash cuts the power.
func (c *crashFS) crash() {
	c.calls, c.locks = 0, nil
	if c.rnd != nil {
		for _, op := range c.pending[:c.rnd.IntN(len(c.pending)+1)] {
			op.apply(c.synced, c.syncedDirs)
		}
	}
	c.pending = nil
	// A directory survives only if every directory above it does.
	for d := range c.syncedDirs {
		for up := d; up != "/"; up = path.Dir(up) {
			if !c.syncedDirs[up] {
				delete(c.syncedDirs, d)
				break
			}
		}
	}
	c.dirs = maps(c.syncedDirs)
	c.live = map[string]*inode{}
	// In name order, so that a seed always draws the same numbers for the same file.
	for _, name := range slices.Sorted(stdmaps.Keys(c.synced)) {
		n := c.synced[name]
		if !c.syncedDirs[path.Dir(name)] {
			delete(c.synced, name)
			continue
		}
		keep := n.synced
		if c.rnd != nil && len(n.data) > keep {
			keep += c.rnd.IntN(len(n.data) - keep + 1)
			for block := n.synced / 512 * 512; block < keep; block += 512 {
				if c.rnd.IntN(3) == 0 {
					for i := max(block, n.synced); i < min(block+512, keep); i++ {
						n.data[i] = 0
					}
				}
			}
		}
		n.data = n.data[:keep:keep]
		for _, r := range n.lost {
			clear(n.data[min(r[0], keep):min(r[1], keep)])
		}
		n.lost = nil
		n.synced = keep
		c.live[name] = n
	}
}

func maps(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (c *crashFS) MkdirAll(dir string) error {
	dir = path.Clean(dir)
	if c.dirs[dir] {
		return nil
	}
	if err := c.MkdirAll(path.Dir(dir)); err != nil {
		return err
	}
	if c.cut() {
		return errPowerCut
	}
	c.dirs[dir] = true
	c.pending = append(c.pending, dirOp{mkdir: dir})
	return nil
}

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
	name = path.Clean(name)
	if _, ok := c.live[name]; ok {
		return nil, fs.ErrExist
	}
	if !c.dirs[path.Dir(name)] {
		return nil, fs.ErrNotExist
	}
	cut := c.cut()
	if cut && !c.mayLand() {
		return nil, errPowerCut
	}
	n := &inode{}
	c.live[name] = n
	c.pending = append(c.pending, dirOp{name: name, n: n})
	if cut {
		return nil, errPowerCut
	}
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
	if failNow(&c.failTruncate) {
		return errIO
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
	var lost [][2]int
	for _, r := range n.lost {
		if r[0] < int(size) {
			lost = append(lost, [2]int{r[0], min(r[1], int(size))})
		}
	}
	n.lost = lost
	return nil
}

func (c *crashFS) Rename(oldName, newName string) error {
	oldName, newName = path.Clean(oldName), path.Clean(newName)
	n, ok := c.live[oldName]
	if !ok {
		return fs.ErrNotExist
	}
	cut := c.cut()
	if cut && !c.mayLand() {
		return errPowerCut
	}
	delete(c.live, oldName)
	c.live[newName] = n
	c.pending = append(c.pending, dirOp{from: oldName, name: newName, n: n})
	if cut {
		return errPowerCut
	}
	return nil
}

func (c *crashFS) Remove(name string) error {
	name = path.Clean(name)
	if _, ok := c.live[name]; !ok {
		return nil
	}
	cut := c.cut()
	if cut && !c.mayLand() {
		return errPowerCut
	}
	if !cut && failNow(&c.failRemove) {
		return errIO
	}
	delete(c.live, name)
	c.pending = append(c.pending, dirOp{from: name})
	if cut {
		return errPowerCut
	}
	return nil
}

// SyncDir makes dir's changes durable.
func (c *crashFS) SyncDir(dir string) error {
	if c.cut() {
		return errPowerCut
	}
	dir = path.Clean(dir)
	var rest []dirOp
	for _, op := range c.pending {
		if op.dir() == dir {
			op.apply(c.synced, c.syncedDirs)
		} else {
			rest = append(rest, op)
		}
	}
	c.pending = rest
	return nil
}

// dump copies every live file, to compare before and after.
func (c *crashFS) dump() map[string]string {
	out := map[string]string{}
	for name, n := range c.live {
		out[name] = string(n.data)
	}
	return out
}

// files lists the live files and their sizes, for test messages.
func (c *crashFS) files() string {
	var names []string
	for name, n := range c.live {
		names = append(names, name+":"+strings.Repeat("#", min(len(n.data)/64, 20)))
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

// dirOp is a change to a directory: a file created (name), renamed (from, name) or
// removed (from), or a directory made in it (mkdir).
type dirOp struct {
	from, name, mkdir string
	n                 *inode
}

func (op dirOp) dir() string {
	switch {
	case op.mkdir != "":
		return path.Dir(op.mkdir)
	case op.name != "":
		return path.Dir(op.name)
	}
	return path.Dir(op.from)
}

func (op dirOp) apply(names map[string]*inode, dirs map[string]bool) {
	if op.mkdir != "" {
		dirs[op.mkdir] = true
		return
	}
	if op.from != "" {
		delete(names, op.from)
	}
	if op.name != "" {
		names[op.name] = op.n
	}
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
	if f.fs.failSync > 0 {
		if f.fs.failSync--; f.fs.failSync == 0 {
			f.n.lost = append(f.n.lost, [2]int{f.n.synced, len(f.n.data)})
			f.n.synced = len(f.n.data) // marked as written, though it is not
			return errIO
		}
	}
	f.n.synced = len(f.n.data)
	return nil
}

func (f *crashFile) Close() error { f.closed = true; return nil }
