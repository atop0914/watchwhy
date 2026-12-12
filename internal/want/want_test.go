package want

import (
	"strings"
	"testing"

	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/procscan"
)

const (
	testDev = uint64(0x4f)
	testIno = uint64(0x1234)
)

func fullLimits(watch, inst int) limits.Limits {
	return limits.Limits{
		Dir:   "/proc/sys/fs/inotify",
		Watch: limits.Value{Name: limits.MaxUserWatches, Number: watch, Known: true},
		Inst:  limits.Value{Name: limits.MaxUserInstances, Number: inst, Known: true},
		Queue: limits.Value{Name: limits.MaxQueuedEvents, Number: 16384, Known: true},
	}
}

func watch(ino, dev uint64) fdinfo.Watch {
	return fdinfo.Watch{WD: 1, Ino: ino, SDev: dev, Mask: 0xfff}
}

func process(pid int, instances ...procscan.Instance) procscan.Process {
	return procscan.Process{PID: pid, RealUID: 1000, EffUID: 1000, Comm: "holder", Instances: instances}
}

func instance(fd int, watches ...fdinfo.Watch) procscan.Instance {
	return procscan.Instance{FD: fd, Watches: watches}
}

func target(ino, dev uint64) procscan.Target {
	return procscan.Target{Path: "/tmp/watched", Dev: dev, Ino: ino}
}

func scanOf(procs ...procscan.Process) procscan.Result {
	return procscan.Result{UID: 1000, Processes: procs}
}

func TestUnwatchedPathWithRoomFits(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(testIno, testDev))))
	// A different inode in the same device: the ordinary case, nothing watches
	// the path we are asking about.
	v := Judge(target(testIno+1, testDev), scan, fullLimits(65536, 128))
	if v.State != Fits {
		t.Fatalf("state = %q, want %q (%s)", v.State, Fits, v.Reason)
	}
	if len(v.Hits) != 0 {
		t.Fatalf("hits = %v, want none", v.Hits)
	}
	if !v.WatchKnown || v.WatchLeft != 65535 {
		t.Fatalf("watch headroom = %d (known %v), want 65535", v.WatchLeft, v.WatchKnown)
	}
	if v.Caveat != "" {
		t.Fatalf("a plain fit carries a caveat: %q", v.Caveat)
	}
}

// TestSameInodeOnAnotherDeviceIsNotAHit is the reverse assertion this feature
// lives or dies on. Inode numbers repeat across filesystems — every tmpfs on the
// machine hands them out from the same counter — so a match on the inode alone
// would report a watch that is somewhere else entirely as this path.
func TestSameInodeOnAnotherDeviceIsNotAHit(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(testIno, testDev+1))))
	v := Judge(target(testIno, testDev), scan, fullLimits(65536, 128))
	if v.State == Blocked {
		t.Fatalf("a watch on device %#x was taken as a watch on %#x (ino %#x): %+v", testDev+1, testDev, testIno, v.Hits)
	}
	if v.State != Fits {
		t.Fatalf("state = %q, want %q (%s)", v.State, Fits, v.Reason)
	}
}

// TestSameDeviceAnotherInodeIsNotAHit is the other half: the device alone is not
// the answer either, or every file on the filesystem would look watched.
func TestSameDeviceAnotherInodeIsNotAHit(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(testIno+1, testDev))))
	v := Judge(target(testIno, testDev), scan, fullLimits(65536, 128))
	if v.State == Blocked {
		t.Fatalf("a watch on inode %#x was taken as a watch on %#x: %+v", testIno+1, testIno, v.Hits)
	}
}

