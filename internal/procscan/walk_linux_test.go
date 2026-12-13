//go:build linux

package procscan

import (
	"os"
	"path/filepath"
	"testing"
)

// keyOfPath asks the filesystem for an inode identity, never the test author: a
// hand-written pair would agree with a bug in the matching.
func keyOfPath(t *testing.T, path string) Key {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	k, ok := keyOf(info)
	if !ok {
		t.Fatalf("stat %s returned no Stat_t", path)
	}
	return k
}

func namesOf(w Walk, k Key) []string {
	var out []string
	for _, f := range w.Names(k) {
		out = append(out, f.Path)
	}
	return out
}

// One inode, two directory entries: that is what a hard link is, and a search
// that stopped at the first name would report one of them as the only name.
func TestFindReportsEveryHardLinkWhenAsked(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "orig.txt")
	if err := os.WriteFile(orig, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	linked := filepath.Join(dir, "linked.txt")
	if err := os.Link(orig, linked); err != nil {
		t.Skipf("hard links are not available here: %v", err)
	}
	w, err := Find([]string{dir}, []Key{keyOfPath(t, orig)}, WalkOptions{All: true})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	got := namesOf(w, keyOfPath(t, orig))
	if len(got) != 2 {
		t.Fatalf("names = %v, want both %s and %s", got, orig, linked)
	}
	if w.StoppedAll {
		t.Fatalf("a walk with All set stopped early: %+v", w)
	}
}

// Without All, the walk stops as soon as every key has one name: the second name
// of a hard link is real but not worth the rest of the filesystem. It reports
// that it stopped, because "one name" is not "the only name".
func TestFindStopsAfterOneNamePerInodeByDefault(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "orig.txt")
	if err := os.WriteFile(orig, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Link(orig, filepath.Join(dir, "linked.txt")); err != nil {
		t.Skipf("hard links are not available here: %v", err)
	}
	k := keyOfPath(t, orig)
	w, err := Find([]string{dir}, []Key{k}, WalkOptions{})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if got := namesOf(w, k); len(got) != 1 {
		t.Fatalf("names = %v, want exactly one when All is off", got)
	}
	if !w.StoppedAll {
		t.Fatalf("the walk stopped after the first name but did not say so: %+v", w)
	}
	if w.Truncated {
		t.Fatalf("stopping because the answer is complete is not a budget truncation: %+v", w)
	}
}

// A symlink is a name that leads to the inode, not a name of the inode. Both
// facts matter: inotify follows the link, so the watch is on the target, but a
// watch added at the link path is not watched *at* the link.
func TestFindReportsASymlinkAsANameThatLeadsToTheInode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	link := filepath.Join(dir, "alias.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	k := keyOfPath(t, target)
	w, err := Find([]string{dir}, []Key{k}, WalkOptions{All: true})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	found := w.Names(k)
	if len(found) != 2 {
		t.Fatalf("names = %v, want the target and the alias", found)
	}
	byPath := map[string]Evidence{}
	for _, f := range found {
		byPath[f.Path] = f.Evidence
	}
	if byPath[target] != EvidenceDirect {
		t.Fatalf("the real file is not direct: %v", byPath)
	}
	if byPath[link] != EvidenceResolved {
		t.Fatalf("the symlink is not reported as an alias: %v", byPath)
	}
	// The link's own inode is a different inode; a watch on the link path would
	// be a watch on the target, so the link must never appear as a direct name
	// for its own inode either. Lstat, not Stat: the whole point is the link.
	linkInfo, lerr := os.Lstat(link)
	if lerr != nil {
		t.Fatalf("lstat %s: %v", link, lerr)
	}
	linkKey, ok := keyOf(linkInfo)
	if !ok {
		t.Fatalf("lstat %s returned no Stat_t", link)
	}
	if linkKey == k {
		t.Fatalf("the link reports the target's inode; this test cannot prove anything")
	}
	if got := namesOf(w, linkKey); len(got) != 0 {
		t.Fatalf("the symlink's own inode got names %v; inotify cannot watch it", got)
	}
}

func TestFindStopsAtTheBudgetAndCountsWhatItFinished(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	k := keyOfPath(t, target)
	w, err := Find([]string{dir}, []Key{k}, WalkOptions{MaxEntries: 1})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if !w.Truncated {
		t.Fatalf("a one-entry budget did not truncate: %+v", w)
	}
	if w.Entries != 1 {
		t.Fatalf("entries = %d, want exactly the budget (finished entries only)", w.Entries)
	}
	if got := namesOf(w, k); len(got) != 0 {
		t.Fatalf("names = %v; the budget was spent on the root before the file", got)
	}
	if w.StoppedAll {
		t.Fatalf("hitting the budget is not the same as having every answer: %+v", w)
	}
}

// A root that is not there is a blind spot, not a refusal, and it must not stop
// the search of the other roots.
func TestFindRecordsAMissingRootAndKeepsSearchingTheOthers(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	k := keyOfPath(t, target)
	missing := filepath.Join(dir, "no-such-mount")
	w, err := Find([]string{missing, dir}, []Key{k}, WalkOptions{})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if got := namesOf(w, k); len(got) != 1 || got[0] != target {
		t.Fatalf("names = %v, want %s despite the missing root", got, target)
	}
	if len(w.Blind) != 1 || w.Blind[0].Path != missing {
		t.Fatalf("blind spots = %+v, want one for %s", w.Blind, missing)
	}
	if w.Denied() != 0 {
		t.Fatalf("a missing root was counted as a refusal: %+v", w.Blind)
	}
	if w.Vanished() != 1 {
		t.Fatalf("a missing root was not counted as gone: %+v", w.Blind)
	}
}

// The inode number alone is not the identity. This is the direction that matters:
// matching on the number alone invents a name for an inode on another filesystem,
// and the reader is sent to edit a path that has nothing to do with their watch.
func TestFindDoesNotMatchAnInodeNumberOnAnotherDevice(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	k := keyOfPath(t, target)
	w, err := Find([]string{dir}, []Key{{Dev: k.Dev + 1, Ino: k.Ino}}, WalkOptions{All: true})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(w.Findings) != 0 {
		t.Fatalf("the same inode number on another device produced names: %v", w.Findings)
	}
}

// The mount table is the only honest answer to "which paths did you search".
func TestMountsOfReturnsRealMountsOfOneDevice(t *testing.T) {
	dir := t.TempDir()
	dev := keyOfPath(t, dir).Dev
	points, blind, err := MountsOf(dev)
	if err != nil {
		t.Fatalf("MountsOf: %v", err)
	}
	if len(points) == 0 {
		t.Fatalf("no mount point owns device %#x; the search would have no roots", dev)
	}
	for _, p := range points {
		if got := keyOfPath(t, p).Dev; got != dev {
			t.Fatalf("mount %s reports device %#x, want %#x", p, got, dev)
		}
	}
	// A mount we cannot stat is a mount we might not have searched; it has to be
	// visible rather than dropped.
	for _, b := range blind {
		if b.Denied && b.Reason == "" {
			t.Fatalf("a blind mount point has no reason: %+v", b)
		}
	}
}
