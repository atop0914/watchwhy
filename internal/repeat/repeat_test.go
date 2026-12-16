package repeat

import (
	"testing"

	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/pathfind"
	"github.com/atop0914/watchwhy/internal/procscan"
)

func proc(pid int, comm string, insts ...procscan.Instance) procscan.Process {
	return procscan.Process{PID: pid, RealUID: 4242, EffUID: 4242, Comm: comm, Instances: insts}
}

func inst(fd int, watches ...fdinfo.Watch) procscan.Instance {
	return procscan.Instance{FD: fd, Watches: watches}
}

func w(wd int, ino, dev uint64) fdinfo.Watch {
	return fdinfo.Watch{WD: wd, Ino: ino, SDev: dev, Mask: 0xfff}
}

func TestBuildEmptyScanIsZeroWatchesNotNilOrError(t *testing.T) {
	scan := procscan.Result{UID: 4242}
	rep := Build(scan, nil)
	if rep.Groups == nil {
		t.Fatalf("Groups is nil for an empty scan; a nil slice is easy to mistake for a missing answer")
	}
	if len(rep.Groups) != 0 || rep.Watches != 0 {
		t.Fatalf("empty scan produced %d group(s), %d watch(es); want 0 and 0", len(rep.Groups), rep.Watches)
	}

	// A process that exists but watches nothing is still not a group was well
	// as a scan with no process at all.
	scan = procscan.Result{UID: 4242, Processes: []procscan.Process{proc(100, "idle", inst(4))}}
	rep = Build(scan, nil)
	if len(rep.Groups) != 0 || rep.Watches != 0 {
		t.Fatalf("an empty instance produced %d group(s), %d watch(es); want 0 and 0", len(rep.Groups), rep.Watches)
	}
}

func TestBuildGroupsOneInodeAcrossProcessesAndInstances(t *testing.T) {
	// pid 100 has two instances watching inode 100; pid 200 has one. That is
	// three watches, three descriptors, two processes — not one watcher and not
	// one per fd number.
	scan := procscan.Result{UID: 4242, Processes: []procscan.Process{
		proc(100, "helper",
			inst(4, w(1, 100, 1)),
			inst(6, w(1, 100, 1)),
		),
		proc(200, "busy",
			inst(4, w(1, 100, 1), w(2, 200, 1)),
		),
	}}
	rep := Build(scan, nil)
	if rep.Watches != 4 {
		t.Fatalf("total watches = %d, want 4", rep.Watches)
	}
	if len(rep.Groups) != 2 {
		t.Fatalf("got %d groups, want 2:\n%+v", len(rep.Groups), rep.Groups)
	}

	g := rep.Groups[0]
	if g.Key.Dev != 1 || g.Key.Ino != 100 {
		t.Fatalf("first group is %+v, want dev 1 ino 100 (the most-watched inode)", g.Key)
	}
	if g.Watches != 3 || g.Instances != 3 || g.Processes != 2 {
		t.Fatalf("counts = %d watches / %d instances / %d processes, want 3 / 3 / 2", g.Watches, g.Instances, g.Processes)
	}
	wantHolders := []Holder{
		{PID: 100, FD: 4, WD: 1, Mask: 0xfff, Comm: "helper"},
		{PID: 100, FD: 6, WD: 1, Mask: 0xfff, Comm: "helper"},
		{PID: 200, FD: 4, WD: 1, Mask: 0xfff, Comm: "busy"},
	}
	if len(g.Holders) != len(wantHolders) {
		t.Fatalf("got %d holders, want %d", len(g.Holders), len(wantHolders))
	}
	for i, want := range wantHolders {
		if g.Holders[i] != want {
			t.Fatalf("holder %d = %+v, want %+v (ordered by pid, fd, wd)", i, g.Holders[i], want)
		}
	}

	// The second group holds the one other watch and must not inherit the
	// first group's counts.
	other := rep.Groups[1]
	if other.Key.Dev != 1 || other.Key.Ino != 200 {
		t.Fatalf("second group is %+v, want dev 1 ino 200", other.Key)
	}
	if other.Watches != 1 || other.Instances != 1 || other.Processes != 1 {
		t.Fatalf("other group counts = %d / %d / %d, want 1 / 1 / 1", other.Watches, other.Instances, other.Processes)
	}
}

