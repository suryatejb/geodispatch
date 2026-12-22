package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
)

// checkDataDirs checks the log's directory with checkLogDir, and refuses a state
// directory (the rules file and the marker's copy on disk) that is not on a local disk.
func checkDataDirs(logDir, stateDir string) error {
	if err := checkLogDir(logDir); err != nil {
		return err
	}
	_, existing, err := resolve(stateDir)
	if err != nil {
		return err
	}
	return onALocalDisk("the state directory "+stateDir, existing)
}

// checkLogDir refuses a log directory that is not on a local disk, or that is the root
// of a file system. Symbolic links are followed first, so the checks apply to where
// the log really is. A directory that does not exist yet is checked through the
// nearest directory above it that does.
func checkLogDir(dir string) error {
	resolved, existing, err := resolve(dir)
	if err != nil {
		return err
	}
	if resolved == existing {
		if err := notAVolumeRoot(resolved); err != nil {
			return err
		}
	}
	return onALocalDisk("the log directory "+dir, existing)
}

// resolve follows the links in dir. It returns dir as resolved, and the deepest
// directory of it that exists.
func resolve(dir string) (resolved, existing string, err error) {
	p, rest := filepath.Clean(dir), ""
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(r, rest), r, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", "", err
		}
		rest, p = filepath.Join(filepath.Base(p), rest), parent
	}
}

// notAVolumeRoot refuses a directory that is the root of a file system (on another
// device than its parent, or its own parent): there, mkfs leaves lost+found, which the
// log refuses as a file it does not know. The log belongs in a directory inside the
// volume. This also refuses, conservatively, a directory bind-mounted from another
// file system and a btrfs subvolume; a bind mount within one file system is accepted.
func notAVolumeRoot(dir string) error {
	var st, parent syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return err
	}
	if err := syscall.Stat(filepath.Dir(dir), &parent); err != nil {
		return err
	}
	if st.Dev != parent.Dev || st.Ino == parent.Ino {
		return fmt.Errorf("the log directory %s is the root of a file system; put it in a directory inside it", dir)
	}
	return nil
}

// notLocal names the file systems the log refuses, by statfs(2) magic number: memory
// file systems, whose files no power cut leaves; network file systems, shared-disk
// cluster or parallel file systems, and user-space (FUSE) or hypervisor-shared ones
// (vboxsf, virtiofs), whose rules
// for syncing files and directories, and for flock(2), are not a local disk's.
var notLocal = map[uint32]string{
	0x01021994: "tmpfs", 0x858458f6: "ramfs",
	0x6969: "NFS", 0x517b: "SMB", 0xff534d42: "CIFS", 0xfe534d42: "SMB2", 0x01021997: "9P",
	0x00c36400: "Ceph", 0x5346414f: "AFS", 0x6b414653: "kAFS", 0x0bd00bd0: "Lustre", 0x73757245: "Coda",
	0x47504653: "GPFS", 0x7461636f: "OCFS2", 0x01161970: "GFS2",
	0x20030528: "OrangeFS", 0x19830326: "BeeGFS",
	0x65735546: "FUSE", 0x786f4256: "vboxsf", 0x6a656a63: "virtiofs",
}

// fsType returns the statfs(2) magic number of the file system dir is on.
var fsType = func(dir string) (uint32, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, err
	}
	return uint32(s.Type), nil
}

// onALocalDisk refuses dir, the directory what names is in or under, on a file system
// in notLocal.
func onALocalDisk(what, dir string) error {
	t, err := fsType(dir)
	if err != nil {
		return err
	}
	if name, ok := notLocal[t]; ok {
		return fmt.Errorf("%s is on %s (%s), not a local disk: the log's syncs and lock need a local file system", what, name, dir)
	}
	return nil
}
