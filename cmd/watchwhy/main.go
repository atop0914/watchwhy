// Command watchwhy explains the inotify budget of one UID (or several, with
// -uids): which of the three kernel limits it is drawing from, how much of
// each is already spent, and which processes spent it.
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

// options is the parsed command line. A batch hands the same options to
// measureUID once per UID; it is not a second code path for counting watches.
type options struct {
	procRoot    string
	sysDir      string
	minWatches  int
	budgetProcs int
	budgetFDs   int
	showPaths   bool
	pathsAll    bool
	pathsBudget int
	pathsRoot   string
	byPath      bool
	probeWanted bool
	asJSON      bool
}

func run(args []string, stdout, stderr io.Writer) int {
	// The one positional word accepted is the version subcommand, and only
	// when it is the whole argument list; every other positional argument is
	// still a usage error below.
	if isVersionRequest(args) {
		return runVersion(stdout, stderr)
	}
	fs := flag.NewFlagSet("watchwhy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	uid := fs.Int("uid", os.Getuid(), "the UID whose inotify budget to explain (default: yours)")
	uids := fs.String("uids", "", "comma-separated UIDs to answer for in one run (deduplicated, answered in ascending order; with -json, more than one UID prints one JSON document per line)")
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
	asJSON := fs.Bool("json", false, "print the report as JSON on stdout instead of the text table (one object for one UID, NDJSON lines for several; same exit code)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	// Which of -uid / -uids was typed matters apart from its value: an explicit
	// empty -uids is a malformed list, not "fall back to -uid".
	var uidSet, uidsSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "uid":
			uidSet = true
		case "uids":
			uidsSet = true
		}
	})
	if fs.NArg() > 0 {
		say(stderr, "watchwhy: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if uidSet && uidsSet {
		say(stderr, "watchwhy: -uid and -uids cannot be combined: -uid asks about one UID, -uids asks about a list\n")
		return exitUsage
	}
	var targets []int
	if uidsSet {
		parsed, err := parseUIDList(*uids)
		if err != nil {
			say(stderr, "watchwhy: -uids %v\n", err)
			return exitUsage
		}
		targets = parsed
	} else {
		if *uid < 0 {
			say(stderr, "watchwhy: -uid must not be negative\n")
			return exitUsage
		}
		targets = []int{*uid}
	}
	batch := len(targets) > 1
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
	// The trial runs as this process, under its own credentials. A list of
	// UIDs cannot be answered by one trial, so the combination is a malformed
	// command before any table is read.
	if *probeWanted && batch {
		say(stderr, "%s", probeBatch(os.Getuid()))
		return exitUsage
	}
	// Asking about another UID and probing anyway would answer for the wrong
	// account — the failure this whole tool is built around — so the
	// combination is a malformed command, not a caveat to print.
	if *probeWanted && targets[0] != os.Getuid() {
		say(stderr, "%s", probeAsUID(targets[0]))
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

	o := options{
		procRoot:    *procRoot,
		sysDir:      *sysDir,
		minWatches:  *minWatches,
		budgetProcs: *budgetProcs,
		budgetFDs:   *budgetFDs,
		showPaths:   *showPaths,
		pathsAll:    *pathsAll,
		pathsBudget: *pathsBudget,
		pathsRoot:   *pathsRoot,
		byPath:      *byPath,
		probeWanted: *probeWanted,
		asJSON:      *asJSON,
	}
	lim := limits.Read(o.sysDir)
	// Every UID is measured before anything is written: a table read that fails
	// for the second UID must not leave half a batch on stdout, where a
	// pipeline would take it for the whole answer.
	rows := make([]rowResult, 0, len(targets))
	for _, targetUID := range targets {
		r, err := measureUID(targetUID, o, target, asked, lim)
		if err != nil {
			// The scan itself failed. Say which part, and print no report: a
			// table built from a table we could not read is a guess with a
			// straight face.
			say(stderr, "watchwhy: %v\n", err)
			return exitIncomplete
		}
		rows = append(rows, r)
	}
	// The surroundings are read after the scans: the env section is context for
	// the ledger, and a table that could not be read still prints no report at
	// all (the error return above). The limits and environment are facts about
	// this machine, read once and repeated in every UID's report, so two rows
	// of one batch cannot describe two different moments.
	e := readEnvironment(o.procRoot, o.sysDir)

	if !batch {
		r := rows[0]
		if o.asJSON {
			if err := writeJSON(stdout, jsonreport.Build(reportInput(lim, e, r))); err != nil {
				say(stderr, "watchwhy: %v\n", err)
				return exitIncomplete
			}
		} else if err := render(stdout, lim, e, r.scan, r.view); err != nil {
			say(stderr, "watchwhy: %v\n", err)
			return exitIncomplete
		}
		return r.exit
	}

	if o.asJSON {
		reps := make([]jsonreport.Report, 0, len(rows))
		for _, r := range rows {
			reps = append(reps, jsonreport.Build(reportInput(lim, e, r)))
		}
		if err := writeJSONLines(stdout, reps); err != nil {
			say(stderr, "watchwhy: %v\n", err)
			return exitIncomplete
		}
	} else {
		for i, r := range rows {
			if err := writeSection(stdout, lim, e, r, i > 0); err != nil {
				say(stderr, "watchwhy: %v\n", err)
				return exitIncomplete
			}
		}
	}
	codes := make([]int, 0, len(rows))
	for _, r := range rows {
		codes = append(codes, r.exit)
	}
	return combineExit(codes)
}

// measureUID runs the whole measurement for one UID: the scan, the holder view,
// the verdict and the path search, all from one snapshot. The text table and
// the JSON document are built from this result, so the two encodings cannot
// disagree about a number, and a batch row cannot borrow from its neighbour.
func measureUID(uid int, o options, target procscan.Target, asked bool, lim limits.Limits) (rowResult, error) {
	scan, err := procscan.Scan(o.procRoot, uid, procscan.Options{
		MaxProcesses:  o.budgetProcs,
		MaxFDsPerProc: o.budgetFDs,
	})
	if err != nil {
		return rowResult{}, err
	}
	// The holder rows are computed once and handed to both renderers: the text
	// table and the JSON document must not disagree about what -min-watches
	// showed.
	allHolders := scan.Holders()
	shownHolders, hiddenHolders := filterHolders(allHolders, o.minWatches)
	v := view{
		minWatches: o.minWatches,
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
		if o.probeWanted {
			got = want.ApplyProbe(got, probe.Once(target.Path))
		}
		verdict = &got
		v.want = verdict
	}
	// The search runs after the scan, and only when asked: it reads a
	// filesystem, which is a different order of cost from reading /proc.
	if o.showPaths {
		pv, perr := resolvePaths(procscan.KeysOf(scan), o.pathsRoot, o.pathsAll, o.pathsBudget)
		if perr != nil {
			return rowResult{}, perr
		}
		v.paths = pv
		if o.byPath {
			// Built from the whole scan, after the search: the groups are the
			// answer, not a view of the ledger table.
			rep := repeat.Build(scan, pv.answers)
			v.byPath = &rep
		}
	}
	return rowResult{uid: uid, scan: scan, view: v, exit: rowExit(lim, scan, verdict, v.paths)}, nil
}

// reportInput hands one measured row to jsonreport. Single-UID and batch runs
// both go through it, so a batch line is the same document as a single run.
func reportInput(lim limits.Limits, e environment, r rowResult) jsonreport.Input {
	in := jsonreport.Input{
		Limits:  lim,
		Mount:   e.Mount,
		Write:   e.Write,
		User:    e.User,
		Scope:   budgetScope(e.User),
		Scan:    r.scan,
		Holders: r.view.holders,
		Shown:   r.view.shown,
		Hidden:  r.view.hidden,
		Want:    r.view.want,
		ByPath:  r.view.byPath,
	}
	if r.view.paths != nil {
		in.Paths = &jsonreport.PathInput{Answers: r.view.paths.answers, Walk: r.view.paths.walk, Empty: r.view.paths.empty}
	}
	return in
}

// writeSection prints one UID's report under its own heading. The heading is a
// line of its own so a reader (or grep) can split a batch into sections; the
// report below it is byte-for-byte what a single-UID run prints.
func writeSection(w io.Writer, lim limits.Limits, e environment, r rowResult, separate bool) error {
	head := fmt.Sprintf("===== uid %d =====\n", r.uid)
	if separate {
		head = "\n" + head
	}
	if _, err := io.WriteString(w, head); err != nil {
		return fmt.Errorf("write report for uid %d: %w", r.uid, err)
	}
	if err := render(w, lim, e, r.scan, r.view); err != nil {
		return fmt.Errorf("write report for uid %d: %w", r.uid, err)
	}
	return nil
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
