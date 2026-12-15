//go:build linux

package procscan

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestNSInodeFollowsTheLinkToTheNamespaceObject: /proc/<pid>/ns/mnt is a
// symlink whose target text is a printed name, not an identity. The inode has
// to come from stat(2) following the link, and a failed read has to return an
// error rather than a zero that would compare equal to another zero.
func TestNSInodeFollowsTheLinkToTheNamespaceObject(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "mnt-object")
	if err := os.WriteFile(realFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	link := filepath.Join(dir, "mnt")
	if err := os.Symlink(realFile, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	info, err := os.Stat(realFile)
	if err != nil {
		t.Fatalf("stat fixture: %v", err)
	}
	want := uint64(info.Sys().(*syscall.Stat_t).Ino)

	got, err := NSInode(link)
	if err != nil {
		t.Fatalf("NSInode(link): %v", err)
	}
	if got != want {
		t.Fatalf("NSInode(link) = %d, want the followed object's inode %d", got, want)
	}
	direct, err := NSInode(realFile)
	if err != nil || direct != got {
		t.Fatalf("NSInode(real) = %d (err %v), want same object %d", direct, err, got)
	}
	// Reverse: a second namespace object is a different inode.
	second := filepath.Join(dir, "mnt-object-2")
	if err := os.WriteFile(second, []byte("y"), 0o600); err != nil {
		t.Fatalf("write second: %v", err)
	}
	other, err := NSInode(second)
	if err != nil {
		t.Fatalf("NSInode(second): %v", err)
	}
	if other == got {
		t.Fatalf("two distinct files reported the same inode %d", got)
	}
	// Unreadable is an error, never a zero inode.
	if ino, err := NSInode(filepath.Join(dir, "missing")); err == nil {
		t.Fatalf("missing path returned inode %d and no error", ino)
	}
}

func TestReadUIDMapReturnsTheKernelsText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uid_map")
	const body = "         0          0 4294967295\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	got, err := ReadUIDMap(path)
	if err != nil {
		t.Fatalf("ReadUIDMap: %v", err)
	}
	if got != body {
		t.Fatalf("ReadUIDMap returned %q, want the exact bytes %q", got, body)
	}
	if _, err := ReadUIDMap(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing uid_map returned no error")
	}
}
