//go:build linux

package procscan

import (
	"fmt"
	"os"
	"syscall"
)

// NSInode returns the inode number of the namespace file at path.
//
// The entries under /proc/<pid>/ns are symlinks whose targets read like
// "mnt:[4026532221]". That text is a printed name, so comparing it string-wise
// only looks right; the identity is the inode of the namespace object the link
// points at. stat(2) follows the link and returns that inode. A zero inode
// cannot name a namespace, so it is refused instead of being compared equal to
// another zero.
func NSInode(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("%s: stat returned no Stat_t", path)
	}
	ino := uint64(st.Ino)
	if ino == 0 {
		return 0, fmt.Errorf("%s: stat reported inode 0, which names no namespace", path)
	}
	return ino, nil
}
