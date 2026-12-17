// Command watchwhy explains the inotify budget of one UID: which of the three
// kernel limits it is drawing from, how much of each is already spent, and which
// processes spent it.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/atop0914/watchwhy/internal/jsonreport"
	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/probe"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/repeat"
	"github.com/atop0914/watchwhy/internal/want"
)

// Exit codes. Nothing here is a warning: either the answer is whole, the
// question was malformed, the question has a definite no for an answer, or part
// of the answer is missing.
//
// 1 belongs to -want and only to -want. Putting "does not fit" on 2 would make
// it indistinguishable from a mistyped flag, and a script cannot act on that:
// one is a reason to pick another path, the other is a reason to fix the
// command.
const (
	exitOK         = 0
	exitNo         = 1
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
	minWatches := fs.Int("min-watches", 0, "list only processes holding at least this many watches (totals keep everyone)")
	budgetProcs := fs.Int("budget-procs", procscan.DefaultMaxProcesses, "stop after this many process entries")
	budgetFDs := fs.Int("budget-fds", procscan.DefaultMaxFDsPerProc, "stop reading a process after this many descriptors")
	wantPath := fs.String("want", "", "answer whether this path fits the uid's inotify budget: fits (0), blocked (1), unknown (3)")
	showPaths := fs.Bool("paths", false, "resolve every watch to the pathname(s) of its inode, and say how each name was established")
	pathsAll := fs.Bool("paths-all", false, "with -paths: list every name found, not just the first one per inode")
	pathsBudget := fs.Int("paths-budget", procscan.DefaultMaxEntries, "with -paths: stop the search after this many directory entries")
	pathsRoot := fs.String("paths-root", "", "with -paths: search these comma-separated roots instead of every mount of the inode's device")
	byPath := fs.Bool("by-path", false, "with -paths: group every watch by watched inode (watches, instances, processes, holders)")
	probeWanted := fs.Bool("probe", false, "with -want: make one real inotify_add_watch on the path, remove it again, and report what the kernel said")
	// -json changes the encoding, never the question, the measurements or the
	// exit code: null says "not measured", 0 and [] say "measured, and empty".
	asJSON := fs.Bool("json", false, "print the report as one JSON object on stdout instead of the text table (same exit code)")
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
	if *minWatches < 0 {
		say(stderr, "watchwhy: -min-watches must not be negative\n")
		return exitUsage
	}
	if *budgetProcs <= 0 {
		say(stderr, "watchwhy: -budget-procs must be positive (a scan that reads nothing answers nothing)\n")
		return exitUsage
	}
	if *budgetFDs <= 0 {
		say(stderr, "watchwhy: -budget-fds must be positive (a scan that reads nothing answers nothing)\n")
		return exitUsage
	}
	// Flags that only shape another flag's output are usage errors on their own:
	// accepting -paths-all without -paths would be accepting a request that
	// changes nothing, and the user would think the names were listed.
	if !*showPaths && (*pathsAll || *pathsRoot != "" || *byPath) {
		say(stderr, "watchwhy: -paths-all, -paths-root and -by-path only mean something with -paths\n")
		return exitUsage
	}
	if *pathsBudget <= 0 {
		say(stderr, "watchwhy: -paths-budget must be positive (a search that reads nothing finds nothing)\n")
		return exitUsage
	}
	// -probe asks the kernel a question about a path, and a path only exists
	// here as -want's subject. Accepting it alone would accept a request whose
	// output nobody would see.
	if *probeWanted && *wantPath == "" {
		say(stderr, "watchwhy: -probe needs -want: the trial is about one path, and -want names it\n")
		return exitUsage
	}
	// The trial runs as this process. Asking about another UID and probing
	// anyway would answer for the wrong account — the failure this whole tool
	// is built around — so the combination is a malformed command, not a
	// caveat to print.
	if *probeWanted && *uid != os.Getuid() {
		say(stderr, "%s", probeAsUID(*uid))
		return exitUsage
	}

	// Resolve the asked-about path before walking the table: a path that cannot
	// be resolved is not a budget question, and spending a full /proc scan to
	// then answer a different question is how a slow tool hides a typo.
	var (
		target procscan.Target
		err    error
		asked  = *wantPath != ""
	)
	if asked {
		if target, err = procscan.Stat(*wantPath); err != nil {
			say(stderr, "watchwhy: -want %s\n", pathProblem(err))
			return exitIncomplete
		}
	}

	lim := limits.Read(*sysDir)
	scan, err := procscan.Scan(*procRoot, *uid, procscan.Options{
		MaxProcesses:  *budgetProcs,
		MaxFDsPerProc: *budgetFDs,
	})
	if err != nil {
		// The scan itself failed. Say which part, and print no ledger: a table
		// built from a table we could not read is a guess with a straight face.
		say(stderr, "watchwhy: %v\n", err)
		return exitIncomplete
	}
	// The surroundings are read after the scan: the env section is context for
	// the ledger, and a table that could not be read still prints no report at
	// all (the error return above).
	e := readEnvironment(*procRoot, *sysDir)
	// The holder rows are computed once and handed to both renderers: the text
	// table and the JSON document must not disagree about what -min-watches
	// showed.
	allHolders := scan.Holders()
	shownHolders, hiddenHolders := filterHolders(allHolders, *minWatches)
	v := view{
		minWatches: *minWatches,
		holders:    allHolders,
		shown:      shownHolders,
		hidden:     hiddenHolders,
	}
	var verdict *want.Verdict
	if asked {
		got := want.Judge(target, scan, lim)
		// The trial runs after the scan and after the judgment: after the scan
		// so its own descriptor is not part of the ledger it is compared
		// against, and after the judgment so a refusal cannot be mistaken for
		// the input of one.
		if *probeWanted {
			got = want.ApplyProbe(got, probe.Once(target.Path))
		}
		verdict = &got
		v.want = verdict
	}
	// The search runs after the scan, and only when asked: it reads a
	// filesystem, which is a different order of cost from reading /proc.
	if *showPaths {
		pv, perr := resolvePaths(procscan.KeysOf(scan), *pathsRoot, *pathsAll, *pathsBudget)
		if perr != nil {
			say(stderr, "watchwhy: %v\n", perr)
			return exitIncomplete
		}
		v.paths = pv
		if *byPath {
			// Built from the whole scan, after the search: the groups are the
			// answer, not a view of the ledger table.
			rep := repeat.Build(scan, pv.answers)
			v.byPath = &rep
		}
	}
	if *asJSON {
		in := jsonreport.Input{
			Limits:  lim,
			Mount:   e.Mount,
			Write:   e.Write,
			User:    e.User,
			Scope:   budgetScope(e.User),
			Scan:    scan,
			Holders: v.holders,
			Shown:   v.shown,
			Hidden:  v.hidden,
			Want:    verdict,
			ByPath:  v.byPath,
		}
		if v.paths != nil {
			in.Paths = &jsonreport.PathInput{Answers: v.paths.answers, Walk: v.paths.walk, Empty: v.paths.empty}
		}
		if err := writeJSON(stdout, jsonreport.Build(in)); err != nil {
			say(stderr, "watchwhy: %v\n", err)
			return exitIncomplete
		}
	} else if err := render(stdout, lim, e, scan, v); err != nil {
		say(stderr, "watchwhy: %v\n", err)
		return exitIncomplete
	}
	if verdict != nil {
		return wantExit(*verdict)
	}
	if !lim.AllKnown() || !scan.Complete() {
		return exitIncomplete
	}
	if v.paths != nil && v.paths.incomplete() {
		return exitIncomplete
	}
	return exitOK
}

