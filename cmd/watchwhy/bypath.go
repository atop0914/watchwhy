package main

import (
	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/repeat"
)

// renderByPath prints the transposed view: one block per watched inode with
// the three counts a reader actually asks for — how many watch rows, how many
// inotify descriptors, how many processes — and the holders behind them.
//
// The counts come from rep, which was built from the whole scan. -min-watches
// filters the ledger table above and must never reach this section: a group
// hidden because its holders are small is still a group.
func renderByPath(p *printer, rep repeat.Report, uid int, complete bool, walk procscan.Walk) {
	p.printf("\nby path\n")
	if len(rep.Groups) == 0 {
		if complete {
			// Zero is an answer, and it has to be stated as one: an empty
			// section would read like a section that failed to render.
			p.printf("  zero watches\tuid %d holds no inotify watch\n", uid)
			return
		}
		// We did not see a watch, but we also did not finish looking. Saying
		// "zero" here would turn a budget or a refusal into a measurement.
		p.printf("  no watch observed\tthe scan is incomplete, so this is a lower bound — not proof that nobody watches\n")
		return
	}
	if !complete {
		p.printf("  scan incomplete\tthe groups and counts below are a lower bound\n")
	}
	for _, g := range rep.Groups {
		major, minor := fdinfo.SplitDev(g.Key.Dev)
		p.printf("\n  %d:%d ino %d\twatches %d, instances %d, processes %d\n",
			major, minor, g.Key.Ino, g.Watches, g.Instances, g.Processes)
		renderGroupNames(p, g, walk)
		p.printf("    pid\tfd\twd\tcommand\n")
		for _, h := range g.Holders {
			p.printf("    %d\t%d\t%d\t%s\n", h.PID, h.FD, h.WD, h.Comm)
		}
	}
}

// renderGroupNames prints the inode's names from the same search -paths ran.
// A name is shown with its evidence; an inode with no name shows the reason,
// because "not-found" is an answer and a budget stop is a different one.
func renderGroupNames(p *printer, g repeat.Group, walk procscan.Walk) {
	if g.Answer == nil {
		p.printf("    name\t(not searched: no path answer for this inode)\n")
		return
	}
	if len(g.Answer.Names) > 0 {
		// The name and its evidence share the last cell on purpose: a
		// tab-terminated long path would widen the fd column of the holder
		// table below into something unreadable.
		for _, f := range g.Answer.Names {
			p.printf("    name\t%s (%s)\n", f.Path, evidenceLabel(f.Evidence))
		}
		return
	}
	p.printf("    name\t%s — %s\n", g.Answer.Missing, missingSentence(*g.Answer, walk))
}
