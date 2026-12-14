// Package want answers one question: does this path fit in a UID's inotify
// budget?
//
// The answer has three shapes and no fourth. "Fits" means the walk finished,
// every limit was readable, nobody watches this inode and there is watch room
// left. "Blocked" means a definite no, and there are exactly three different
// reasons for it, which is why they are not merged into one sentence: somebody
// already watches this inode; the watch limit has no room left; or the UID holds
// no instance while the instance limit is full, so there is nothing to attach a
// watch to. "Unknown" means the question was not answered, and it is a real
// answer — never rendered as "fits".
//
// Nothing in this package touches the kernel. It takes a measured scan, a
// measured path and the three limits, and returns a judgment.
package want

import (
	"sort"

	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/procscan"
)

// State is the shape of the answer.
type State string

// The three states. There is no "probably".
const (
	Fits    State = "fits"
	Blocked State = "blocked"
	Unknown State = "unknown"
)

// Reason says why a blocked or unknown answer is what it is. It is machine
// readable because two blocked answers with different causes need different
// sentences and, in a JSON consumer, different fields.
type Reason string

// The reasons, one per distinct situation.
const (
	ReasonWatched Reason = "already-watched"
	ReasonNoWatch Reason = "no-watch-room"
	ReasonNoInst  Reason = "no-instance-room"
	ReasonGaps    Reason = "gaps-in-walk"
	ReasonStopped Reason = "walk-stopped"
	ReasonLimits  Reason = "limits-unreadable"
	// ReasonProbeRefused is the one reason that comes from a call rather than
	// from a table: a real add_watch was refused with ENOSPC. It is separate
	// from no-watch-room because the reader has to be able to tell "the account
	// said the limit was spent" from "the account said there was room, and the
	// kernel disagreed".
	ReasonProbeRefused Reason = "probe-refused"
)

// Hit is one existing watch that covers the target: which process, which of its
// inotify descriptors, and the watch descriptor the kernel handed out.
type Hit struct {
	PID  int
	FD   int
	WD   int
	Mask uint32
	Comm string
}

// Verdict is the judgment plus the numbers that make it checkable. Every number
// carries its own "was it measured" flag rather than a zero standing in for
// "unknown": a zero that means "we did not ask" is the failure this project
// exists to prevent.
type Verdict struct {
	Target procscan.Target
	UID    int

	State  State
	Reason Reason
	Hits   []Hit

	WatchLimit int
	WatchLeft  int
	WatchKnown bool

	InstLimit int
	InstLeft  int
	InstKnown bool

	Gaps        int
	Truncations int
	Unreadable  []string // limits that could not be read, already phrased

	Caveat string
	// Probe is what the opt-in trial add_watch observed, when one was run. It
	// is a record and never a second opinion: the state above is the answer,
	// and ApplyProbe is the only code allowed to change it because of this.
	Probe *Probe
}

// Judge decides. Order matters and is the whole design:
//
//  1. A hit is a measurement. Gaps can only add hits, never remove one, so a
//     positive observation outranks an incomplete walk: "it is already watched"
//     stays true even if another process was unreadable.
//  2. No hit, walk incomplete: unknown. The processes we could not read are
//     exactly the ones that might be holding the watch, so "not watched" is
//     unsayable.
//  3. No hit, complete walk, and not every limit readable: unknown. "Fits" is a
//     claim about a budget, and part of that budget was never read.
//  4. No hit, everything read, no watch room: blocked — but for the limit, not
//     for an existing watch, and the sentence has to say which.
//  5. No hit, room for a watch, but the UID holds no instance and cannot open
//     one: blocked. A watch needs an instance to live in, and inotify instances
//     belong to one process, so nobody in that UID can add this watch.
//  6. Otherwise fits.
func Judge(target procscan.Target, scan procscan.Result, lim limits.Limits) Verdict {
	v := Verdict{
		Target:      target,
		UID:         scan.UID,
		Gaps:        len(scan.Gaps),
		Truncations: len(scan.Truncations),
		Unreadable:  lim.Problems(),
	}
	if lim.Watch.Known {
		v.WatchKnown = true
		v.WatchLimit = lim.Watch.Number
		v.WatchLeft = lim.Watch.Number - scan.WatchCount()
	}
	if lim.Inst.Known {
		v.InstKnown = true
		v.InstLimit = lim.Inst.Number
		v.InstLeft = lim.Inst.Number - scan.InstanceCount()
	}

	v.Hits = match(target, scan)
	if len(v.Hits) > 0 {
		v.State, v.Reason = Blocked, ReasonWatched
		return v
	}
	if v.Gaps > 0 {
		v.State, v.Reason = Unknown, ReasonGaps
		return v
	}
	if v.Truncations > 0 {
		v.State, v.Reason = Unknown, ReasonStopped
		return v
	}
	if len(v.Unreadable) > 0 || !v.WatchKnown {
		v.State, v.Reason = Unknown, ReasonLimits
		return v
	}
	if v.WatchLeft <= 0 {
		v.State, v.Reason = Blocked, ReasonNoWatch
		return v
	}
	if v.InstKnown && v.InstLeft <= 0 && scan.InstanceCount() == 0 {
		v.State, v.Reason = Blocked, ReasonNoInst
		return v
	}
	v.State = Fits
	if v.InstKnown && v.InstLeft <= 0 {
		// Room for the watch, none for a new instance. A process that already
		// holds an instance can still add this watch, so "fits" is true for
		// somebody — but not for everyone, and the difference has to be said.
		v.Caveat = "the instance limit is full, so only a process of this uid that already holds an instance can add this watch"
	}
	return v
}

// match returns every watch of the scan that covers the target. The test is the
// kernel's: both the device and the inode. Comparing the inode alone would
// report a watch on another filesystem's inode number as this path — on this
// machine tmpfs and 9p differ by one character in their magic, and inode numbers
// repeat across mounts constantly.
//
// The whole scan is searched, never a filtered view: a display filter must not
// be able to hide the holder that makes the answer "blocked".
func match(target procscan.Target, scan procscan.Result) []Hit {
	var hits []Hit
	for _, p := range scan.Processes {
		for _, inst := range p.Instances {
			for _, w := range inst.Watches {
				if w.SDev != target.Dev || w.Ino != target.Ino {
					continue
				}
				hits = append(hits, Hit{PID: p.PID, FD: inst.FD, WD: w.WD, Mask: w.Mask, Comm: p.Comm})
			}
		}
	}
	// Deterministic order: the same machine can hand out descriptors in a
	// different order between two runs, and a report that reshuffles cannot be
	// diffed against yesterday's.
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].PID != hits[j].PID {
			return hits[i].PID < hits[j].PID
		}
		if hits[i].FD != hits[j].FD {
			return hits[i].FD < hits[j].FD
		}
		return hits[i].WD < hits[j].WD
	})
	return hits
}
