//go:build linux

package probe

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// ownDescriptors counts this process's descriptors and, among them, the inotify
// instances. Counting is the only way to see a leak: an instance that was never
// closed changes nothing in the answer, and neither does one that was closed
// but never removed.
func ownDescriptors(t *testing.T) (fds, instances int) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("read /proc/self/fd: %v", err)
	}
	for _, e := range entries {
		fds++
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err != nil {
			continue // closed while we were listing
		}
		if target == "anon_inode:inotify" {
			instances++
		}
	}
	return fds, instances
}

func TestOnceOnARealFileIsGrantedAndLeavesNothingBehind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watched")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fdsBefore, instBefore := ownDescriptors(t)
	if instBefore != 0 {
		t.Fatalf("this process already holds %d inotify instance(s); the count below would not be about this trial", instBefore)
	}

	got := Once(path)
	if got.Outcome != Granted {
		t.Fatalf("outcome = %q (%s at %s), want granted on a readable file", got.Outcome, ErrnoName(got.Errno), got.Call)
	}

	// Both halves of "released": the descriptor count is back, and no instance
	// is left. Equality, not "did not grow" — a probe that closed two and left
	// one open would pass the weaker test.
	fdsAfter, instAfter := ownDescriptors(t)
	if instAfter != instBefore {
		t.Fatalf("this process held %d inotify instance(s) before and %d after: the trial left one behind", instBefore, instAfter)
	}
	if fdsAfter != fdsBefore {
		t.Fatalf("descriptor count %d before and %d after: the trial leaked a descriptor", fdsBefore, fdsAfter)
	}
}

// TestOnceOnAMissingPathIsRefusedByTheKernel is a real call with a real errno:
// the classification is not allowed to be a story told by a fake.
func TestOnceOnAMissingPathIsRefusedByTheKernel(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "not-here")
	fdsBefore, _ := ownDescriptors(t)

	got := Once(missing)
	if got.Outcome != Refused {
		t.Fatalf("outcome = %q, want refused: the kernel does refuse a watch on a missing path", got.Outcome)
	}
	if got.Reason != ReasonPathGone {
		t.Fatalf("reason = %q (errno %v), want %q", got.Reason, got.Errno, ReasonPathGone)
	}
	if got.Call != CallAdd {
		t.Fatalf("call = %q, want %q", got.Call, CallAdd)
	}
	// The refusal path opens an instance too, so it can leak one just as easily.
	if fdsAfter, instAfter := ownDescriptors(t); fdsAfter != fdsBefore || instAfter != 0 {
		t.Fatalf("after a refusal: %d descriptors (was %d) and %d instance(s), want the same count and none", fdsAfter, fdsBefore, instAfter)
	}
}

func TestOnceUnderAFileIsRefusedAsNotADirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := Once(filepath.Join(file, "child"))
	if got.Outcome != Refused || got.Reason != ReasonNotDir {
		t.Fatalf("got %+v (%s), want refused/not-a-directory: a path component that is a file is not a missing path", got, ErrnoName(got.Errno))
	}
	// A distinct sentence from path-gone, and the errno has to agree with it.
	if got.Errno != syscall.ENOTDIR {
		t.Fatalf("errno = %v, want ENOTDIR", got.Errno)
	}
}
