package jsonreport

import (
	"testing"

	"github.com/atop0914/watchwhy/internal/env"
	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/pathfind"
	"github.com/atop0914/watchwhy/internal/probe"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/repeat"
	"github.com/atop0914/watchwhy/internal/want"
)

var benchReport Report

// benchInput is one whole measurement with every section requested: three
// processes (two holders, one idle), a -min-watches view that hides one holder,
// a blocked -want with a refused probe, a -paths walk with findings and a
// -by-path group. Building all sections together is what the command does for
// `-json -want ... -probe -paths -by-path -min-watches ...`, so the benchmark
// covers every allocation path of Build rather than only the empty document.
func benchInput() Input {
	const uid = 4242
	watch := func(ino uint64) []fdinfo.Watch {
		return []fdinfo.Watch{{WD: 1, Ino: ino, SDev: 0x4f, Mask: 0xfff}}
	}
	holder := procscan.Process{
		PID: 100, RealUID: uid, EffUID: uid, Comm: "holder",
		Instances: []procscan.Instance{
			{FD: 4, Watches: watch(100)},
			{FD: 5, Watches: watch(100)},
		},
	}
	second := procscan.Process{
		PID: 101, RealUID: uid, EffUID: uid, Comm: "repeat",
		Instances: []procscan.Instance{{FD: 4, Watches: watch(100)}},
	}
	idle := procscan.Process{PID: 102, RealUID: uid, EffUID: uid, Comm: "idle"}
	scan := procscan.Result{
		Root: "/proc", UID: uid, ProcSeen: 3,
		Processes: []procscan.Process{holder, second, idle},
	}
	holders := []procscan.Process{holder, second}
	shown := []procscan.Process{holder}

	lim := limits.Limits{
		Dir:   "/proc/sys/fs/inotify",
		Watch: limits.Value{Name: limits.MaxUserWatches, Number: 1048576, Known: true},
		Inst:  limits.Value{Name: limits.MaxUserInstances, Number: 8192, Known: true},
		Queue: limits.Value{Name: limits.MaxQueuedEvents, Number: 16384, Known: true},
	}
	target := procscan.Target{Path: "/data/watched.txt", Dev: 0x4f, Ino: 100}
	verdict := want.Verdict{
		Target: target, UID: uid, State: want.Blocked, Reason: want.ReasonWatched,
		Hits:       []want.Hit{{PID: 100, FD: 4, WD: 1, Mask: 0xfff, Comm: "holder"}},
		WatchLimit: 1048576, WatchLeft: 1048573, WatchKnown: true,
		InstLimit: 8192, InstLeft: 8189, InstKnown: true,
	}
	verdict = want.ApplyProbe(verdict, probe.Result{
		Outcome: probe.Refused, Call: probe.CallAdd, Errno: 28, Reason: probe.ReasonWatchLimit,
	})

	key := procscan.Key{Dev: 0x4f, Ino: 100}
	answer := pathfind.Answer{
		Key: key,
		Names: []procscan.Found{
			{Path: "/data/watched.txt", Evidence: procscan.EvidenceDirect},
			{Path: "/data/alias.txt", Evidence: procscan.EvidenceResolved},
		},
		Denied: 1,
		More:   true,
	}
	walk := procscan.Walk{
		Roots:      []string{"/data"},
		Entries:    3,
		Limit:      200000,
		StoppedAll: true,
	}
	group := repeat.Group{
		Key:       key,
		Watches:   3,
		Instances: 3,
		Processes: 2,
		Holders: []repeat.Holder{
			{PID: 100, FD: 4, WD: 1, Mask: 0xfff, Comm: "holder"},
			{PID: 100, FD: 5, WD: 1, Mask: 0xfff, Comm: "holder"},
			{PID: 101, FD: 4, WD: 1, Mask: 0xfff, Comm: "repeat"},
		},
		Answer: &answer,
	}
	return Input{
		Limits:  lim,
		Mount:   env.MountNS{State: env.Same, SelfIno: 4026532221, Pid1Ino: 4026532221},
		Write:   limits.WriteAccess{State: limits.Writable},
		User:    env.JudgeUIDMap("0 0 4294967295\n", nil),
		Scope:   "shared by uid, across containers",
		Scan:    scan,
		Holders: holders,
		Shown:   shown,
		Hidden:  1,
		Want:    &verdict,
		Paths:   &PathInput{Answers: []pathfind.Answer{answer}, Walk: walk},
		ByPath:  &repeat.Report{Groups: []repeat.Group{group}, Watches: 3},
	}
}

// BenchmarkBuild measures turning one full measurement into the JSON document.
// The precondition asserts the sections are really populated and the counts
// survived the conversion; every iteration re-checks a few of them so a Build
// that returned early or dropped a section cannot look fast.
func BenchmarkBuild(b *testing.B) {
	in := benchInput()
	rep := Build(in)
	if rep.SchemaVersion != SchemaVersion {
		b.Fatalf("precondition: schema version %d", rep.SchemaVersion)
	}
	if rep.Want == nil || rep.Paths == nil || rep.ByPath == nil {
		b.Fatalf("precondition: requested sections were dropped: want=%v paths=%v by_path=%v",
			rep.Want != nil, rep.Paths != nil, rep.ByPath != nil)
	}
	if rep.Ledger.WatchesInUse != 3 || rep.Ledger.InstancesInUse != 3 || len(rep.Ledger.Holders) != 1 || rep.Ledger.HoldersHidden != 1 {
		b.Fatalf("precondition: ledger view is wrong: %+v", rep.Ledger)
	}
	if rep.Headroom.WatchesLeft == nil || *rep.Headroom.WatchesLeft != 1048573 {
		b.Fatalf("precondition: headroom is wrong: %+v", rep.Headroom)
	}
	if len(rep.Want.Hits) != 1 || rep.Want.Probe == nil {
		b.Fatalf("precondition: want section is empty: %+v", rep.Want)
	}
	if rep.Paths.Walk == nil || len(rep.Paths.Answers) != 1 || len(rep.Paths.Answers[0].Names) != 2 {
		b.Fatalf("precondition: paths section is empty: %+v", rep.Paths)
	}
	if len(rep.ByPath.Groups) != 1 || len(rep.ByPath.Groups[0].Holders) != 3 {
		b.Fatalf("precondition: by_path section is empty: %+v", rep.ByPath)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got := Build(in)
		if got.Want == nil || got.ByPath == nil || got.Ledger.WatchesInUse != 3 {
			b.Fatalf("Build dropped a section on iteration %d", i)
		}
		benchReport = got
	}
}
