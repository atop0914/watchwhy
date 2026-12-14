// Package probe answers one question by asking the kernel instead of reading a
// table: can this process attach an inotify watch to this path right now?
//
// The answer has three shapes and no fourth. Granted means a real
// inotify_init1 and a real inotify_add_watch both succeeded and both were
// undone. Refused means the add_watch call was made and the kernel said no —
// and which errno it said decides whether that is a statement about the budget
// at all: ENOSPC is, a permission error is not. NoEvidence means the trial never
// happened, usually because no instance could be opened, and an instance we
// could not open proves nothing about the watch limit.
//
// Nothing here reads events. The surface the trial is allowed to touch is four
// calls — init, add, rm, close — so a probe cannot quietly become a watcher.
package probe

import (
	"errors"
	"strconv"
	"syscall"
)

// ErrUnsupported is what the trial call returns where inotify does not exist.
// It is not an errno: on a platform with no inotify there is no answer to give,
// and a zero errno would be read as "the call failed for no reason".
var ErrUnsupported = errors.New("inotify is a Linux interface; this platform has none")

// Outcome is what the trial call did. The third value is not a softer version
// of the second: "refused" is the kernel saying no to a real call, "no evidence"
// is us never getting to make it.
type Outcome string

// The three outcomes.
const (
	Granted    Outcome = "granted"
	Refused    Outcome = "refused"
	NoEvidence Outcome = "no-evidence"
)

// Call names the syscall a refusal came from. The same errno means different
// things at the two call sites — EMFILE at init is the instance limit, and
// add_watch has no EMFILE at all — so the answer always carries both.
type Call string

// The two call sites.
const (
	CallInit Call = "inotify_init1"
	CallAdd  Call = "inotify_add_watch"
)

// Reason is the classification of a non-granted trial, one per situation that
// needs its own sentence. Two of them are about the budget (watch limit,
// instance limit), one is about who we are (permission), two are about the path
// (gone, not a directory), and the rest exist so that nothing falls through to
// a cheerful default.
type Reason string

// The reasons, and what each one is allowed to say.
const (
	// ENOSPC from add_watch: the watch limit is spent. This is the only reason
	// that licenses "a watch does not fit at this moment".
	ReasonWatchLimit Reason = "watch-limit"
	// EMFILE from init: the UID has spent max_user_instances.
	ReasonInstanceLimit Reason = "instance-limit"
	// ENFILE from init: the machine's file table is full. Not an inotify
	// limit, and blaming the UID's instances for it would send the reader to
	// the wrong file.
	ReasonSystemFD Reason = "system-fd-exhausted"
	// EACCES/EPERM from add_watch: we were not allowed to ask. Silence about
	// the budget, never evidence that somebody is in the way.
	ReasonPermission Reason = "permission"
	// ENOENT: the path was resolved and then vanished. The question is stale.
	ReasonPathGone Reason = "path-gone"
	// ENOTDIR: a path component is not a directory.
	ReasonNotDir Reason = "not-a-directory"
	// Anything else: named by its errno, concluded about nothing.
	ReasonOther Reason = "other"
	// No inotify at all on this platform.
	ReasonUnsupported Reason = "unsupported-platform"
)

// Result is one trial: what happened, where, and with which errno.
//
// Errno is zero exactly when the outcome is Granted — there was no call to
// fail. A zero anywhere else would be the "unmeasured printed as zero" mistake
// this project exists to prevent, so it is never constructed that way.
type Result struct {
	Outcome Outcome
	Call    Call
	Errno   syscall.Errno
	Reason  Reason
}

// ops is the whole surface a trial may touch: open an instance, attach one
// watch, remove it, close the instance. There is deliberately no read method.
type ops interface {
	init1() (int, error)
	addWatch(fd int, path string) (int, error)
	rmWatch(fd int, wd uint32) error
	closeFD(fd int) error
}

// Once opens its own instance, attaches one watch to path, removes the watch
// and closes the instance.
//
// The order is the contract. A granted result claims the watch was released and
// the descriptor closed; a refused result claims nothing was left behind, which
// is why the instance is closed on the refusal path too — a probe that leaked a
// descriptor would be spending the very budget it was asked about.
func Once(path string) Result { return once(real{}, path) }

func once(o ops, path string) Result {
	fd, err := o.init1()
	if err != nil {
		// Only ErrUnsupported is a statement about the platform; any other
		// error without an errno is a plain failure and must not borrow that
		// sentence.
		if errors.Is(err, ErrUnsupported) {
			return Result{Outcome: NoEvidence, Call: CallInit, Reason: ReasonUnsupported}
		}
		e := errnoOf(err)
		return Result{Outcome: NoEvidence, Call: CallInit, Errno: e, Reason: classifyInit(e)}
	}
	wd, err := o.addWatch(fd, path)
	if err != nil {
		_ = o.closeFD(fd)
		e := errnoOf(err)
		return Result{Outcome: Refused, Call: CallAdd, Errno: e, Reason: classifyAdd(e)}
	}
	// A failed rm cannot change the answer, because close(2) releases every
	// watch of the descriptor anyway. It still runs first so that a bug which
	// only shows up on rm is not masked, and the tests assert both the call
	// order and the descriptor count afterwards — that assertion, not this
	// error value, is what makes "nothing was left behind" checkable.
	_ = o.rmWatch(fd, uint32(wd))
	_ = o.closeFD(fd)
	return Result{Outcome: Granted}
}

// errnoOf pulls the errno out of a syscall error, or returns 0 for an error
// that is not one (the unsupported-platform refusal).
func errnoOf(err error) syscall.Errno {
	var e syscall.Errno
	if errors.As(err, &e) {
		return e
	}
	return 0
}

// classifyInit reads an init failure. EMFILE and ENFILE are separate sentences:
// one is this UID's instance budget, the other is the machine's file table, and
// a report that merged them would point at max_user_instances for a problem it
// has nothing to do with.
func classifyInit(e syscall.Errno) Reason {
	switch e {
	case syscall.EMFILE:
		return ReasonInstanceLimit
	case syscall.ENFILE:
		return ReasonSystemFD
	case syscall.ENOSYS:
		// The syscall itself is missing: an old kernel, which is the same
		// answer as a platform without inotify.
		return ReasonUnsupported
	}
	return ReasonOther
}

// classifyAdd reads an add_watch failure. Only ENOSPC is about the watch limit;
// the rest are about permission or about the path, and none of them may be
// rendered as "somebody is holding the budget".
func classifyAdd(e syscall.Errno) Reason {
	switch e {
	case syscall.ENOSPC:
		return ReasonWatchLimit
	case syscall.EACCES, syscall.EPERM:
		return ReasonPermission
	case syscall.ENOENT:
		return ReasonPathGone
	case syscall.ENOTDIR:
		return ReasonNotDir
	}
	return ReasonOther
}

// ErrnoName spells the errno the way the man pages do. The classified set must
// all be spelled here — a test walks the classification tables and fails on any
// errno that would print as a bare number, so a new reason cannot arrive
// without its name.
func ErrnoName(e syscall.Errno) string {
	switch e {
	case syscall.ENOSPC:
		return "ENOSPC"
	case syscall.EMFILE:
		return "EMFILE"
	case syscall.ENFILE:
		return "ENFILE"
	case syscall.EACCES:
		return "EACCES"
	case syscall.EPERM:
		return "EPERM"
	case syscall.ENOENT:
		return "ENOENT"
	case syscall.ENOTDIR:
		return "ENOTDIR"
	case syscall.EIO:
		return "EIO"
	}
	return "errno " + strconv.Itoa(int(e))
}
