// Package pathfind turns a filesystem search into the answer "which names does
// this inode have, and how sure are we".
//
// The three states are not three shades of the same thing:
//
//   - named: at least one name was observed. A name is a measurement; a budget or
//     a refusal elsewhere in the walk cannot un-measure it, so this answer stays
//     named even when the walk was incomplete. What it may be missing is stated
//     in More, not by downgrading the answer.
//   - no name, and the search covered everything it was scoped to: not-found.
//     This is a real answer, and on this tool it usually means the inode has no
//     directory entry left — a watch outlives the name it was added to, so a
//     deleted-and-watched path is a normal state, not a bug in the search.
//   - no name, and we did not look everywhere: unresolved, split into "we stopped
//     at the budget" and "we were refused". Two sentences, because one is a limit
//     the user can raise with a flag and the other is a permission they have to
//     go and get.
//
// Nothing in this package touches the filesystem. It takes a measured walk and
// returns a judgment.
package pathfind

import (
	"sort"

	"github.com/atop0914/watchwhy/internal/procscan"
)

// Reason says why an inode has no name in the report.
type Reason string

// The reasons an answer can be nameless. There is no "probably".
const (
	// ReasonNotFound: the search finished and no entry names this inode.
	ReasonNotFound Reason = "not-found"
	// ReasonBudget: the search stopped at its budget, so names beyond that point
	// were never looked at.
	ReasonBudget Reason = "budget-reached"
	// ReasonDenied: part of the tree could not be read, so the search is missing
	// more than a budget.
	ReasonDenied Reason = "look-denied"
)

// Answer is what the report says about one inode.
type Answer struct {
	Key     procscan.Key
	Names   []procscan.Found
	Missing Reason // empty when Names is non-empty

	// Denied is how many places the walk was refused, kept even when Names is
	// non-empty: a name that was found does not make the rest of the tree
	// readable, and the count is what tells the reader their list may be short.
	Denied int

	// More means the list of names may be missing some. It is set when the walk
	// stopped at its budget, and also when it stopped early because every inode
	// already had a name — in that case the one name shown is real but it is not
	// necessarily the only one, and a hard link is exactly how that happens.
	More bool
}

// Resolve answers every key, in a stable order.
//
// The order of the checks below is the design:
//
//  1. A name that was found settles the answer. Truncation and refusal can hide
//     more names, but they cannot hide the one already seen, so a found name is
//     never reported as unresolved — that would throw away a measurement.
//  2. No name and a budget stop: budget wins over refusal, because the walk
//     ended at our own limit and did not get to the rest. The refusal count is
//     still carried, so the reader is not told the tree was only limited when it
//     was also partly forbidden.
//  3. No name, refusals, no budget stop: the search covered what it could reach
//     and could not reach everything — a permission story.
//  4. Otherwise the search covered the filesystem and found nothing: not-found.
func Resolve(keys []procscan.Key, w procscan.Walk) []Answer {
	uniq := dedupe(keys)
	denied := w.Denied()
	out := make([]Answer, 0, len(uniq))
	for _, k := range uniq {
		a := Answer{Key: k, Names: w.Names(k), Denied: denied}
		if len(a.Names) > 0 {
			a.More = w.Truncated || w.StoppedAll
			out = append(out, a)
			continue
		}
		switch {
		case w.Truncated:
			a.Missing = ReasonBudget
		case denied > 0:
			a.Missing = ReasonDenied
		default:
			a.Missing = ReasonNotFound
		}
		out = append(out, a)
	}
	return out
}

// dedupe collapses repeated inodes and orders them by device then inode: two
// runs over the same scan print the same report.
func dedupe(keys []procscan.Key) []procscan.Key {
	seen := make(map[procscan.Key]bool, len(keys))
	out := make([]procscan.Key, 0, len(keys))
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dev != out[j].Dev {
			return out[i].Dev < out[j].Dev
		}
		return out[i].Ino < out[j].Ino
	})
	return out
}
