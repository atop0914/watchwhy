package probe

import (
	"errors"
	"strings"
	"syscall"
	"testing"
)

// fake is a kernel that fails on demand. It records the order of the calls
// because the order is the contract: an instance that is opened must be closed
// on every path, and a watch that was attached must be removed before close.
type fake struct {
	calls []string
	fd    int
	wd    int

	initErr  error
	addErr   error
	rmErr    error
	closeErr error

	path   string
	closed []int
}

func (f *fake) init1() (int, error) {
	f.calls = append(f.calls, "init")
	if f.initErr != nil {
		return -1, f.initErr
	}
	return f.fd, nil
}

func (f *fake) addWatch(fd int, path string) (int, error) {
	f.calls = append(f.calls, "add")
	f.path = path
	if f.addErr != nil {
		return -1, f.addErr
	}
	return f.wd, nil
}

func (f *fake) rmWatch(fd int, wd uint32) error {
	f.calls = append(f.calls, "rm")
	return f.rmErr
}

func (f *fake) closeFD(fd int) error {
	f.calls = append(f.calls, "close")
	f.closed = append(f.closed, fd)
	return f.closeErr
}

func sequence(f *fake) string { return strings.Join(f.calls, ",") }

func TestGrantedAttachesThenReleasesInThatOrder(t *testing.T) {
	f := &fake{fd: 7, wd: 3}
	got := once(f, "/some/path")
	if got.Outcome != Granted {
		t.Fatalf("outcome = %q, want %q (errno %v)", got.Outcome, Granted, got.Errno)
	}
	if got.Errno != 0 {
		t.Fatalf("a granted trial carries errno %v; there was no call to fail", got.Errno)
	}
	if seq := sequence(f); seq != "init,add,rm,close" {
		t.Fatalf("calls = %q, want init,add,rm,close: a grant claims the watch was released and the instance closed", seq)
	}
	if f.path != "/some/path" {
		t.Fatalf("probed %q, want the path it was given", f.path)
	}
	if len(f.closed) != 1 || f.closed[0] != 7 {
		t.Fatalf("closed %v, want exactly the instance it opened (7)", f.closed)
	}
}

// TestInitFailureNeverReachesTheWatch is the reverse assertion the three-valued
// answer depends on: without an instance there was no watch call, so the trial
// may not claim anything about the watch limit.
func TestInitFailureNeverReachesTheWatch(t *testing.T) {
	f := &fake{fd: 7, wd: 3, initErr: syscall.EMFILE}
	got := once(f, "/some/path")
	if got.Outcome != NoEvidence {
		t.Fatalf("outcome = %q, want %q: no instance means no trial", got.Outcome, NoEvidence)
	}
	if got.Call != CallInit {
		t.Fatalf("call = %q, want %q: the refusal came from init", got.Call, CallInit)
	}
	if got.Reason != ReasonInstanceLimit {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonInstanceLimit)
	}
	if seq := sequence(f); seq != "init" {
		t.Fatalf("calls = %q, want only init: add_watch was never attempted, so nothing may be said about the watch limit", seq)
	}
}

// TestRefusedWatchClosesTheInstanceItOpened: a refusal that leaked a descriptor
// would spend the budget it was asked about, and a leak is invisible in the
// answer — only the call sequence shows it.
func TestRefusedWatchClosesTheInstanceItOpened(t *testing.T) {
	f := &fake{fd: 7, wd: 3, addErr: syscall.ENOSPC}
	got := once(f, "/some/path")
	if got.Outcome != Refused || got.Reason != ReasonWatchLimit || got.Call != CallAdd {
		t.Fatalf("got %+v, want refused/watch-limit at add_watch", got)
	}
	if seq := sequence(f); seq != "init,add,close" {
		t.Fatalf("calls = %q, want init,add,close: nothing was attached, so there is nothing to remove, and the instance must still be closed", seq)
	}
}

