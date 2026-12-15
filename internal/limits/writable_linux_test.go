//go:build linux

package limits

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestClassifyWriteKeepsRefusalApartFromUnknown pins the errno mapping: EROFS
// and permission refusals mean the file refuses writes (read-only here), while
// a missing file or I/O error says nothing about writability and must stay
// unknown rather than borrowing the confident read-only sentence.
func TestClassifyWriteKeepsRefusalApartFromUnknown(t *testing.T) {
	if got := classifyWrite("/x", nil); got.State != Writable {
		t.Fatalf("successful open classified %q, want %q", got.State, Writable)
	}
	for _, err := range []error{
		&os.PathError{Op: "open", Path: "/ro/max_user_watches", Err: syscall.EROFS},
		&os.PathError{Op: "open", Path: "/x", Err: syscall.EACCES},
		&os.PathError{Op: "open", Path: "/x", Err: syscall.EPERM},
	} {
		got := classifyWrite("/x", err)
		if got.State != ReadOnly {
			t.Fatalf("%v classified %q, want %q", err, got.State, ReadOnly)
		}
		if got.Problem != "" {
			t.Fatalf("a measured read-only carries a problem %q", got.Problem)
		}
	}
	cases := []struct {
		err      error
		wantPath string
	}{
		{&os.PathError{Op: "open", Path: "/missing/max_user_watches", Err: syscall.ENOENT}, "/missing/max_user_watches"},
		{&os.PathError{Op: "open", Path: "/bad/max_user_watches", Err: syscall.EIO}, "/bad/max_user_watches"},
		{errors.New("boom"), "/x"},
	}
	for _, tc := range cases {
		got := classifyWrite("/x", tc.err)
		if got.State != WriteUnknown {
			t.Fatalf("%v classified %q, want %q", tc.err, got.State, WriteUnknown)
		}
		if !strings.Contains(got.Problem, tc.wantPath) {
			t.Fatalf("problem %q does not name the path %q", got.Problem, tc.wantPath)
		}
	}
}

// TestProbeWriteOpensWithoutChangingTheFile: the probe must not write. The
// file's bytes are compared before and after, so an implementation that
// "probed" by writing a value would fail even though opening succeeded.
func TestProbeWriteOpensWithoutChangingTheFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, string(MaxUserWatches))
	const body = "1048576\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	got := ProbeWrite(path)
	if got.State != Writable {
		t.Fatalf("probe on a writable fixture = %+v, want %q", got, Writable)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(after) != body {
		t.Fatalf("probe changed the file: %q -> %q", body, after)
	}

	// Reverse: a missing file is unknown, not read-only. Claiming the mount
	// is read-only for a file that does not exist sends the reader to mount.
	missing := filepath.Join(dir, "no-such-limit")
	got = ProbeWrite(missing)
	if got.State != WriteUnknown {
		t.Fatalf("missing file = %+v, want %q", got, WriteUnknown)
	}
	if !strings.Contains(got.Problem, missing) {
		t.Fatalf("unknown problem %q does not name the missing path", got.Problem)
	}
}
