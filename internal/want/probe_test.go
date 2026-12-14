package want

import (
	"strings"
	"syscall"
	"testing"

	"github.com/atop0914/watchwhy/internal/probe"
)

// verdictOf builds the shape Judge would have produced, without a scan: the
// probe rule is about verdicts, and a fixture scan would add noise to every
// case without adding a case.
func verdictOf(state State, reason Reason) Verdict {
	return Verdict{UID: 1000, State: state, Reason: reason, WatchLimit: 65536, WatchLeft: 5000, WatchKnown: true}
}

func TestGrantedProbeConfirmsAFitAndRetiresTheCaveatItFalsified(t *testing.T) {
	v := verdictOf(Fits, "")
	v.Caveat = "the instance limit is full, so only a process of this uid that already holds an instance can add this watch"
	got := ApplyProbe(v, probe.Result{Outcome: probe.Granted})
	if got.State != Fits {
		t.Fatalf("state = %q, want fits", got.State)
	}
	if got.Caveat != "" {
		t.Fatalf("the caveat survived a probe that disproved it: %q", got.Caveat)
	}
	if got.Probe == nil || got.Probe.Outcome != probe.Granted {
		t.Fatalf("the verdict does not carry the trial it made: %+v", got.Probe)
	}
	// The caveat going away is a claim that something room-wise changed, and
	// the report has to say what.
	if !strings.Contains(got.Probe.Note, "released") {
		t.Fatalf("the note does not explain why a full instance limit let one open: %q", got.Probe.Note)
	}
}

// TestGrantedProbeNeverTurnsBlockedIntoFits is the direction rule, and it is
// not theoretical: inotify_add_watch on an already-watched inode succeeds and
// hands back the same watch descriptor. A probe that read a grant as "nobody
// watches this" would turn the tool's central answer into a lie.
func TestGrantedProbeNeverTurnsBlockedIntoFits(t *testing.T) {
	got := ApplyProbe(verdictOf(Blocked, ReasonWatched), probe.Result{Outcome: probe.Granted})
	if got.State != Blocked {
		t.Fatalf("state = %q, want blocked: a fresh instance can watch an inode somebody else holds", got.State)
	}
	if got.Reason != ReasonWatched {
		t.Fatalf("reason = %q, want the hit to survive: %q", got.Reason, ReasonWatched)
	}
	if !strings.Contains(got.Probe.Note, "who holds") {
		t.Fatalf("the note does not say what a grant cannot answer: %q", got.Probe.Note)
	}
}

// TestGrantedProbeNeverTurnsUnknownIntoFits: the gap is about processes we could
// not read, and opening our own instance says nothing about them.
func TestGrantedProbeNeverTurnsUnknownIntoFits(t *testing.T) {
	v := verdictOf(Unknown, ReasonGaps)
	v.Gaps = 2
	got := ApplyProbe(v, probe.Result{Outcome: probe.Granted})
	if got.State != Unknown {
		t.Fatalf("state = %q, want unknown with two unreadable processes", got.State)
	}
	if got.Reason != ReasonGaps {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonGaps)
	}
	if got.Probe.Note == "" {
		t.Fatalf("unknown and granted are printed together and need a sentence explaining why they are not a contradiction")
	}
}

// TestRefusedOnTheWatchLimitBlocksAFit: ENOSPC from a real call is the only
// evidence allowed to overturn a ledger that said there was room.
func TestRefusedOnTheWatchLimitBlocksAFit(t *testing.T) {
	got := ApplyProbe(verdictOf(Fits, ""), probe.Result{
		Outcome: probe.Refused, Call: probe.CallAdd, Errno: syscall.ENOSPC, Reason: probe.ReasonWatchLimit,
	})
	if got.State != Blocked {
		t.Fatalf("state = %q, want blocked: the kernel refused this exact watch", got.State)
	}
	if got.Reason != ReasonProbeRefused {
		t.Fatalf("reason = %q, want %q: a refusal is not the same claim as a spent ledger", got.Reason, ReasonProbeRefused)
	}
	// The account still says there was room, so the report must not silently
	// drop either half.
	if got.WatchLeft != 5000 {
		t.Fatalf("the probe changed the ledger it was compared against: %d left", got.WatchLeft)
	}
}

