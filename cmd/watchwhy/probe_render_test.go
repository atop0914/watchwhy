//go:build linux

package main

import (
	"strings"
	"syscall"
	"testing"

	"github.com/atop0914/watchwhy/internal/probe"
	"github.com/atop0914/watchwhy/internal/want"
)

// refusedVerdict is the shape the command produces when a real add_watch comes
// back with ENOSPC. A real refusal of that kind cannot be produced on this
// machine (the watch limit is a million and /proc/sys is read-only), so the
// sentence it prints is asserted here instead of being left to a machine that
// may never be in that state.
func refusedVerdict(left int) want.Verdict {
	return want.Verdict{
		UID: 0, State: want.Blocked, Reason: want.ReasonProbeRefused,
		WatchKnown: true, WatchLimit: 65536, WatchLeft: left,
		Probe: &want.Probe{Result: probe.Result{
			Outcome: probe.Refused, Call: probe.CallAdd, Errno: syscall.ENOSPC, Reason: probe.ReasonWatchLimit,
		}},
	}
}

func TestProbeRefusalSentenceNamesTheErrnoAndTheDisagreement(t *testing.T) {
	got := verdictSentence(refusedVerdict(12))
	if !strings.Contains(got, "ENOSPC") {
		t.Fatalf("the sentence does not name the errno the reader has to look up: %q", got)
	}
	// The account still shows room, and the kernel refused anyway: a sentence
	// that printed only one of the two would look like the other never existed.
	if !strings.Contains(got, "12 left") {
		t.Fatalf("the sentence hides the room the ledger still shows: %q", got)
	}
	// Reverse: this reason is not the ledger's claim about a spent limit.
	if strings.Contains(got, "the watch limit for uid") {
		t.Fatalf("a refusal was worded as the ledger's own conclusion: %q", got)
	}
}

// TestProbeLedgerGapSpeaksOnlyWhenTheAccountDisagrees: the half-sentence exists
// to point at a contradiction, and printing it when there is none would invent
// one.
func TestProbeLedgerGapSpeaksOnlyWhenTheAccountDisagrees(t *testing.T) {
	if got := probeLedgerGap(refusedVerdict(12)); !strings.Contains(got, "still shows 12 left") {
		t.Fatalf("no contradiction was disclosed although the account shows room: %q", got)
	}
	if got := probeLedgerGap(refusedVerdict(0)); got != "" {
		t.Fatalf("the account agrees that nothing is left, and the sentence still claims a disagreement: %q", got)
	}
	unknown := refusedVerdict(12)
	unknown.WatchKnown = false
	if got := probeLedgerGap(unknown); got != "" {
		t.Fatalf("an unreadable limit cannot disagree with anything, and the sentence says it does: %q", got)
	}
}

// TestRefusalSentencesAreAllDifferent is the reverse of a merge that would be
// invisible: four refusals printed with two sentences would look like a report
// that had classified them, while telling the reader the same thing twice.
func TestRefusalSentencesAreAllDifferent(t *testing.T) {
	reasons := []probe.Reason{
		probe.ReasonWatchLimit,
		probe.ReasonPermission,
		probe.ReasonPathGone,
		probe.ReasonNotDir,
		probe.ReasonOther,
	}
	seen := map[string]probe.Reason{}
	for _, r := range reasons {
		line := refusalMeaning(r)
		if line == "" {
			t.Fatalf("%q has no sentence", r)
		}
		if prev, dup := seen[line]; dup {
			t.Fatalf("%q and %q share the sentence %q", r, prev, line)
		}
		seen[line] = r
	}
	// The one distinction that carries the feature: only the watch limit may
	// sound like a budget verdict. A permission refusal that reads like one
	// sends the reader to a sysctl that is not the problem.
	if !strings.Contains(refusalMeaning(probe.ReasonWatchLimit), "watch limit is spent") {
		t.Fatalf("the ENOSPC sentence does not say the limit is spent")
	}
	if strings.Contains(refusalMeaning(probe.ReasonPermission), "spent") {
		t.Fatalf("a permission refusal is worded as a spent limit: %q", refusalMeaning(probe.ReasonPermission))
	}
}

// TestNoEvidenceSentencesKeepTheTwoLimitsApart: EMFILE and ENFILE are two
// different files, and a report that named max_user_instances for a full file
// table would be confidently wrong.
func TestNoEvidenceSentencesKeepTheTwoLimitsApart(t *testing.T) {
	inst := noEvidenceMeaning(probe.ReasonInstanceLimit)
	sys := noEvidenceMeaning(probe.ReasonSystemFD)
	if inst == sys {
		t.Fatalf("the machine's file table and the uid's instance limit share a sentence: %q", inst)
	}
	if !strings.Contains(inst, "max_user_instances") {
		t.Fatalf("the instance-limit sentence does not name the file to look at: %q", inst)
	}
	// The file-table sentence names max_user_instances only to rule it out —
	// which is the point of printing it, so the assertion is about the
	// disclaimer, not about the absence of the filename.
	if !strings.Contains(sys, "not this uid") {
		t.Fatalf("the file-table sentence does not rule out the inotify budget: %q", sys)
	}
	// Both must be phrased as "nothing was asked", never as a refusal.
	for _, line := range []string{inst, sys, noEvidenceMeaning(probe.ReasonUnsupported), noEvidenceMeaning(probe.ReasonOther)} {
		if strings.Contains(line, "refused") {
			t.Fatalf("an unperformed trial is worded as a refusal: %q", line)
		}
	}
}
