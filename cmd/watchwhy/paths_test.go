//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pathsSection is the part of the report that answers -paths. The ledger above
// it also contains pids and numbers, so a test that searched the whole report
// would be reading the wrong section.
func pathsSection(t *testing.T, out string) string {
	t.Helper()
	const head = "\npaths\n"
	i := strings.Index(out, head)
	if i < 0 {
		t.Fatalf("no paths section in the report:\n%s", out)
	}
	return out[i+len(head):]
}

// pathTree answers with a real tree and a fixture table that watches one file in
// it. The watch line carries the numbers stat(2) gave, never numbers the test
// author typed: a hand-written pair would agree with a bug in the comparison.
func pathTree(t *testing.T) (fixture, real, watched string) {
	t.Helper()
	real = t.TempDir()
	watched = filepath.Join(real, "data", "watched.txt")
	if err := os.MkdirAll(filepath.Dir(watched), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(watched, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fixture = writeFixture(t, watching(t, watched))
	return fixture, real, watched
}

func runPaths(t *testing.T, fixture, real string, extra ...string) (stdout, stderr string, code int) {
	t.Helper()
	args := []string{"-uid", "4242",
		"-proc", filepath.Join(fixture, "proc"), "-sys", filepath.Join(fixture, "sys"),
		"-paths", "-paths-root", real}
	return runWith(t, append(args, extra...)...)
}

func TestPathsNamesTheFileAWatchPointsAt(t *testing.T) {
	fixture, real, watched := pathTree(t)
	out, errOut, code := runPaths(t, fixture, real)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := pathsSection(t, out)
	if !strings.Contains(section, watched) {
		t.Fatalf("the watched file is not named:\n%s", section)
	}
	if !strings.Contains(section, "direct") {
		t.Fatalf("the name is not marked as a real directory entry:\n%s", section)
	}
	// The surface has to be printed: every "not found" below is a claim about
	// exactly these roots, and a claim without its surface cannot be checked.
	// The assertion is on the line, not on the report: the watched path contains
	// the root as a prefix, so searching the whole section would pass even with
	// the disclosure line deleted.
	if row := fieldsOfLineWith(section, "searched"); len(row) < 2 || row[0] != "searched" || row[1] != real {
		t.Fatalf("the searched root is not disclosed as its own line (row %v):\n%s", row, section)
	}
	if strings.Contains(section, "no name") {
		t.Fatalf("a found name was also reported as missing:\n%s", section)
	}
}

// One inode can have several names, and the default report shows one. It has to
// say so — a single name read as the only name is how a hard link gets edited
// while the other one keeps the watch alive.
func TestPathsSaysThereMayBeMoreNamesAndAllListsThem(t *testing.T) {
	fixture, real, watched := pathTree(t)
	linked := filepath.Join(real, "data", "linked.txt")
	if err := os.Link(watched, linked); err != nil {
		t.Skipf("hard links are not available here: %v", err)
	}

	out, _, code := runPaths(t, fixture, real)
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "there may be more names") {
		t.Fatalf("the search stopped after one name and did not say so:\n%s", out)
	}

	out, _, code = runPaths(t, fixture, real, "-paths-all")
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	section := pathsSection(t, out)
	if !strings.Contains(section, watched) || !strings.Contains(section, linked) {
		t.Fatalf("with -paths-all both names must be listed:\n%s", section)
	}
	if strings.Contains(out, "there may be more names") {
		t.Fatalf("every name was collected, but the note still claims there may be more:\n%s", out)
	}
}

// A budget stop is not "this inode has no name". Merging the two sentences is
// the failure this test exists for: the reader would look for a bug in their
// watch list when the answer is "raise -paths-budget".
func TestPathsBudgetStopIsNotReportedAsNoSuchName(t *testing.T) {
	fixture, real, _ := pathTree(t)
	out, errOut, code := runPaths(t, fixture, real, "-paths-budget", "1")
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d (a lower bound is not a whole answer); stderr %q\n%s", code, exitIncomplete, errOut, out)
	}
	section := pathsSection(t, out)
	if !strings.Contains(section, "budget") {
		t.Fatalf("the budget is not named as the reason:\n%s", section)
	}
	if strings.Contains(section, "and the search finished") {
		t.Fatalf("a search that stopped early claimed it finished:\n%s", section)
	}
	if !strings.Contains(out, "lower bound") {
		t.Fatalf("a truncated search must say its lists are a lower bound:\n%s", out)
	}
}

// A symlink is a name that leads to the inode, not a name of the inode: inotify
// follows it. Report the link as direct and the reader edits a file that is not
// the one being watched.
func TestPathsReportsASymlinkAsANameThatLeadsToTheInode(t *testing.T) {
	fixture, real, watched := pathTree(t)
	link := filepath.Join(real, "data", "alias.txt")
	if err := os.Symlink(watched, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	out, _, code := runPaths(t, fixture, real, "-paths-all")
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	section := pathsSection(t, out)
	if !strings.Contains(section, "via symlink") {
		t.Fatalf("the symlink was not marked as an alias:\n%s", section)
	}
	for _, line := range strings.Split(section, "\n") {
		if !strings.Contains(line, link) {
			continue
		}
		if !strings.Contains(line, "via symlink") {
			t.Fatalf("the symlink line does not say it is an alias: %q", line)
		}
	}
}

// The reverse assertion: an inode number on another device is not this file. If
// the search matched numbers without their device, this watch would be given the
// name of a file that is not the one it points at.
func TestPathsDoesNotNameAnInodeOnAnotherDevice(t *testing.T) {
	_, real, watched := pathTree(t)
	dev, ino := devInoOf(t, watched)
	files := ledger()
	files["proc/100/fd/4"] = "link:anon_inode:inotify"
	// Same inode number, different filesystem: the pair is what identifies an
	// inode, so this must match nothing.
	files["proc/100/fdinfo/4"] = watchLine(1, ino, dev+0x100000)
	fixture := writeFixture(t, files)

	out, _, code := runPaths(t, fixture, real)
	if code != exitOK {
		// A finished search with no name is an answer, not a hole: the exit code
		// has to agree with that.
		t.Fatalf("exit %d, want %d (an inode with no name in a finished search is still an answer)\n%s", code, exitOK, out)
	}
	section := pathsSection(t, out)
	if strings.Contains(section, watched) {
		t.Fatalf("the other device's inode was given this file's name:\n%s", section)
	}
	if !strings.Contains(section, "no directory entry") {
		t.Fatalf("the missing name is not explained:\n%s", section)
	}
}

func TestPathsFlagsWithoutPathsAreUsageErrors(t *testing.T) {
	cases := [][]string{
		{"-uid", "4242", "-paths-all"},
		{"-uid", "4242", "-paths-root", "/tmp"},
		{"-uid", "4242", "-paths", "-paths-budget", "0"},
	}
	for _, args := range cases {
		_, errOut, code := runWith(t, args...)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d (stderr %q)", args, code, exitUsage, errOut)
		}
		if errOut == "" {
			t.Fatalf("%v: usage error with no message", args)
		}
	}
}
