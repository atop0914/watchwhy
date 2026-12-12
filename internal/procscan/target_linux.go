//go:build linux

package procscan

import (
	"errors"
	"os"
	"syscall"
)

// Stat resolves path the way inotify_add_watch would: symlinks are followed and
// the answer describes the object at the end of the walk, not the link. A tool
// that resolved the link instead would answer about an inode nobody watches.
func Stat(path string) (Target, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Target{}, &PathError{Path: path, Kind: classify(err), Err: err}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Target{}, &PathError{Path: path, Kind: PathOther, Err: errors.New("stat returned no Stat_t")}
	}
	// Both casts are no-ops on 64-bit and real widening on 32-bit: the point is
	// that the numbers travel as unsigned values, never as a decoded pair. The
	// device goes through KernelDev because stat and fdinfo describe the same
	// device two different ways (see that function).
	return Target{Path: path, Dev: KernelDev(uint64(st.Dev)), Ino: uint64(st.Ino)}, nil
}

// KernelDev converts a stat(2) dev_t into the 32-bit encoding the kernel prints
// as `sdev` in fdinfo.
//
// These are the same device written two ways, and for most filesystems they are
// the same number, which is why comparing them directly looks fine:
//
//	stat(2)   wide encoding — minor above 8 bits is pushed past bit 12, major
//	          above 12 bits is pushed past bit 32
//	fdinfo    the in-kernel MKDEV(major, minor): 12 major bits, 20 minor bits
//
// They are *identical* only when major is 0 and minor is under 256 — which is
// exactly the family the test container lives in (overlayfs 0:79, tmpfs 0:149),
// and never true for a real block device. On GitHub's runner /tmp sits on
// 258:193, where stat says 0x102c1 and fdinfo says 0x102000c1, and comparing the
// raw numbers reports every watch as somebody else's. That is the direction that
// costs a user a path which is actually free, so the value is normalised once,
// here, instead of being compared raw in the judge.
func KernelDev(statDev uint64) uint64 {
	major := ((statDev >> 8) & 0xfff) | ((statDev >> 32) &^ 0xfff)
	minor := (statDev & 0xff) | ((statDev >> 12) &^ 0xff)
	return (major << 20) | (minor & 0xfffff)
}

// classify maps one stat failure onto the sentence it deserves.
func classify(err error) PathErrorKind {
	switch {
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return PathDenied
	case errors.Is(err, syscall.ENOTDIR):
		return PathNotDir
	case errors.Is(err, syscall.ENOENT):
		return PathMissing
	}
	return PathOther
}