// pathProblem turns a failed resolution into the sentence it deserves. Three
// reasons, three sentences: "does not exist" sends the reader to their config,
// "cannot be read" sends them to permissions, and "a parent is not a directory"
// sends them to the shape of the path. One merged "cannot check" would send them
// nowhere.
func pathProblem(err error) string {
	var pe *procscan.PathError
	if !errors.As(err, &pe) {
		return err.Error()
	}
	switch pe.Kind {
	case procscan.PathMissing:
		return pe.Path + ": this path does not exist"
	case procscan.PathDenied:
		return fmt.Sprintf("%s: cannot be read (%v)", pe.Path, pe.Err)
	case procscan.PathNotDir:
		return pe.Path + ": one of its parent components is not a directory"
	}
	return fmt.Sprintf("%s: cannot be resolved (%v)", pe.Path, pe.Err)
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

// view holds the choices that change what is printed, never what is counted. A
// display filter that reaches the totals turns an account into an opinion about
// which rows are interesting.
type view struct {
	minWatches int
	holders    []procscan.Process // every process holding an instance
	shown      []procscan.Process // the -min-watches view of holders
	hidden     int
	want       *want.Verdict
	paths      *pathsView
	byPath     *repeat.Report
}

// filterHolders splits the measured holder list into the rows a reader asked
// to see and the count the filter hid. Totals are always computed from the
// full list, so the two numbers are the only disclosure a filtered table needs.
func filterHolders(holders []procscan.Process, minWatches int) (shown []procscan.Process, hidden int) {
	if minWatches <= 0 {
		return holders, 0
	}
	shown = make([]procscan.Process, 0, len(holders))
	for _, proc := range holders {
		if proc.WatchCount() >= minWatches {
			shown = append(shown, proc)
		}
	}
	return shown, len(holders) - len(shown)
}

// writeJSON encodes one document and surfaces any write error. An Encoder
// error is a failed write (or an unencodable value), and pretending the report
// was printed would let a truncated document exit 0.
func writeJSON(w io.Writer, rep jsonreport.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		return fmt.Errorf("write JSON report: %w", err)
	}
	return nil
}

