package want

import (
	"fmt"

	"github.com/atop0914/watchwhy/internal/probe"
)

// Probe is what the trial call observed, carried in the verdict so the report
// can print it beside the answer it changes. It is a record, not a second
// judgment: ApplyProbe is the only code that lets one move a verdict.
type Probe struct {
	probe.Result
	// Note is what the trial did *not* settle, phrased. It is printed only when
	// the probe's value is narrower than the verdict it sits under — a grant
	// that answers a blocked verdict, a refusal that answers nothing.
	Note string
}

// ApplyProbe folds one trial result into a verdict.
//
// The direction rule is the whole design: a probe may make the answer more
// conservative, never more optimistic.
//
//   - A grant confirms a fit and can retire the caveat it just falsified (the
//     ledger said no new instance could open, and one did). It may never turn
//     blocked into fits: `fits` also claims nobody watches this inode, and a
//     fresh instance can watch an inode that somebody else already watches —
//     measured, on this machine, as the same watch descriptor handed out twice.
//   - A refusal is only about the budget when the kernel said ENOSPC. Every
//     other errno is about permission or about the path, so it leaves the
//     verdict alone and says so.
//   - No evidence leaves the verdict alone by definition. "We could not ask" is
//     not an answer, and this is the case most likely to be rounded up into
//     one.
func ApplyProbe(v Verdict, r probe.Result) Verdict {
	p := &Probe{Result: r}
	v.Probe = p

	switch r.Outcome {
	case probe.Granted:
		switch {
		case v.State == Blocked && (v.Reason == ReasonNoWatch || v.Reason == ReasonNoInst):
			// Two measurements, both true, of two moments: the ledger said the
			// limit was spent, and the kernel granted a watch anyway. Saying
			// both is the only honest rendering — quietly preferring either one
			// produces a report that contradicts itself.
			p.Note = fmt.Sprintf("the ledger said no %s room was left and the kernel granted a watch anyway: room was released between the scan and the probe, so the totals above are a snapshot", roomWord(v.Reason))
		case v.State == Blocked:
			p.Note = "a new instance can watch an inode somebody else is already watching, so a grant says nothing about who holds this path"
		case v.State == Fits && v.Caveat != "":
			v.Caveat = ""
			p.Note = "the ledger said the instance limit was full and a new instance opened anyway: instances were released between the scan and the probe"
		case v.State == Unknown:
			p.Note = "the budget had room at this moment, which does not fill the gap the verdict above is missing"
		}
		return v

	case probe.Refused:
		if r.Reason != probe.ReasonWatchLimit {
			p.Note = fmt.Sprintf("the call was refused (%s at %s), which is not a statement about the budget: the verdict above is the ledger's, not the probe's",
				probe.ErrnoName(r.Errno), r.Call)
			return v
		}
		// ENOSPC is the kernel's own word for the watch limit, and it outranks
		// a walk that stopped early: the gap might hide a holder, but it cannot
		// make this watch fit.
		if v.State != Blocked {
			v.State, v.Reason = Blocked, ReasonProbeRefused
			if v.Gaps > 0 || v.Truncations > 0 {
				p.Note = "the kernel refused the watch, so a holder the walk never read cannot change this answer"
			}
		}
		return v

	case probe.NoEvidence:
		p.Note = fmt.Sprintf("the trial did not happen (%s at %s): the verdict above is the ledger's alone",
			probe.ErrnoName(r.Errno), r.Call)
		if r.Reason == probe.ReasonInstanceLimit {
			p.Note = "the trial did not happen (EMFILE: this uid has spent max_user_instances), so nothing was learned about the watch limit: the verdict above is the ledger's alone"
		}
		if r.Reason == probe.ReasonUnsupported {
			p.Note = "this platform has no inotify, so there was nothing to try: the verdict above is the ledger's alone"
		}
		return v
	}
	return v
}

// roomWord names which budget the ledger called spent, so the contradiction can
// be stated in the ledger's own words.
func roomWord(reason Reason) string {
	if reason == ReasonNoInst {
		return "instance"
	}
	return "watch"
}