// TestRefusalsAreReadByTheCallThatProducedThem: the same errno means different
// things at the two call sites, so every refusal has to carry its call.
func TestRefusalsAreReadByTheCallThatProducedThem(t *testing.T) {
	cases := []struct {
		errno syscall.Errno
		want  Reason
	}{
		{syscall.ENOSPC, ReasonWatchLimit},
		{syscall.EACCES, ReasonPermission},
		{syscall.EPERM, ReasonPermission},
		{syscall.ENOENT, ReasonPathGone},
		{syscall.ENOTDIR, ReasonNotDir},
		{syscall.EIO, ReasonOther},
	}
	seen := map[Reason]bool{}
	for _, tc := range cases {
		f := &fake{fd: 7, wd: 3, addErr: tc.errno}
		got := once(f, "/some/path")
		if got.Outcome != Refused {
			t.Fatalf("%v: outcome = %q at add_watch, want %q", tc.errno, got.Outcome, Refused)
		}
		if got.Reason != tc.want {
			t.Fatalf("%v: reason = %q, want %q", tc.errno, got.Reason, tc.want)
		}
		if got.Call != CallAdd {
			t.Fatalf("%v: call = %q, want %q", tc.errno, got.Call, CallAdd)
		}
		if got.Errno != tc.errno {
			t.Fatalf("errno = %v, want the one the kernel gave (%v)", got.Errno, tc.errno)
		}
		if name := ErrnoName(got.Errno); strings.HasPrefix(name, "errno ") {
			t.Fatalf("%v is classified but prints as %q: a refusal the report cannot name is a refusal the reader cannot look up", tc.errno, name)
		}
		seen[tc.want] = true
	}
	// Six errnos, five distinct sentences: EACCES and EPERM are the same
	// situation (permission), and the rest are not merged.
	if len(seen) != 5 {
		t.Fatalf("%d distinct reasons from %d errnos, want 5 (permission is one, others are not)", len(seen), len(cases))
	}
}

// TestSystemFDFailureIsNotTheInstanceLimit is the reverse of a merge that looks
// harmless: both come from init and both mean "cannot open", but only one of
// them is about a file the reader can edit.
func TestSystemFDFailureIsNotTheInstanceLimit(t *testing.T) {
	f := &fake{initErr: syscall.ENFILE}
	got := once(f, "/some/path")
	if got.Reason == ReasonInstanceLimit {
		t.Fatalf("ENFILE was reported as the inotify instance limit; that would send the reader to max_user_instances for a full file table")
	}
	if got.Reason != ReasonSystemFD {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonSystemFD)
	}
}

// TestAFailedRemoveStillCountsAsGrantedAndCloses: rm's error is ignored on
// purpose, because close releases every watch of the descriptor. The assertion
// is that close still ran — the outcome is not permitted to depend on rm.
func TestAFailedRemoveStillCountsAsGrantedAndCloses(t *testing.T) {
	f := &fake{fd: 7, wd: 3, rmErr: syscall.EIO}
	got := once(f, "/some/path")
	if got.Outcome != Granted {
		t.Fatalf("outcome = %q, want %q: the watch was attached, and close releases it", got.Outcome, Granted)
	}
	if seq := sequence(f); seq != "init,add,rm,close" {
		t.Fatalf("calls = %q, want close to run after a failed rm", seq)
	}
}

// TestNoInotifyIsItsOwnReason: without a kernel interface the trial must not
// look like a refused call, because there is no errno to report and nothing was
// asked.
func TestNoInotifyIsItsOwnReason(t *testing.T) {
	f := &fake{initErr: ErrUnsupported}
	got := once(f, "/some/path")
	if got.Outcome != NoEvidence {
		t.Fatalf("outcome = %q, want %q", got.Outcome, NoEvidence)
	}
	if got.Reason != ReasonUnsupported {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonUnsupported)
	}
	if got.Errno != 0 {
		t.Fatalf("errno = %v, want 0: no call was ever made", got.Errno)
	}
}

// TestInitErrorsAreClassifiedApart guards the three init outcomes: the UID's
// instance limit, the machine's file table, and a platform with no inotify.
func TestInitErrorsAreClassifiedApart(t *testing.T) {
	cases := []struct {
		err   error
		want  Reason
		calls string
	}{
		{syscall.EMFILE, ReasonInstanceLimit, "init"},
		{syscall.ENFILE, ReasonSystemFD, "init"},
		{syscall.ENOSYS, ReasonUnsupported, "init"},
		{errors.New("something else"), ReasonOther, "init"},
	}
	for _, tc := range cases {
		f := &fake{initErr: tc.err}
		got := once(f, "/some/path")
		if got.Reason != tc.want {
			t.Fatalf("%v: reason = %q, want %q", tc.err, got.Reason, tc.want)
		}
		if seq := sequence(f); seq != tc.calls {
			t.Fatalf("%v: calls = %q, want %q", tc.err, seq, tc.calls)
		}
	}
}