func TestBuildReadsWatchCountRowsNotBareFdCounts(t *testing.T) {
	// Reverse of the two-communication case: two processes both number their
	// descriptor 4. Counting fd numbers as a set would say one instance; the
	// pair (pid, fd) says two.
	scan := procscan.Result{UID: 4242, Processes: []procscan.Process{
		proc(100, "a", inst(4, w(1, 7, 3))),
		proc(200, "b", inst(4, w(1, 7, 3))),
	}}
	rep := Build(scan, nil)
	if len(rep.Groups) != 1 {
		t.Fatalf("got %d groups, want 1", len(rep.Groups))
	}
	g := rep.Groups[0]
	if g.Instances == 1 {
		t.Fatalf("two processes sharing fd number 4 were counted as one instance: %+v", g)
	}
	if g.Instances != 2 || g.Processes != 2 || g.Watches != 2 {
		t.Fatalf("counts = %d / %d / %d, want 2 watches / 2 instances / 2 processes", g.Watches, g.Instances, g.Processes)
	}
}

func TestBuildDoesNotMergeSameInodeOnDifferentDevices(t *testing.T) {
	// Reverse: inode 100 exists on two filesystems. Same number is not the same
	// object; folding them together would report two watchers of this file
	// where there is one watch on each of two unrelated files.
	scan := procscan.Result{UID: 4242, Processes: []procscan.Process{
		proc(100, "a", inst(4, w(1, 100, 1))),
		proc(200, "b", inst(4, w(1, 100, 2))),
	}}
	rep := Build(scan, nil)
	if len(rep.Groups) != 2 {
		t.Fatalf("same inode number on two devices produced %d group(s), want 2 (the device is part of the key)", len(rep.Groups))
	}
	for _, g := range rep.Groups {
		if g.Watches != 1 || g.Instances != 1 || g.Processes != 1 {
			t.Fatalf("group %+v has merged counts; each device's inode is its own group", g)
		}
	}
	// Lower device number first among equal-weight groups.
	if rep.Groups[0].Key.Dev != 1 || rep.Groups[1].Key.Dev != 2 {
		t.Fatalf("group order = %v, %v; want dev 1 then dev 2", rep.Groups[0].Key, rep.Groups[1].Key)
	}
}

