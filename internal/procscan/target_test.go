//go:build linux

package procscan

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestStatReturnsTheSameNumbersAsStat is the whole point of the type: the two
// values must come from the object, not from a guess, and must be the raw ones
// the kernel prints in fdinfo.
func TestStatReturnsTheSameNumbersAsStat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a-file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	st := info.Sys().(*syscall.Stat_t)

	for _, p := range []string{path, dir} {
		target, err := Stat(p)
		if err != nil {
			t.Fatalf("Stat(%s): %v", p, err)
		}
		if target.Path != p {
			t.Fatalf("Path = %q, want %q", target.Path, p)
		}
	}
	got, err := Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got.Ino != uint64(st.Ino) || got.Dev != uint64(st.Dev) {
		t.Fatalf("Stat = ino:%x dev:%x, kernel says ino:%x dev:%x", got.Ino, got.Dev, st.Ino, st.Dev)
	}
	// Reverse: a different file in the same directory shares the device but not
	// the inode. If the two were conflated, every sibling would look watched.
	other := filepath.Join(dir, "b-file")
	if err := os.WriteFile(other, []byte("y"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	second, err := Stat(other)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if second.Dev != got.Dev {
		t.Fatalf("two files in one directory report different devices (%x vs %x)", second.Dev, got.Dev)
	}
	if second.Ino == got.Ino {
		t.Fatalf("two different files report the same inode (%d)", got.Ino)
	}
}

// TestStatFollowsSymlinks: inotify_add_watch resolves the link, so the answer
// has to be about the object at the end of it. Reporting the link's own inode
// would make every symlink look unwatched while the target is watched.
func TestStatFollowsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	direct, err := Stat(target)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	viaLink, err := Stat(link)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if viaLink.Ino != direct.Ino || viaLink.Dev != direct.Dev {
		t.Fatalf("the link resolved to ino:%x dev:%x, the target is ino:%x dev:%x",
			viaLink.Ino, viaLink.Dev, direct.Ino, direct.Dev)
	}
	if viaLink.Path != link {
		t.Fatalf("Path = %q, want the path that was asked about", viaLink.Path)
	}
}

// TestClassifyKeepsDeniedApartFromMissing. EACCES cannot be produced here: the
// suite runs as root in the container, and root is not denied by permission
// bits. The mapping is still worth pinning, because folding it into "missing"
// would tell the reader a path does not exist when it exists and is merely
// closed to them.
func TestClassifyKeepsDeniedApartFromMissing(t *testing.T) {
	cases := []struct {
		err  error
		want PathErrorKind
	}{
		{&os.PathError{Op: "stat", Path: "x", Err: syscall.EACCES}, PathDenied},
		{&os.PathError{Op: "stat", Path: "x", Err: syscall.EPERM}, PathDenied},
		{&os.PathError{Op: "stat", Path: "x", Err: syscall.ENOENT}, PathMissing},
		{&os.PathError{Op: "stat", Path: "x", Err: syscall.ENOTDIR}, PathNotDir},
		{errors.New("something else entirely"), PathOther},
	}
	for _, tc := range cases {
		if got := classify(tc.err); got != tc.want {
			t.Fatalf("classify(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// TestStatClassifiesAMissingPathAndANonDirectory.
func TestStatClassifiesAMissingPathAndANonDirectory(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		path string
		want PathErrorKind
	}{
		{"missing", filepath.Join(dir, "nope"), PathMissing},
		{"not-a-directory", filepath.Join(dir, "file", "child"), PathNotDir},
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	for _, tc := range cases {
		_, err := Stat(tc.path)
		if err == nil {
			t.Fatalf("%s: Stat succeeded, want an error", tc.name)
		}
		var pe *PathError
		if !errors.As(err, &pe) {
			t.Fatalf("%s: error %v is not a *PathError", tc.name, err)
		}
		if pe.Kind != tc.want {
			t.Fatalf("%s: kind %q, want %q (%v)", tc.name, pe.Kind, tc.want, err)
		}
		if pe.Path != tc.path {
			t.Fatalf("%s: Path = %q", tc.name, pe.Path)
		}
		// The kernel's own words stay reachable: the class chooses the
		// sentence, the wrapped error is what the reader debugs with.
		if pe.Unwrap() == nil {
			t.Fatalf("%s: the underlying error was dropped", tc.name)
		}
	}
}
