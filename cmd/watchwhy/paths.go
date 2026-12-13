package main

import (
	"fmt"
	"strings"

	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/pathfind"
	"github.com/atop0914/watchwhy/internal/procscan"
)

// pathsView is the -paths answer: the names the search found, and the search
// itself, because a list of names is only as good as the surface it came from.
type pathsView struct {
	answers []pathfind.Answer
	walk    procscan.Walk
	// empty is set when the uid holds no watch at all. There is nothing to
	// look for then, and a search that returns no names for no inodes must not
	// be rendered as "this inode has no name".
	empty bool
}

// resolvePaths runs the search. Two ways in: the mount table when no root was
// given, and the roots the user named. Both report what they searched, because
// "no name" is only meaningful next to the surface it was not found on.
func resolvePaths(keys []procscan.Key, roots string, all bool, budget int) (*pathsView, error) {
	if len(keys) == 0 {
		return &pathsView{empty: true}, nil
	}
	opts := procscan.WalkOptions{MaxEntries: budget, All: all}
	var (
		w   procscan.Walk
		err error
	)
	if roots == "" {
		w, err = procscan.FindEverywhere(keys, opts)
	} else {
		w, err = procscan.Find(splitRoots(roots), keys, opts)
	}
	if err != nil {
		return nil, err
	}
	return &pathsView{answers: pathfind.Resolve(keys, w), walk: w}, nil
}

// splitRoots reads the -paths-root list. An entry that names nothing is dropped
// rather than turned into "/": a typo in a root must not silently widen the
// search to the whole machine.
func splitRoots(list string) []string {
	var out []string
	for _, part := range strings.Split(list, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// incomplete reports whether any inode was left without a name that we could not
// rule out. A finished search with no name is an answer (the inode is unlinked,
// or the watch outlived the name), so it does not make the report incomplete; a
// budget stop or a refusal does, because in both cases names may exist that we
// never saw.
func (pv *pathsView) incomplete() bool {
	for _, a := range pv.answers {
		if a.Missing == pathfind.ReasonBudget || a.Missing == pathfind.ReasonDenied {
			return true
		}
	}
	return false
}

// renderPaths prints one block per inode. The names are the interesting part but
// the evidence is what makes them usable: a direct entry is the object, a symlink
// is a name that leads to it, and editing the wrong one of those is how a watch
// gets lost.
func renderPaths(p *printer, pv *pathsView) {
	p.printf("\npaths\n")
	if pv.empty {
		p.printf("  no watch to resolve: this uid holds no inotify watch\n")
		return
	}
	p.printf("  searched\t%s\n", rootsLine(pv.walk.Roots))
	p.printf("  entries\t%d read (budget %d)\n", pv.walk.Entries, pv.walk.Limit)
	for _, a := range pv.answers {
		major, minor := fdinfo.SplitDev(a.Key.Dev)
		if len(a.Names) > 0 {
			p.printf("\n  %d:%d ino %d\t%d name(s)\n", major, minor, a.Key.Ino, len(a.Names))
			for _, f := range a.Names {
				p.printf("    %s\t%s\n", f.Path, evidenceLabel(f.Evidence))
			}
			continue
		}
		p.printf("\n  %d:%d ino %d\tno name\n", major, minor, a.Key.Ino)
		p.printf("    %s\n", missingSentence(a, pv.walk))
	}
	// Stopping once every inode has one name is not a hole in the measurement,
	// so it does not belong under "incomplete"; it is a hole in the list, and it
	// is said here, next to the list.
	if pv.walk.StoppedAll {
		p.printf("\n  note\tthe search stopped once every inode had at least one name; there may be more names (use -paths-all)\n")
	}
}

// rootsLine names the surface the search covered. Printing it is not decoration:
// every "not found" in this section is a claim about exactly these directories.
func rootsLine(roots []string) string {
	if len(roots) == 0 {
		return "(no root: every mount of the inode's device was already covered)"
	}
	return strings.Join(roots, " ")
}

func evidenceLabel(e procscan.Evidence) string {
	switch e {
	case procscan.EvidenceDirect:
		return "direct"
	case procscan.EvidenceResolved:
		return "via symlink"
	}
	return string(e)
}

// missingSentence says why an inode has no name, in the shape of its reason.
// Three reasons, three sentences, as everywhere else in this report.
func missingSentence(a pathfind.Answer, w procscan.Walk) string {
	switch a.Missing {
	case pathfind.ReasonBudget:
		return fmt.Sprintf("no name in the first %d entries: the search stopped at its budget before it covered the filesystem", w.Entries)
	case pathfind.ReasonDenied:
		return fmt.Sprintf("no name found, but %d place(s) in the search could not be read, so the answer is a lower bound", a.Denied)
	case pathfind.ReasonNotFound:
		return fmt.Sprintf("no directory entry names this inode in everything the search covered, and the search finished (%d entries read); a watch outlives its name, so an unlinked inode looks like this", w.Entries)
	}
	return "no name"
}
