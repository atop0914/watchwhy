// Command watchwhy explains the inotify budget of one UID: which of the three
// kernel limits it is drawing from, how much of each is already spent, and which
// processes spent it.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/procscan"
)

// Exit codes. Nothing here is a warning: either the answer is whole, the
// question was malformed, or part of the answer is missing.
const (
	exitOK         = 0
	exitUsage      = 2
	exitIncomplete = 3
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("watchwhy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	uid := fs.Int("uid", os.Getuid(), "the UID whose inotify budget to explain (default: yours)")
	procRoot := fs.String("proc", procscan.DefaultRoot, "the process table to read")
	sysDir := fs.String("sys", limits.DefaultDir, "where the kernel exposes the inotify limits")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		say(stderr, "watchwhy: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if *uid < 0 {
		say(stderr, "watchwhy: -uid must not be negative\n")
		return exitUsage
	}

	lim := limits.Read(*sysDir)
	scan, err := procscan.Scan(*procRoot, *uid, procscan.Options{})
	if err != nil {
		// The scan itself failed. Say which part, and print no ledger: a table
		// built from a table we could not read is a guess with a straight face.
		say(stderr, "watchwhy: %v\n", err)
		return exitIncomplete
	}
	if err := render(stdout, lim, scan); err != nil {
		say(stderr, "watchwhy: %v\n", err)
		return exitIncomplete
	}
	if !lim.AllKnown() || !scan.Complete() {
		return exitIncomplete
	}
	return exitOK
}

// say writes a diagnostic and deliberately ignores the error: the exit code is
// already non-zero, so a failed write cannot change the outcome, and a second
// failure path here would only add a branch nobody can test.
func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// printer writes and remembers the first failure. Every write in this file goes
// through it, because a report truncated by a closed pipe must not exit 0: CI
// would take half a table for the whole answer.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if p.err != nil {
		return
	}
	_, p.err = fmt.Fprintf(p.w, format, args...)
}

func render(w io.Writer, lim limits.Limits, scan procscan.Result) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := &printer{w: tw}
	p.printf("inotify limits\t%s\n", lim.Dir)
	p.printf("  %s\t%s\n", limits.MaxUserWatches, lim.Watch.String())
	p.printf("  %s\t%s\n", limits.MaxUserInstances, lim.Inst.String())
	p.printf("  %s\t%s\n", limits.MaxQueuedEvents, lim.Queue.String())
	p.printf("\nsubject uid\t%d\n", scan.UID)
	p.printf("  instances in use\t%d\n", scan.InstanceCount())
	p.printf("  watches in use\t%d\n", scan.WatchCount())
	p.printf("\nheadroom\n")
	headroom(p, lim.Inst, scan.InstanceCount(), "instance")
	headroom(p, lim.Watch, scan.WatchCount(), "watch")
	if holders := scan.Holders(); len(holders) > 0 {
		p.printf("\n  pid\twatches\tinstances\tcommand\n")
		for _, proc := range holders {
			p.printf("  %d\t%d\t%d\t%s\n", proc.PID, proc.WatchCount(), len(proc.Instances), proc.Comm)
		}
		// The processes that hold nothing are not rows, but they are not
		// invisible either: a reader counting rows would otherwise think the
		// table is the whole account.
		p.printf("\n%d other process(es) of this uid hold no inotify descriptor\n", len(scan.Processes)-len(holders))
	} else if scan.Complete() {
		p.printf("\nno process of uid %d holds an inotify instance (%d processes read)\n", scan.UID, len(scan.Processes))
	} else {
		// With gaps, "no process holds one" is a claim we cannot make: the ones
		// we could not read are exactly the ones that might be holding them.
		p.printf("\nnone of the %d processes we could read holds an inotify descriptor; %d could not be read\n",
			len(scan.Processes), len(scan.Gaps))
	}
	// Flush is the last chance to learn that the output did not fit: tabwriter
	// only reports a write error here.
	if err := tw.Flush(); err != nil {
		return err
	}
	if p.err != nil {
		return p.err
	}
	return caveats(w, lim, scan)
}

func headroom(p *printer, v limits.Value, used int, what string) {
	if !v.Known {
		// Zero is not a headroom, and neither is a guessed limit.
		p.printf("  %s\tshared by uid, across containers (limit %s)\n", what, v.String())
		return
	}
	left := v.Number - used
	if left < 0 {
		// Over the limit is possible: a lowered limit leaves existing watches in
		// place, so this is a real state and not a negative amount of room.
		p.printf("  %s\t%d used of %d, over by %d\n", what, used, v.Number, -left)
		return
	}
	p.printf("  %s\t%d left of %d\n", what, left, v.Number)
}

// caveats prints what makes the numbers above less than literal. Always printed
// when non-empty, because a reader who stops after the table would otherwise
// believe a lower bound is a total.
func caveats(w io.Writer, lim limits.Limits, scan procscan.Result) error {
	var lines []string
	for _, problem := range lim.Problems() {
		lines = append(lines, "limit unreadable -> "+problem)
	}
	if scan.Truncated {
		lines = append(lines, fmt.Sprintf("stopped after %d processes (budget); totals are a lower bound", scan.ProcSeen))
	}
	for _, g := range scan.Gaps {
		lines = append(lines, fmt.Sprintf("pid %d unreadable -> %s", g.PID, g.Reason))
	}
	if len(lines) == 0 {
		return nil
	}
	p := &printer{w: w}
	p.printf("\nincomplete\n")
	for _, line := range lines {
		p.printf("  %s\n", line)
	}
	return p.err
}
