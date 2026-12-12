//go:build linux

package procscan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/atop0914/watchwhy/internal/fdinfo"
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
	// Compared against the normalised value, not against the raw st_dev: the raw
	// one is a different encoding, and on a device with a real major the two
	// differ by design (see TestKernelDevNormalisesTheTwoEncodings).
	if want := KernelDev(uint64(st.Dev)); got.Dev != want {
		t.Fatalf("Stat dev = %#x, want the kernel encoding %#x of stat's %#x", got.Dev, want, st.Dev)
	}
	if got.Ino != uint64(st.Ino) {
		t.Fatalf("Stat ino = %#x, kernel says %#x", got.Ino, st.Ino)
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

// newEncodeDev is glibc's gnu_dev_makedev: the wide layout stat(2) reports.
// Written out here so the conversion below is checked against the definition
// rather than against itself.
func newEncodeDev(major, minor uint64) uint64 {
	return (minor & 0xff) | ((major & 0xfff) << 8) |
		((minor &^ 0xff) << 12) | ((major &^ 0xfff) << 32)
}

// mkDev is the kernel's own MKDEV: 12 major bits, 20 minor bits.
func mkDev(major, minor uint64) uint64 { return (major << 20) | (minor & 0xfffff) }

// TestKernelDevNormalisesTheTwoEncodings is the bug GitHub found for me. For
// every filesystem in the test container the two encodings are the same number,
// so comparing them raw looks correct; on a host whose /tmp has a large minor
// they diverge and every watch becomes somebody else's.
func TestKernelDevNormalisesTheTwoEncodings(t *testing.T) {
	cases := []struct {
		name     string
		major    uint64
		minor    uint64
		diverges bool
	}{
		// The container's overlayfs and the tmpfs: major 0, small minor, so the
		// two encodings coincide. This is the only family they coincide for.
		{"overlay", 0, 79, false},
		{"tmpfs", 0, 149, false},
		// Any device with a real major diverges, because stat keeps the major in
		// the low word and fdinfo shifts it above the minor bits.
		{"ext4-home", 8, 1, true},
		// GitHub's runner: /tmp on major 258 minor 193. stat says 0x102c1,
		// fdinfo says 0x102000c1.
		{"runner-tmp", 258, 193, true},
		// A minor just above the 8-bit boundary, where the shift starts.
		{"minor-256", 0, 256, true},
	}
	for _, tc := range cases {
		statDev := newEncodeDev(tc.major, tc.minor)
		got := KernelDev(statDev)
		want := mkDev(tc.major, tc.minor)
		if got != want {
			t.Fatalf("%s (%d:%d): stat %#x -> KernelDev %#x, want %#x", tc.name, tc.major, tc.minor, statDev, got, want)
		}
		if diverged := statDev != want; diverged != tc.diverges {
			t.Fatalf("%s: raw stat dev %#x vs fdinfo sdev %#x, expected divergence %v", tc.name, statDev, want, tc.diverges)
		}
		// The decoded pair must survive the trip: a device printed as 258:193
		// by the report is the device that was compared.
		major, minor := fdinfo.SplitDev(got)
		if uint64(major) != tc.major || uint64(minor) != tc.minor {
			t.Fatalf("%s: decoded %d:%d, want %d:%d", tc.name, major, minor, tc.major, tc.minor)
		}
	}
}

// TestStatDevMatchesTheKernelForARealWatch closes the loop with the kernel: the
// device Stat reports must be the one fdinfo prints for a watch on that same
// object. On this container both encodings agree, so this assertion alone would
// not catch the divergence — TestKernelDevNormalisesTheTwoEncodings does that —
// but it is the one that would catch a future change to the conversion.
func TestStatDevMatchesTheKernelForARealWatch(t *testing.T) {
	dir := t.TempDir()
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify_init1: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if _, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_ALL_EVENTS); err != nil {
		t.Fatalf("add_watch: %v", err)
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		t.Fatalf("fdinfo: %v", err)
	}
	inst, err := fdinfo.Parse(fd, string(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	target, err := Stat(dir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if len(inst.Watches) != 1 {
		t.Fatalf("watches = %d, want 1", len(inst.Watches))
	}
	w := inst.Watches[0]
	if w.SDev != target.Dev || w.Ino != target.Ino {
		t.Fatalf("kernel says sdev:%#x ino:%#x, Stat says dev:%#x ino:%#x", w.SDev, w.Ino, target.Dev, target.Ino)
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
