package main

import (
	"fmt"
	"os"

	"github.com/atop0914/watchwhy/internal/probe"
	"github.com/atop0914/watchwhy/internal/want"
)

// renderProbe prints the one trial that was made, and what it is worth.
//
// It is a section of the same report as the verdict, not a separate answer: the
// trial is only checkable next to the ledger it either confirmed or contradicted,
// and a reader who had to run the tool twice would be comparing two moments of a
// machine that changes between them.
func renderProbe(p *printer, v want.Verdict) {
	pb := v.Probe
	if pb == nil {
		return
	}
	p.printf("\nprobe\n")
	// The probe measures this process's credentials, and the command refuses to
	// run one for any other UID; printing whose it was is what makes that
	// refusal checkable from the report alone.
	p.printf("  as uid\t%d (this process)\n", v.UID)
	p.printf("  call\tinotify_init1 + inotify_add_watch(IN_ALL_EVENTS) + inotify_rm_watch + close\n")
	switch pb.Outcome {
	case probe.Granted:
		p.printf("  result\tgranted\n")
		p.printf("  meaning\ta watch was attached to this path and released again, so this process could add one at this moment\n")
	case probe.Refused:
		p.printf("  result\trefused — %s from %s\n", probe.ErrnoName(pb.Errno), pb.Call)
		p.printf("  meaning\t%s\n", refusalMeaning(pb.Reason))
	default:
		p.printf("  result\tno evidence — %s from %s\n", probe.ErrnoName(pb.Errno), pb.Call)
		p.printf("  meaning\t%s\n", noEvidenceMeaning(pb.Reason))
	}
	if pb.Note != "" {
		p.printf("  note\t%s\n", pb.Note)
	}
	// The trial opens a descriptor of its own. It runs after the scan, so it is
	// not in the totals above; saying so is cheaper than a reader wondering
	// whether "instances in use" already includes it.
	p.printf("  ledger\tunchanged: the trial ran after the scan, so its own descriptor is not part of the numbers above\n")
}

// refusalMeaning says what a refusal is about. Only ENOSPC is about the watch
// limit; the rest are about permission or about the path, and each gets its own
// sentence because each sends the reader somewhere different.
func refusalMeaning(r probe.Reason) string {
	switch r {
	case probe.ReasonWatchLimit:
		return "the watch limit is spent at this moment: the kernel refused this exact call, which is the one thing a table cannot tell you"
	case probe.ReasonPermission:
		return "permission: the call was refused before the budget was consulted, so this is not evidence that anybody is holding the limit"
	case probe.ReasonPathGone:
		return "the path was gone by the time the call was made, so the question above is about an inode that no longer has that name"
	case probe.ReasonNotDir:
		return "a component of the path is not a directory, so the call never reached an inode to watch"
	}
	return "the call failed, and this errno says nothing about the budget"
}

// noEvidenceMeaning says what was never asked. "No instance" is the case that
// must not be read as a refusal: an instance we could not open proves nothing
// about the watch limit.
func noEvidenceMeaning(r probe.Reason) string {
	switch r {
	case probe.ReasonInstanceLimit:
		return "no instance could be opened because this uid has spent max_user_instances, so the watch limit was never asked"
	case probe.ReasonSystemFD:
		return "the machine's file table is full, which is not this uid's inotify budget and cannot be fixed in max_user_instances"
	case probe.ReasonUnsupported:
		return "this platform has no inotify, so there was nothing to try"
	}
	return "the instance could not be opened, so the watch limit was never asked"
}

// probeAsUID is the sentence for the command that asks about somebody else's
// UID. The trial runs under this process's own credentials, so its answer would
// be about the wrong account — the exact mistake the rest of the tool is built
// to avoid, arriving through a flag.
func probeAsUID(uid int) string {
	return fmt.Sprintf("watchwhy: -probe makes one real inotify_add_watch under this process's own credentials (real uid %d), so it cannot answer for uid %d; drop -probe or ask about uid %d\n",
		os.Getuid(), uid, os.Getuid())
}

// probeBatch is the sentence for asking -probe about more than one UID. One
// trial runs under this process's credentials and is a measurement for this
// UID alone, so a list cannot be answered by it and is refused before any
// table is read.
func probeBatch(self int) string {
	return fmt.Sprintf("watchwhy: -probe makes one real inotify_add_watch under this process's own credentials (real uid %d), so it can only answer for one uid; ask about one uid at a time\n", self)
}