func TestBuildOrdersGroupsByWatchesThenProcessesThenKey(t *testing.T) {
	// Four groups with deliberately colliding watch counts and process counts.
	// Without a total order, Go's map iteration reshuffles them between runs.
	scan := procscan.Result{UID: 4242, Processes: []procscan.Process{
		// 2 watches, 2 processes, dev 9 ino 5
		proc(10, "a", inst(4, w(1, 5, 9))),
		proc(11, "b", inst(4, w(1, 5, 9))),
		// 2 watches, 1 process, dev 1 ino 9: two descriptors, because one
		// descriptor never prints the same inode twice.
		proc(12, "c", inst(4, w(1, 9, 1)), inst(5, w(1, 9, 1))),
		// 3 watches, 1 process, dev 5 ino 1
		proc(13, "d", inst(4, w(1, 1, 5)), inst(5, w(2, 1, 5)), inst(6, w(3, 1, 5))),
		// 1 watch, 1 process, dev 0 ino 1
		proc(14, "e", inst(4, w(1, 1, 0))),
	}}
	rep := Build(scan, nil)
	if len(rep.Groups) != 4 {
		t.Fatalf("got %d groups, want 4", len(rep.Groups))
	}
	type keyCounts struct {
		dev, ino       uint64
		watches, procs int
	}
	// Order: most watches first; among equal watches, most processes first;
	// then device and inode. The two 2-watch groups therefore put dev 9 ino 5
	// (2 processes) before dev 1 ino 9 (1 process): how many processes share
	// the watch is the reader's next question after how many watches exist.
	want := []keyCounts{
		{dev: 5, ino: 1, watches: 3, procs: 1},
		{dev: 9, ino: 5, watches: 2, procs: 2},
		{dev: 1, ino: 9, watches: 2, procs: 1},
		{dev: 0, ino: 1, watches: 1, procs: 1},
	}
	for i, w := range want {
		g := rep.Groups[i]
		if g.Key.Dev != w.dev || g.Key.Ino != w.ino || g.Watches != w.watches || g.Processes != w.procs {
			t.Fatalf("group %d = dev %d ino %d (%d watches, %d processes), want dev %d ino %d (%d, %d)",
				i, g.Key.Dev, g.Key.Ino, g.Watches, g.Processes, w.dev, w.ino, w.watches, w.procs)
		}
	}
	// Stability: repeated builds over the same input agree.
	first := rep.Groups
	for n := 0; n < 20; n++ {
		again := Build(scan, nil).Groups
		for i := range first {
			if again[i].Key != first[i].Key {
				t.Fatalf("run %d reordered group %d: %+v vs %+v", n, i, again[i].Key, first[i].Key)
			}
		}
	}
}

func TestBuildAttachesPathAnswersByDeviceAndInode(t *testing.T) {
	scan := procscan.Result{UID: 4242, Processes: []procscan.Process{
		proc(100, "a", inst(4, w(1, 100, 1), w(2, 100, 2))),
	}}
	answers := []pathfind.Answer{
		{
			Key:   procscan.Key{Dev: 1, Ino: 100},
			Names: []procscan.Found{{Path: "/tmp/a", Evidence: procscan.EvidenceDirect}},
		},
		{
			Key:   procscan.Key{Dev: 2, Ino: 100},
			Names: []procscan.Found{{Path: "/tmp/b", Evidence: procscan.EvidenceResolved}},
		},
		{
			Key:   procscan.Key{Dev: 1, Ino: 999},
			Names: []procscan.Found{{Path: "/tmp/elsewhere", Evidence: procscan.EvidenceDirect}},
		},
	}
	rep := Build(scan, answers)
	if len(rep.Groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(rep.Groups))
	}
	// Both groups have the same inode number; the answer must follow the
	// device too, or the two names swap (or one inode gets a name that belongs
	// to another filesystem).
	got := map[uint64]string{}
	for _, g := range rep.Groups {
		if g.Answer == nil {
			t.Fatalf("group %+v has no answer attached", g.Key)
		}
		if g.Answer.Key != g.Key {
			t.Fatalf("group %+v got the answer for %+v", g.Key, g.Answer.Key)
		}
		if len(g.Answer.Names) != 1 {
			t.Fatalf("group %+v got %d names, want 1", g.Key, len(g.Answer.Names))
		}
		got[g.Key.Dev] = g.Answer.Names[0].Path
	}
	if got[1] != "/tmp/a" || got[2] != "/tmp/b" {
		t.Fatalf("names by device = %v, want dev 1 -> /tmp/a and dev 2 -> /tmp/b", got)
	}

	// Reverse: an inode with no answer stays nil rather than borrowing a
	// neighbour's answer.
	rep = Build(scan, answers[:1])
	for _, g := range rep.Groups {
		if g.Key.Dev == 2 && g.Answer != nil {
			t.Fatalf("group %+v borrowed answer %+v", g.Key, g.Answer)
		}
		if g.Key.Dev == 1 && g.Answer == nil {
			t.Fatalf("group %+v lost its answer", g.Key)
		}
	}
}
