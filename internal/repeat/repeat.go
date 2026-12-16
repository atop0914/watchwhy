// Package repeat turns a scan into the answer "who is watching this inode, and
// how many times".
//
// The ledger in procscan is organised by process, because that is how the
// budget is spent and how /proc lays it out. A reader asking "why is this one
// file watched three times" has to transpose that table by hand: walk every
// process, find the watch rows whose (device, inode) matches, and count
// processes and descriptors without double-counting. Doing that by eye is
// exactly where a file watched by two instances in one process gets counted as
// one watcher, or an inode number on another filesystem gets folded into this
// one.
//
// Nothing in this package touches the OS. It takes a measured scan and the path
// answers for that scan, and returns groups.
package repeat

import (
	"sort"

	"github.com/atop0914/watchwhy/internal/pathfind"
	"github.com/atop0914/watchwhy/internal/procscan"
)

// Holder is one watch row pointing at the group's inode. One row is one watch:
// a process with two instances watching the same inode contributes two
// Holders, and one instance watching it once contributes one. The kernel never
// prints two rows for the same (instance, inode) — adding the same inode to
// the same instance returns the existing descriptor — so the count is never
// inflated by grouping.
type Holder struct {
	PID  int
	FD   int
	WD   int
	Mask uint32
	Comm string
}

// Group is every watch of one inode, across all processes and instances.
type Group struct {
	// Key is the pair (device, inode). The device is part of the identity: an
	// inode number is only unique inside one filesystem, and two tmpfs mounts
	// both hand out low numbers.
	Key procscan.Key

	Watches   int // number of watch rows (len(Holders))
	Instances int // distinct (pid, fd) pairs
	Processes int // distinct pids
	Holders   []Holder

	// Answer is the path search's answer for this inode, when one was given
	// to Build. It is nil for a scan built without path answers.
	Answer *pathfind.Answer
}

// Report is every group, ordered for a report. An empty scan produces zero
// groups (never nil in a way a caller mistakes for an error) and Watches == 0.
type Report struct {
	Groups  []Group
	Watches int // total watch rows behind the groups
}

// Build groups the scan's watches by (device, inode) and attaches the matching
// path answer, if answers were supplied.
//
// The whole scan is used. There is no filter parameter: a view filter must not
// be able to shrink a group or hide one, because the group is the answer.
func Build(scan procscan.Result, answers []pathfind.Answer) Report {
	byKey := make(map[procscan.Key][]Holder)
	for _, p := range scan.Processes {
		for _, inst := range p.Instances {
			for _, w := range inst.Watches {
				k := procscan.Key{Dev: w.SDev, Ino: w.Ino}
				byKey[k] = append(byKey[k], Holder{
					PID:  p.PID,
					FD:   inst.FD,
					WD:   w.WD,
					Mask: w.Mask,
					Comm: p.Comm,
				})
			}
		}
	}

	// Index the answers by key. A pointer into the caller's slice is stable
	// for the life of this Report, and the caller's slice is not mutated.
	answerByKey := make(map[procscan.Key]*pathfind.Answer, len(answers))
	for i := range answers {
		answerByKey[answers[i].Key] = &answers[i]
	}

	groups := make([]Group, 0, len(byKey))
	total := 0
	for k, holders := range byKey {
		sort.Slice(holders, func(i, j int) bool {
			if holders[i].PID != holders[j].PID {
				return holders[i].PID < holders[j].PID
			}
			if holders[i].FD != holders[j].FD {
				return holders[i].FD < holders[j].FD
			}
			return holders[i].WD < holders[j].WD
		})
		g := Group{
			Key:       k,
			Watches:   len(holders),
			Instances: countInstances(holders),
			Processes: countProcesses(holders),
			Holders:   holders,
			Answer:    answerByKey[k],
		}
		groups = append(groups, g)
		total += g.Watches
	}

	// Most-watched first. The device and inode break every remaining tie, so
	// two runs over the same scan print the same report and can be diffed.
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Watches != groups[j].Watches {
			return groups[i].Watches > groups[j].Watches
		}
		if groups[i].Processes != groups[j].Processes {
			return groups[i].Processes > groups[j].Processes
		}
		if groups[i].Key.Dev != groups[j].Key.Dev {
			return groups[i].Key.Dev < groups[j].Key.Dev
		}
		return groups[i].Key.Ino < groups[j].Key.Ino
	})

	return Report{Groups: groups, Watches: total}
}

// countInstances counts distinct (pid, fd) pairs. A bare fd number identifies
// nothing across processes: every process numbers its descriptors from 3, so
// counting fd alone would fold two watchers into one.
func countInstances(holders []Holder) int {
	type instKey struct{ pid, fd int }
	seen := make(map[instKey]bool, len(holders))
	for _, h := range holders {
		seen[instKey{h.PID, h.FD}] = true
	}
	return len(seen)
}

// countProcesses counts distinct pids in a holders slice already ordered by
// pid, so equal pids are adjacent.
func countProcesses(holders []Holder) int {
	n := 0
	last := -1
	for _, h := range holders {
		if h.PID != last {
			n++
			last = h.PID
		}
	}
	return n
}
