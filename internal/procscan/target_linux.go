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
	// that the numbers travel as the kernel's own unsigned values, never as a
	// decoded pair.
	return Target{Path: path, Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, nil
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
