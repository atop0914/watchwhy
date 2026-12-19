package repeat

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/procscan"
)

// rowKey identifies one watch row of the generated scan. A real kernel never
// prints the same (pid, fd, wd) twice — wd is allocated per instance — so the
// generator keeps wd and fd unique within an instance and (pid, fd) unique
// within a process, exactly the shape /proc presents.
type rowKey struct {
	Dev, Ino uint64
	PID, FD  int
	WD       int
	Mask     uint32
}

func holderBefore(a, b Holder) bool {
	if a.PID != b.PID {
		return a.PID < b.PID
	}
	if a.FD != b.FD {
		return a.FD < b.FD
	}
	return a.WD < b.WD
}

func groupBefore(a, b Group) bool {
	if a.Watches != b.Watches {
		return a.Watches > b.Watches
	}
	if a.Processes != b.Processes {
		return a.Processes > b.Processes
	}
	if a.Key.Dev != b.Key.Dev {
		return a.Key.Dev < b.Key.Dev
	}
	return a.Key.Ino < b.Key.Ino
}

// TestBuildGroupCountsHoldForRandomScans checks the invariants of Build on
// generated scans instead of hand-picked ones. The generator deliberately
// collides inode numbers across devices, repeats one (device, inode) across
// processes and across two instances of one process, and lets different
// processes share an fd number — the three shapes that make a naive count
// wrong. Every watch row that goes in must appear in exactly one group with
// the same pid/fd/wd/mask, group counts must equal the distinct sets they
// name, total watches must equal both the input row count and the sum of the
// groups, and both sort orders must hold.
func TestBuildGroupCountsHoldForRandomScans(t *testing.T) {
	devs := []uint64{0x4f, 0x102000c1, 0xffffffff}
	inos := []uint64{1, 2, 3, 0xdead}
	rng := rand.New(rand.NewSource(20261219))

	for iter := 0; iter < 300; iter++ {
		var scan procscan.Result
		scan.UID = 4242
		want := make(map[rowKey]int)
		totalRows := 0
		pidBase := 100 + 10*rng.Intn(3)
		procCount := rng.Intn(6)
		for pi := 0; pi < procCount; pi++ {
			pid := pidBase + pi
			p := procscan.Process{PID: pid, RealUID: 4242, EffUID: 4242, Comm: fmt.Sprintf("p%d", pid)}
			instCount := rng.Intn(4)
			for ii := 0; ii < instCount; ii++ {
				fd := 3 + ii
				inst := procscan.Instance{FD: fd}
				watchCount := rng.Intn(4)
				for wi := 0; wi < watchCount; wi++ {
					dev := devs[rng.Intn(len(devs))]
					ino := inos[rng.Intn(len(inos))]
					wd := wi + 1
					mask := uint32(rng.Intn(16))
					inst.Watches = append(inst.Watches, fdinfo.Watch{
						WD: wd, Ino: ino, SDev: dev, Mask: mask,
					})
					want[rowKey{Dev: dev, Ino: ino, PID: pid, FD: fd, WD: wd, Mask: mask}]++
					totalRows++
				}
				p.Instances = append(p.Instances, inst)
			}
			scan.Processes = append(scan.Processes, p)
		}

		rep := Build(scan, nil)
		if rep.Groups == nil {
			t.Fatalf("iter %d: Groups is nil; an empty group list must not be mistaken for a missing answer", iter)
		}
		if rep.Watches != totalRows {
			t.Fatalf("iter %d: Report.Watches = %d, want the %d input rows", iter, rep.Watches, totalRows)
		}
		wantGroups := make(map[procscan.Key]bool)
		for rk := range want {
			wantGroups[procscan.Key{Dev: rk.Dev, Ino: rk.Ino}] = true
		}
		if len(rep.Groups) != len(wantGroups) {
			t.Fatalf("iter %d: %d group(s), want one per distinct (device, inode) pair = %d", iter, len(rep.Groups), len(wantGroups))
		}

		got := make(map[rowKey]int)
		seenGroup := make(map[procscan.Key]bool, len(rep.Groups))
		total := 0
		for gi, g := range rep.Groups {
			if seenGroup[g.Key] {
				t.Fatalf("iter %d: group key %+v appears twice", iter, g.Key)
			}
			seenGroup[g.Key] = true
			if g.Answer != nil {
				t.Fatalf("iter %d: group %+v got an answer with no path answers supplied", iter, g.Key)
			}
			if g.Watches != len(g.Holders) || g.Watches == 0 {
				t.Fatalf("iter %d: group %+v has Watches %d and %d holder(s)", iter, g.Key, g.Watches, len(g.Holders))
			}
			if gi > 0 && !groupBefore(rep.Groups[gi-1], g) {
				t.Fatalf("iter %d: groups %d and %d out of order (%d watchers/%d processes vs %d/%d)",
					iter, gi-1, gi,
					rep.Groups[gi-1].Watches, rep.Groups[gi-1].Processes, g.Watches, g.Processes)
			}
			instSeen := make(map[[2]int]bool)
			procSeen := make(map[int]bool)
			for hi, h := range g.Holders {
				if hi > 0 && !holderBefore(g.Holders[hi-1], h) {
					t.Fatalf("iter %d: group %+v holders %d and %d are not ordered by pid, fd, wd", iter, g.Key, hi-1, hi)
				}
				instSeen[[2]int{h.PID, h.FD}] = true
				procSeen[h.PID] = true
				got[rowKey{Dev: g.Key.Dev, Ino: g.Key.Ino, PID: h.PID, FD: h.FD, WD: h.WD, Mask: h.Mask}]++
			}
			if g.Instances != len(instSeen) {
				t.Fatalf("iter %d: group %+v Instances = %d, want %d distinct (pid, fd)", iter, g.Key, g.Instances, len(instSeen))
			}
			if g.Processes != len(procSeen) {
				t.Fatalf("iter %d: group %+v Processes = %d, want %d distinct pid(s)", iter, g.Key, g.Processes, len(procSeen))
			}
			if g.Instances < 1 || g.Instances > g.Watches || g.Processes < 1 || g.Processes > g.Instances {
				t.Fatalf("iter %d: group %+v counts violate 1 <= processes(%d) <= instances(%d) <= watches(%d)",
					iter, g.Key, g.Processes, g.Instances, g.Watches)
			}
			total += g.Watches
		}
		if total != totalRows {
			t.Fatalf("iter %d: group watch counts sum to %d, want %d", iter, total, totalRows)
		}
		if len(got) != len(want) {
			t.Fatalf("iter %d: groups hold %d distinct row(s), input had %d", iter, len(got), len(want))
		}
		for rk, n := range want {
			if got[rk] != n {
				t.Fatalf("iter %d: row %+v appears %d time(s), want %d (invented, dropped or moved to another key)", iter, rk, got[rk], n)
			}
		}
	}
}
