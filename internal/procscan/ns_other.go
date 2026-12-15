//go:build !linux

package procscan

import "fmt"

// NSInode refuses where there are no namespace files to stat. Returning a zero
// inode would make two failed reads compare equal and claim that this process
// shares a mount namespace with pid 1 — a "same" nobody observed.
func NSInode(path string) (uint64, error) {
	return 0, fmt.Errorf("%s: %w", path, ErrUnsupported)
}