func TestWatchOnTheSameDoubleKeyIsBlocked(t *testing.T) {
	scan := scanOf(
		process(200, instance(4, watch(0x99, testDev)), instance(7, watch(testIno, testDev))),
		process(100, instance(3, watch(testIno, testDev))),
	)
	v := Judge(target(testIno, testDev), scan, fullLimits(65536, 128))
	if v.State != Blocked || v.Reason != ReasonWatched {
		t.Fatalf("state/reason = %q/%q, want blocked/already-watched", v.State, v.Reason)
	}
	if len(v.Hits) != 2 {
		t.Fatalf("hits = %v, want both processes", v.Hits)
	}
	// Sorted by pid, so the report reads the same on every run.
	if v.Hits[0].PID != 100 || v.Hits[1].PID != 200 {
		t.Fatalf("hits not in pid order: %v", v.Hits)
	}
	if v.Hits[1].FD != 7 || v.Hits[1].WD != 1 {
		t.Fatalf("hit does not name the descriptor and watch: %+v", v.Hits[1])
	}
}

// TestHitOutranksAGap: a hit is a measurement, a gap is a missing measurement.
// The gap can hide another holder; it cannot unsee this one.
func TestHitOutranksAGap(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(testIno, testDev))))
	scan.Gaps = []procscan.Gap{{PID: 999, Reason: "permission denied"}}
	v := Judge(target(testIno, testDev), scan, fullLimits(65536, 128))
	if v.State != Blocked {
		t.Fatalf("state = %q with a hit present, want blocked", v.State)
	}
}

// TestGapsWithoutAHitAreUnknownNeverFits: the process we could not read is
// exactly the candidate holder, so "not watched" is not sayable.
func TestGapsWithoutAHitAreUnknownNeverFits(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(0x99, testDev))))
	scan.Gaps = []procscan.Gap{{PID: 999, Reason: "permission denied"}}
	v := Judge(target(testIno, testDev), scan, fullLimits(65536, 128))
	if v.State != Unknown || v.Reason != ReasonGaps {
		t.Fatalf("state/reason = %q/%q, want unknown/gaps-in-walk", v.State, v.Reason)
	}
	if v.Gaps != 1 {
		t.Fatalf("Gaps = %d, want 1", v.Gaps)
	}
}

func TestTruncatedWalkIsUnknownAndSaysWhich(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(0x99, testDev))))
	scan.Truncations = []procscan.Truncation{{Kind: procscan.KindProcesses, Limit: 1}}
	v := Judge(target(testIno, testDev), scan, fullLimits(65536, 128))
	if v.State != Unknown || v.Reason != ReasonStopped {
		t.Fatalf("state/reason = %q/%q, want unknown/walk-stopped", v.State, v.Reason)
	}
	if v.Truncations != 1 {
		t.Fatalf("Truncations = %d, want 1", v.Truncations)
	}
	// A gap and a budget stop are both exit 3, but they are not the same
	// sentence: one is the kernel refusing, the other is us stopping.
	if v.Reason == ReasonGaps {
		t.Fatalf("a budget stop was reported as a gap")
	}
}

func TestUnreadableLimitIsUnknownNotFits(t *testing.T) {
	lim := fullLimits(65536, 128)
	lim.Watch = limits.Value{Name: limits.MaxUserWatches, Problem: "no such file"}
	v := Judge(target(testIno, testDev), scanOf(), lim)
	if v.State != Unknown || v.Reason != ReasonLimits {
		t.Fatalf("state/reason = %q/%q, want unknown/limits-unreadable", v.State, v.Reason)
	}
	if v.WatchKnown {
		t.Fatalf("an unreadable watch limit reported as known")
	}
	if len(v.Unreadable) != 1 || !strings.Contains(v.Unreadable[0], "max_user_watches") {
		t.Fatalf("Unreadable = %v, want it to name the limit", v.Unreadable)
	}

	// The queue limit has nothing to do with whether a watch fits, but it is
	// still one of the three numbers the answer is a claim about, so the answer
	// is not given. Being unable to read part of the budget and saying "fits"
	// anyway is how a tool starts guessing.
	lim = fullLimits(65536, 128)
	lim.Queue = limits.Value{Name: limits.MaxQueuedEvents, Problem: "no such file"}
	if v := Judge(target(testIno, testDev), scanOf(), lim); v.State != Unknown {
		t.Fatalf("state = %q with an unreadable queue limit, want unknown", v.State)
	}
}