func render(w io.Writer, lim limits.Limits, e environment, scan procscan.Result, v view) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := &printer{w: tw}
	p.printf("inotify limits\t%s\n", lim.Dir)
	p.printf("  %s\t%s\n", limits.MaxUserWatches, lim.Watch.String())
	p.printf("  %s\t%s\n", limits.MaxUserInstances, lim.Inst.String())
	p.printf("  %s\t%s\n", limits.MaxQueuedEvents, lim.Queue.String())
	renderEnvironment(p, e)
	p.printf("\nsubject uid\t%d\n", scan.UID)
	p.printf("  instances in use\t%d\n", scan.InstanceCount())
	p.printf("  watches in use\t%d\n", scan.WatchCount())
	p.printf("\nheadroom\n")
	scope := budgetScope(e.User)
	headroom(p, lim.Inst, scan.InstanceCount(), "instance", scope)
	headroom(p, lim.Watch, scan.WatchCount(), "watch", scope)
	// Everything below counts from the unfiltered holder list: the filter is a
	// view of the detail, and the detail is where a reader looks for the culprit.
	holders := v.holders
	if len(holders) > 0 {
		shown := v.shown
		if len(shown) > 0 {
			p.printf("\n  pid\twatches\tinstances\tcommand\n")
			for _, proc := range shown {
				p.printf("  %d\t%d\t%d\t%s\n", proc.PID, proc.WatchCount(), len(proc.Instances), proc.Comm)
			}
		}
		if hidden := v.hidden; hidden > 0 {
			p.printf("\n%d holder(s) with fewer than %d watch(es) are not listed; the totals above include them\n", hidden, v.minWatches)
		}
		identityNotes(p, holders)
		// The processes that hold nothing are not rows, but they are not
		// invisible either: a reader counting rows would otherwise think the
		// table is the whole account.
		p.printf("\n%d other process(es) of this uid hold no inotify descriptor\n", len(scan.Processes)-len(holders))
	} else if scan.Complete() {
		p.printf("\nno process of uid %d holds an inotify instance (%d processes read)\n", scan.UID, len(scan.Processes))
	} else {
		// With a gap or a budget, "no process holds one" is a claim we cannot
		// make: the processes we did not read are exactly the ones that might be
		// holding them.
		var why []string
		if n := len(scan.Gaps); n > 0 {
			why = append(why, fmt.Sprintf("%d could not be read", n))
		}
		if len(scan.Truncations) > 0 {
			why = append(why, "the scan stopped at a budget")
		}
		p.printf("\nnone of the %d processes we could read holds an inotify descriptor; %s\n",
			len(scan.Processes), strings.Join(why, " and "))
	}
	// The verdict comes after the ledger it is a claim about, and before the
	// caveats, because a reader who stops at the verdict must still see what was
	// missing from it.
	if v.want != nil {
		renderWant(p, *v.want)
	}
	if v.paths != nil {
		renderPaths(p, v.paths)
	}
	if v.byPath != nil {
		renderByPath(p, *v.byPath, scan.UID, scan.Complete(), v.paths.walk)
	}
	// Flush is the last chance to learn that the output did not fit: tabwriter
	// only reports a write error here.
	if err := tw.Flush(); err != nil {
		return err
	}
	if p.err != nil {
		return p.err
	}
	return caveats(w, lim, scan, v.paths)
}

