package pathfind

import (
	"testing"

	"github.com/atop0914/watchwhy/internal/procscan"
)

var (
	keyA = procscan.Key{Dev: 0x4f, Ino: 0x10}
	keyB = procscan.Key{Dev: 0x5a, Ino: 0x10} // same inode number, other device
)

func walkWith(findings map[procscan.Key][]procscan.Found) procscan.Walk {
	return procscan.Walk{Findings: findings, Limit: 100, Entries: 10}
}

func TestANameIsAnAnswerEvenWhenTheWalkWasCutShort(t *testing.T) {
	// The walk stopped at its budget after finding this name. The name is still
	// a measurement; reporting it as unresolved would throw that away and tell
	// the reader their watch has no path when the report is holding one.
	w := walkWith(map[procscan.Key][]procscan.Found{
		keyA: {{Path: "/data/a", Evidence: procscan.EvidenceDirect}},
	})
	w.Truncated = true
	got := Resolve([]procscan.Key{keyA}, w)
	if len(got) != 1 {
		t.Fatalf("answers = %d, want 1", len(got))
	}
	if got[0].Missing != "" {
		t.Fatalf("missing = %q, want empty: a found name is never unresolved", got[0].Missing)
	}
	if len(got[0].Names) != 1 || got[0].Names[0].Path != "/data/a" {
		t.Fatalf("names = %v, want /data/a", got[0].Names)
	}
	if !got[0].More {
		t.Fatal("a truncated walk says nothing about further names; More must be set")
	}
}

func TestAFinishedSearchWithNoNameIsNotFoundNotUnresolved(t *testing.T) {
	got := Resolve([]procscan.Key{keyA}, walkWith(nil))
	if got[0].Missing != ReasonNotFound {
		t.Fatalf("missing = %q, want %q", got[0].Missing, ReasonNotFound)
	}
	if got[0].More {
		t.Fatal("a finished search has no names left to find; More must be clear")
	}
}

// The budget and the refusal are different sentences even though both leave a
// hole. This is the reverse assertion for the common bug of printing one merged
// "could not resolve" for both.
func TestABudgetStopIsNeverReportedAsNotFound(t *testing.T) {
	w := walkWith(nil)
	w.Truncated = true
	got := Resolve([]procscan.Key{keyA}, w)
	if got[0].Missing == ReasonNotFound {
		t.Fatal("a search that stopped at its budget claimed there is no such name")
	}
	if got[0].Missing != ReasonBudget {
		t.Fatalf("missing = %q, want %q", got[0].Missing, ReasonBudget)
	}
}

func TestARefusalIsItsOwnReason(t *testing.T) {
	w := walkWith(nil)
	w.Blind = []procscan.BlindSpot{{Path: "/root", Denied: true, Reason: "permission denied"}}
	got := Resolve([]procscan.Key{keyA}, w)
	if got[0].Missing != ReasonDenied {
		t.Fatalf("missing = %q, want %q", got[0].Missing, ReasonDenied)
	}
	if got[0].Denied != 1 {
		t.Fatalf("denied = %d, want 1", got[0].Denied)
	}
}

// A walk can both stop at its budget and have been refused somewhere. The
// sentence has to be the budget (that is why the search ended), but the refusal
// must not disappear: a reader who is told only "raise the budget" would raise
// it and still be refused.
func TestBudgetWinsButKeepsTheRefusalCount(t *testing.T) {
	w := walkWith(nil)
	w.Truncated = true
	w.Blind = []procscan.BlindSpot{
		{Path: "/root", Denied: true, Reason: "permission denied"},
		{Path: "/gone", Reason: "no such file or directory"},
	}
	got := Resolve([]procscan.Key{keyA}, w)
	if got[0].Missing != ReasonBudget {
		t.Fatalf("missing = %q, want %q", got[0].Missing, ReasonBudget)
	}
	if got[0].Denied != 1 {
		t.Fatalf("denied = %d, want the refusal kept alongside the budget", got[0].Denied)
	}
}

// A file that vanished while the walk passed by is churn, not a refusal. If it
// counted, every scan on a busy machine would answer "look-denied" and the word
// would stop meaning anything.
func TestAVanishedEntryDoesNotMakeTheAnswerDenied(t *testing.T) {
	w := walkWith(nil)
	w.Blind = []procscan.BlindSpot{{Path: "/tmp/x", Reason: "no such file or directory"}}
	got := Resolve([]procscan.Key{keyA}, w)
	if got[0].Missing != ReasonNotFound {
		t.Fatalf("missing = %q, want %q", got[0].Missing, ReasonNotFound)
	}
	if got[0].Denied != 0 {
		t.Fatalf("denied = %d, want 0", got[0].Denied)
	}
}

func TestStoppingEarlyMeansThereMayBeMoreNames(t *testing.T) {
	w := walkWith(map[procscan.Key][]procscan.Found{
		keyA: {{Path: "/data/a", Evidence: procscan.EvidenceDirect}},
	})
	w.StoppedAll = true
	if got := Resolve([]procscan.Key{keyA}, w); !got[0].More {
		t.Fatal("the walk stopped after one name per inode; the report must allow for more")
	}
	// With every name collected, there is nothing left to say.
	w.StoppedAll = false
	if got := Resolve([]procscan.Key{keyA}, w); got[0].More {
		t.Fatal("a walk that finished claimed there may be more names")
	}
}

func TestAnswersAreDeduplicatedAndOrdered(t *testing.T) {
	got := Resolve([]procscan.Key{keyB, keyA, keyA}, walkWith(nil))
	if len(got) != 2 {
		t.Fatalf("answers = %d, want the two distinct inodes", len(got))
	}
	if got[0].Key != keyA || got[1].Key != keyB {
		t.Fatalf("order = %v, want %v then %v (device, then inode)", got, keyA, keyB)
	}
}

func TestNamesKeepTheSearchsOrder(t *testing.T) {
	w := walkWith(map[procscan.Key][]procscan.Found{
		keyA: {
			{Path: "/data/link", Evidence: procscan.EvidenceResolved},
			{Path: "/data/real", Evidence: procscan.EvidenceDirect},
		},
	})
	got := Resolve([]procscan.Key{keyA}, w)
	if len(got[0].Names) != 2 {
		t.Fatalf("names = %v, want two", got[0].Names)
	}
	if got[0].Names[0].Path != "/data/real" {
		t.Fatalf("names = %v, want the real entry first", got[0].Names)
	}
}