func TestRefusedOnTheWatchLimitBeatsAStoppedWalk(t *testing.T) {
	v := verdictOf(Unknown, ReasonStopped)
	v.Truncations = 1
	got := ApplyProbe(v, probe.Result{
		Outcome: probe.Refused, Call: probe.CallAdd, Errno: syscall.ENOSPC, Reason: probe.ReasonWatchLimit,
	})
	if got.State != Blocked {
		t.Fatalf("state = %q, want blocked: a lower-bound holder set cannot make a refused watch fit", got.State)
	}
	if !strings.Contains(got.Probe.Note, "never read") {
		t.Fatalf("the note does not explain why the budget stop stopped mattering: %q", got.Probe.Note)
	}
}

// TestRefusedForPermissionIsNotABlocked is the reverse of the merge that this
// project exists to prevent: a permission error is "we were not allowed to
// ask", and rendering it as "somebody is holding the budget" sends the reader
// to change a sysctl they cannot change.
func TestRefusedForPermissionIsNotABlocked(t *testing.T) {
	got := ApplyProbe(verdictOf(Fits, ""), probe.Result{
		Outcome: probe.Refused, Call: probe.CallAdd, Errno: syscall.EACCES, Reason: probe.ReasonPermission,
	})
	if got.State != Fits {
		t.Fatalf("state = %q, want fits: a permission refusal says nothing about the budget", got.State)
	}
	if !strings.Contains(got.Probe.Note, "not a statement about the budget") {
		t.Fatalf("the note does not disclaim the refusal: %q", got.Probe.Note)
	}
	if !strings.Contains(got.Probe.Note, "EACCES") {
		t.Fatalf("the note does not name the errno the reader has to look up: %q", got.Probe.Note)
	}
}

// TestNoEvidenceIsNeverBlocked: an instance we could not open is the case most
// likely to be rounded up into "it does not fit", and rounding it up is what
// makes a tool like this untrustworthy.
func TestNoEvidenceIsNeverBlocked(t *testing.T) {
	got := ApplyProbe(verdictOf(Fits, ""), probe.Result{
		Outcome: probe.NoEvidence, Call: probe.CallInit, Errno: syscall.EMFILE, Reason: probe.ReasonInstanceLimit,
	})
	if got.State != Fits {
		t.Fatalf("state = %q, want fits: no instance means no trial, not a refusal", got.State)
	}
	if !strings.Contains(got.Probe.Note, "did not happen") {
		t.Fatalf("the note does not say the trial never happened: %q", got.Probe.Note)
	}
	// A blocked verdict must survive an unperformed trial untouched as well.
	blocked := ApplyProbe(verdictOf(Blocked, ReasonWatched), probe.Result{
		Outcome: probe.NoEvidence, Call: probe.CallInit, Errno: syscall.EMFILE, Reason: probe.ReasonInstanceLimit,
	})
	if blocked.State != Blocked || blocked.Reason != ReasonWatched {
		t.Fatalf("an unperformed trial moved a measured verdict: %q/%q", blocked.State, blocked.Reason)
	}
}

// TestGrantedAgainstASpentLedgerSaysTheLedgerIsASnapshot: the kernel granted a
// watch while the account said none could be added. Both are true about
// different moments, and a report may not print one and drop the other.
func TestGrantedAgainstASpentLedgerSaysTheLedgerIsASnapshot(t *testing.T) {
	spent := verdictOf(Blocked, ReasonNoWatch)
	got := ApplyProbe(spent, probe.Result{Outcome: probe.Granted})
	if got.State != Blocked {
		t.Fatalf("state = %q, want blocked: blocked never becomes fits", got.State)
	}
	if !strings.Contains(got.Probe.Note, "snapshot") {
		t.Fatalf("the note does not say the totals are a snapshot: %q", got.Probe.Note)
	}
	// Reverse: an unprobed verdict has no note to explain away.
	if plain := verdictOf(Blocked, ReasonNoWatch); plain.Probe != nil {
		t.Fatalf("a verdict that ran no probe carries one: %+v", plain.Probe)
	}
	// The instance-room branch says "instance", not "watch": the reader is
	// being told which file to look at.
	if inst := ApplyProbe(verdictOf(Blocked, ReasonNoInst), probe.Result{Outcome: probe.Granted}); !strings.Contains(inst.Probe.Note, "instance room") {
		t.Fatalf("the note names the wrong budget: %q", inst.Probe.Note)
	}
}
