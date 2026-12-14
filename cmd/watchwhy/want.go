package main

import (
	"fmt"

	"github.com/atop0914/watchwhy/internal/probe"
	"github.com/atop0914/watchwhy/internal/want"
)

// renderWant prints the answer to -want. It is a section of the same report as
// the ledger, not a separate output: the verdict is only checkable against the
// numbers above it, and a reader who has to run the tool twice to see both will
// be comparing two different moments in time.
func renderWant(p *printer, v want.Verdict) {
	major, minor := v.Target.Device()
	p.printf("\nwant\n")
	p.printf("  path\t%s\n", v.Target.Path)
	p.printf("  device/inode\t%d:%d / %d\n", major, minor, v.Target.Ino)
	p.printf("  verdict\t%s\n", verdictSentence(v))

	switch v.Reason {
	case want.ReasonLimits:
		for _, line := range v.Unreadable {
			p.printf("    %s\n", line)
		}
	}

	if len(v.Hits) > 0 {
		p.printf("\n  pid\tfd\twd\tmask\tcommand\n")
		for _, h := range v.Hits {
			p.printf("  %d\t%d\t%d\t%#x\t%s\n", h.PID, h.FD, h.WD, h.Mask, h.Comm)
		}
	}
	// The trial goes after the hits and before the caveat: it is a measurement
	// about the verdict above it, and the last thing a reader sees should be the
	// narrowest claim in the section.
	renderProbe(p, v)
	if v.Caveat != "" {
		p.printf("\nnote\n  %s\n", v.Caveat)
	}
}

// verdictSentence states the answer in one line, and the three states never
// share a phrasing: "fits" and "unknown" are opposite claims, and a report where
// they differ by one word is a report that gets misread.
func verdictSentence(v want.Verdict) string {
	switch v.State {
	case want.Fits:
		return fmt.Sprintf("fits — uid %d does not watch this inode, and %d of %d watch(es) are left",
			v.UID, v.WatchLeft, v.WatchLimit)
	case want.Blocked:
		switch v.Reason {
		case want.ReasonWatched:
			return fmt.Sprintf("blocked — %d watch(es) of uid %d already point at this inode",
				len(v.Hits), v.UID)
		case want.ReasonNoWatch:
			if left := v.WatchLeft; left < 0 {
				return fmt.Sprintf("blocked — the watch limit for uid %d is exceeded (over by %d) and nobody watches this inode yet",
					v.UID, -left)
			}
			return fmt.Sprintf("blocked — the watch limit for uid %d is spent (%d of %d in use) and nobody watches this inode yet",
				v.UID, v.WatchLimit-v.WatchLeft, v.WatchLimit)
		case want.ReasonNoInst:
			return fmt.Sprintf("blocked — uid %d holds no inotify instance and the instance limit is full (%d of %d), so there is nothing to attach a watch to",
				v.UID, v.InstLimit-v.InstLeft, v.InstLimit)
		case want.ReasonProbeRefused:
			// A refusal is not the ledger's claim: the two are printed with
			// their own words because the reader fixes them differently — one
			// by freeing watches, the other by looking at who took the room
			// between the scan and the trial.
			return fmt.Sprintf("blocked — a real inotify_add_watch on this path was refused (%s): the watch limit is spent at this moment%s",
				probe.ErrnoName(v.Probe.Errno), probeLedgerGap(v))
		}
		return "blocked"
	case want.Unknown:
		switch v.Reason {
		case want.ReasonGaps:
			return fmt.Sprintf("unknown — %d process(es) of uid %d could not be read, and a watch we did not see could be this path",
				v.Gaps, v.UID)
		case want.ReasonStopped:
			return "unknown — the walk stopped at a budget, so the set of holders is a lower bound"
		case want.ReasonLimits:
			return "unknown — not every limit this answer depends on could be read"
		}
		return "unknown"
	}
	return string(v.State)
}

// probeLedgerGap is the half-sentence that keeps a refusal from looking like an
// agreement with the ledger. When the account above still shows room, the
// refusal is contradicting it, and the reader has to be told that the room went
// somewhere between the scan and the trial — otherwise the two numbers look
// like the same claim said twice.
func probeLedgerGap(v want.Verdict) string {
	if !v.WatchKnown || v.WatchLeft <= 0 {
		return ""
	}
	return fmt.Sprintf(", while the account above still shows %d left", v.WatchLeft)
}

// wantExit turns a verdict into an exit code. The codes stay the same words as
// the rest of the tool: 0 whole answer, 1 a definite no, 3 no answer. A blocked
// verdict can coexist with a ledger that has gaps — the answer to "does this
// path fit" is still definite, because a hit was measured — and the report says
// so in both places rather than pretending one of them is not there.
func wantExit(v want.Verdict) int {
	switch v.State {
	case want.Fits:
		return exitOK
	case want.Blocked:
		return exitNo
	default:
		return exitIncomplete
	}
}