func TestNoWatchRoomIsBlockedForTheLimitNotForAWatch(t *testing.T) {
	scan := scanOf(process(100, instance(4, watch(0x99, testDev))))
	v := Judge(target(testIno, testDev), scan, fullLimits(1, 128))
	if v.State != Blocked || v.Reason != ReasonNoWatch {
		t.Fatalf("state/reason = %q/%q, want blocked/no-watch-room", v.State, v.Reason)
	}
	if v.WatchLeft != 0 {
		t.Fatalf("WatchLeft = %d, want 0", v.WatchLeft)
	}
	if len(v.Hits) != 0 {
		t.Fatalf("blocked by the limit but reported hits: %v", v.Hits)
	}
	// Reverse: one more unit of room and the same scan fits again. A boundary
	// written with < instead of <= would leave this green and the report wrong.
	scan.Processes[0].Instances[0].Watches = nil
	if v := Judge(target(testIno, testDev), scan, fullLimits(1, 128)); v.State != Fits {
		t.Fatalf("state = %q with 1 of 1 left, want fits (%s)", v.State, v.Reason)
	}
}

// TestFullInstanceLimitBlocksOnlyWhenNobodyHoldsOne. A watch lives in an
// instance, and instances belong to one process. With no instance held and none
// available, no process of this UID can add the watch — even though the watch
// limit has room. With an instance already held, the same numbers fit.
func TestFullInstanceLimitBlocksOnlyWhenNobodyHoldsOne(t *testing.T) {
	none := scanOf()
	v := Judge(target(testIno, testDev), none, fullLimits(65536, 0))
	if v.State != Blocked || v.Reason != ReasonNoInst {
		t.Fatalf("state/reason = %q/%q, want blocked/no-instance-room", v.State, v.Reason)
	}

	held := scanOf(process(100, instance(4)))
	v = Judge(target(testIno, testDev), held, fullLimits(65536, 1))
	if v.State != Fits {
		t.Fatalf("state = %q with an instance already held, want fits (%s)", v.State, v.Reason)
	}
	if v.Caveat == "" {
		t.Fatalf("a full instance limit was not mentioned at all")
	}
}

// TestFitsIsOnlySaidWhenEverythingWasRead is the invariant behind the exit code:
// "fits" is exit 0, and exit 0 may not be printed next to a report that admits
// part of it was missing.
func TestFitsIsOnlySaidWhenEverythingWasRead(t *testing.T) {
	base := scanOf(process(100, instance(4, watch(0x99, testDev))))
	withGap := scanOf(process(100, instance(4, watch(0x99, testDev))))
	withGap.Gaps = []procscan.Gap{{PID: 999, Reason: "permission denied"}}
	withCut := scanOf(process(100, instance(4, watch(0x99, testDev))))
	withCut.Truncations = []procscan.Truncation{{Kind: procscan.KindDescriptors, PID: 100, Limit: 1}}
	blind := fullLimits(65536, 128)
	blind.Watch = limits.Value{Name: limits.MaxUserWatches, Problem: "gone"}

	cases := []struct {
		name string
		scan procscan.Result
		lim  limits.Limits
	}{
		{"complete", base, fullLimits(65536, 128)},
		{"gap", withGap, fullLimits(65536, 128)},
		{"truncated", withCut, fullLimits(65536, 128)},
		{"limit-unknown", base, blind},
	}
	for _, tc := range cases {
		v := Judge(target(testIno, testDev), tc.scan, tc.lim)
		if v.State != Fits {
			continue
		}
		if v.Gaps != 0 || v.Truncations != 0 || len(v.Unreadable) != 0 || !v.WatchKnown {
			t.Fatalf("%s: said fits while admitting an incomplete answer: %+v", tc.name, v)
		}
	}
}
