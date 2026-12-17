package jsonreport

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/repeat"
)

func mustJSON(t *testing.T, r Report) string {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// TestBuildUnreadableLimitIsNullAndReadableZeroIsZero pins the centre of the
// contract in one document: both limits are measured facts, and they must not
// encode the same way.
func TestBuildUnreadableLimitIsNullAndReadableZeroIsZero(t *testing.T) {
	lim := limits.Limits{
		Dir:   "/proc/sys/fs/inotify",
		Watch: limits.Value{Name: limits.MaxUserWatches, Number: 0, Known: true},
		Inst:  limits.Value{Name: limits.MaxUserInstances, Problem: "missing file"},
		Queue: limits.Value{Name: limits.MaxQueuedEvents, Number: 16384, Known: true},
	}
	rep := Build(Input{Limits: lim})
	raw := mustJSON(t, rep)

	if rep.Limits.MaxUserWatches.Value == nil || *rep.Limits.MaxUserWatches.Value != 0 {
		t.Fatalf("a readable zero limit must be the number 0: %+v", rep.Limits.MaxUserWatches)
	}
	if rep.Limits.MaxUserWatches.Error != nil {
		t.Fatalf("a readable limit must not carry an error: %+v", rep.Limits.MaxUserWatches)
	}
	if rep.Limits.MaxUserInstances.Value != nil {
		t.Fatalf("an unreadable limit must not carry a number: %+v", rep.Limits.MaxUserInstances)
	}
	if rep.Limits.MaxUserInstances.Error == nil || *rep.Limits.MaxUserInstances.Error != "missing file" {
		t.Fatalf("an unreadable limit must carry the reason: %+v", rep.Limits.MaxUserInstances)
	}
	if !strings.Contains(raw, `"max_user_watches":{"value":0,"error":null}`) {
		t.Fatalf("readable zero did not encode as a number:\n%s", raw)
	}
	if !strings.Contains(raw, `"max_user_instances":{"value":null,"error":"missing file"}`) {
		t.Fatalf("unreadable limit did not encode as null + error:\n%s", raw)
	}
	// Headroom follows its limit: unknown left is null, a zero limit has a
	// real left of 0.
	if rep.Headroom.WatchesLeft == nil || *rep.Headroom.WatchesLeft != 0 {
		t.Fatalf("headroom for a readable zero limit should be 0, got %v", rep.Headroom.WatchesLeft)
	}
	if rep.Headroom.InstancesLeft != nil {
		t.Fatalf("headroom for an unreadable limit must be null, got %v", *rep.Headroom.InstancesLeft)
	}

	// An unreadable limit with no kernel text behind it still says why it has
	// no value: the reason is never an empty string.
	silent := Build(Input{Limits: limits.Limits{
		Inst: limits.Value{Name: limits.MaxUserInstances, Known: false},
	}})
	if silent.Limits.MaxUserInstances.Value != nil {
		t.Fatalf("unknown limit without text must not carry a number: %+v", silent.Limits.MaxUserInstances)
	}
	if silent.Limits.MaxUserInstances.Error == nil || *silent.Limits.MaxUserInstances.Error == "" {
		t.Fatalf("unknown limit without text must carry a fallback reason: %+v", silent.Limits.MaxUserInstances)
	}
}

// TestBuildZeroScanListsAreArraysAndUnrequestedSectionsAreNull is the second
// half of the contract: [] is a measurement of emptiness while null is "not
// asked", and the two must not be produced by the same Go zero value.
func TestBuildZeroScanListsAreArraysAndUnrequestedSectionsAreNull(t *testing.T) {
	rep := Build(Input{})
	raw := mustJSON(t, rep)

	for _, want := range []string{
		`"schema_version":1`,
		`"holders":[]`, `"gaps":[]`, `"truncations":[]`, `"identity":[]`,
		`"want":null`, `"paths":null`, `"by_path":null`,
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("zero scan: missing %s in\n%s", want, raw)
		}
	}
	if rep.Ledger.Holders == nil || rep.Ledger.Gaps == nil || rep.Ledger.Truncations == nil || rep.Ledger.Identity == nil {
		t.Fatalf("empty lists must be non-nil slices: %+v", rep.Ledger)
	}

	// -paths requested with nothing to resolve: the answer list is measured
	// empty, but the walk is null because no search ran.
	withPaths := Build(Input{Paths: &PathInput{Empty: true}})
	praw := mustJSON(t, withPaths)
	if !strings.Contains(praw, `"answers":[]`) || !strings.Contains(praw, `"walk":null`) {
		t.Fatalf("-paths with nothing to resolve should be [] answers and a null walk:\n%s", praw)
	}
	if withPaths.Paths == nil || withPaths.Paths.Answers == nil {
		t.Fatalf("requested paths must be non-nil with a non-nil answer slice")
	}

	// -by-path requested with no groups: an empty group list, not null.
	withGroups := Build(Input{ByPath: &repeat.Report{}})
	rawGroups := mustJSON(t, withGroups)
	if !strings.Contains(rawGroups, `"groups":[]`) || withGroups.ByPath == nil || withGroups.ByPath.Groups == nil {
		t.Fatalf("empty by-path groups must be []:\n%s", rawGroups)
	}
}

// TestBuildMinWatchesOnlyFiltersListedHolders: the view flag changes the
// listed rows and nothing else; the hidden count is the disclosure.
func TestBuildMinWatchesOnlyFiltersListedHolders(t *testing.T) {
	proc := procscan.Process{
		PID: 100, RealUID: 4242, EffUID: 4242, Comm: "helper",
		Instances: []procscan.Instance{{FD: 4}},
	}
	scan := procscan.Result{UID: 4242, Processes: []procscan.Process{proc}}
	rep := Build(Input{Scan: scan, Holders: []procscan.Process{proc}, Shown: nil, Hidden: 1})
	if rep.Ledger.WatchesInUse != 0 || rep.Ledger.InstancesInUse != 1 {
		t.Fatalf("totals must stay whole-scan: %+v", rep.Ledger)
	}
	if rep.Ledger.Holders == nil || len(rep.Ledger.Holders) != 0 {
		t.Fatalf("filtered holders must be an empty list, got %#v", rep.Ledger.Holders)
	}
	if rep.Ledger.HoldersHidden != 1 {
		t.Fatalf("hidden rows must be disclosed: %+v", rep.Ledger)
	}
	if rep.Ledger.OtherProcesses != 0 {
		t.Fatalf("other_processes is about holders, not about the filter: %+v", rep.Ledger)
	}
}

// TestBuildIsDeterministic: the same measurements marshal byte-for-byte the
// same way every time.
func TestBuildIsDeterministic(t *testing.T) {
	in := Input{
		Scan:   procscan.Result{UID: 4242, Processes: []procscan.Process{{PID: 7, Instances: []procscan.Instance{{FD: 3}}}}},
		ByPath: &repeat.Report{},
		Paths:  &PathInput{Empty: true},
	}
	a := mustJSON(t, Build(in))
	b := mustJSON(t, Build(in))
	if a != b {
		t.Fatalf("two builds differ:\n%s\n%s", a, b)
	}
}