// identityNotes names the processes whose effective UID is not the one that
// pays. The kernel charges inotify to the real UID, so a setuid program spends
// somebody else's budget; a report that printed only the effective UID would
// point the reader at the wrong account. Processes whose two UIDs are equal get
// no note: a note on every row is a note nobody reads.
func identityNotes(p *printer, holders []procscan.Process) {
	wrote := false
	for _, proc := range holders {
		if proc.EffUID == proc.RealUID {
			continue
		}
		if !wrote {
			p.printf("\nidentity\n")
			wrote = true
		}
		p.printf("  pid %d\truns as uid %d (effective), charged to uid %d (real)\n",
			proc.PID, proc.EffUID, proc.RealUID)
	}
}

func headroom(p *printer, v limits.Value, used int, what, scope string) {
	if !v.Known {
		// Zero is not a headroom, and neither is a guessed limit.
		p.printf("  %s\t%s (limit %s)\n", what, scope, v.String())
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
func caveats(w io.Writer, lim limits.Limits, scan procscan.Result, pv *pathsView) error {
	var lines []string
	for _, problem := range lim.Problems() {
		lines = append(lines, "limit unreadable -> "+problem)
	}
	for _, cut := range scan.Truncations {
		switch cut.Kind {
		case procscan.KindProcesses:
			lines = append(lines, fmt.Sprintf("stopped at the %d-entry process budget; the totals are a lower bound", cut.Limit))
		case procscan.KindDescriptors:
			lines = append(lines, fmt.Sprintf("pid %d: stopped at the %d-descriptor budget; its share of the totals is a lower bound", cut.PID, cut.Limit))
		}
	}
	for _, g := range scan.Gaps {
		lines = append(lines, fmt.Sprintf("pid %d unreadable -> %s", g.PID, g.Reason))
	}
	lines = append(lines, pathsCaveats(pv)...)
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

// pathsCaveats lists what the search could not cover. A refusal is named with its
// path so the reader can go and get the permission; a vanishing entry is only
// counted, because on a live machine it is churn and printing a hundred paths
// would bury the one line that matters.
func pathsCaveats(pv *pathsView) []string {
	if pv == nil || pv.empty {
		return nil
	}
	var lines []string
	for _, b := range pv.walk.Blind {
		if !b.Denied {
			continue
		}
		lines = append(lines, fmt.Sprintf("paths: cannot read %s -> %s", b.Path, b.Reason))
	}
	if n := pv.walk.Vanished(); n > 0 {
		lines = append(lines, fmt.Sprintf("paths: %d entr(y/ies) were gone when the search reached them", n))
	}
	if pv.walk.Truncated {
		lines = append(lines, fmt.Sprintf("paths: stopped at the %d-entry budget; the name lists are a lower bound", pv.walk.Limit))
	}
	return lines
}
