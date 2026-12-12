//go:build linux

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atop0914/watchwhy/internal/procscan"
)

// ---------- -want: does this path fit ----------

// devInoOf asks the filesystem, never the test author: a hand-written device
// number would make the fixture agree with a bug in the comparison. The device
// is normalised the same way Stat does it, because fdinfo prints the kernel's
// encoding and stat prints another.
func devInoOf(t *testing.T, path string) (dev, ino uint64) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return procscan.KernelDev(uint64(st.Dev)), uint64(st.Ino)
}

// watchLine is one fdinfo watch line in the format the kernel prints, for the
// inode and device given.
func watchLine(wd int, ino, dev uint64) string {
	return "inotify wd:" + strconv.FormatInt(int64(wd), 16) +
		" ino:" + strconv.FormatUint(ino, 16) +
		" sdev:" + strconv.FormatUint(dev, 16) +
		" mask:fff ignored_mask:0\n"
}

// wantTree is a fixture with two real files next to the fake process table, so
// the device and inode in a watch line can come from something that exists.
func wantTree(t *testing.T) (root, watched, other string) {
	t.Helper()
	root = writeFixture(t, map[string]string{
		"data/watched.txt": "x",
		"data/other.txt":   "y",
	})
	return root, filepath.Join(root, "data", "watched.txt"), filepath.Join(root, "data", "other.txt")
}

// watching builds the standard ledger with proc/100 watching the given path.
func watching(t *testing.T, path string) map[string]string {
	t.Helper()
	dev, ino := devInoOf(t, path)
	files := ledger()
	files["proc/100/fd/4"] = "link:anon_inode:inotify"
	files["proc/100/fdinfo/4"] = watchLine(1, ino, dev)
	return files
}

// wantSection is the part of the report that answers -want. The same pid can
// appear in the ledger table above it with different columns, so a test that
// searched the whole report would be reading the wrong row.
func wantSection(t *testing.T, out string) string {
	t.Helper()
	const head = "\nwant\n"
	i := strings.Index(out, head)
	if i < 0 {
		t.Fatalf("no want section in the report:\n%s", out)
	}
	return out[i+len(head):]
}

func TestWantOnAnUnwatchedPathFits(t *testing.T) {
	_, watched, other := wantTree(t)
	// The table watches other.txt; the question is about watched.txt. Same
	// directory, same device, different inode: the ordinary "not taken" case.
	tree := writeFixture(t, watching(t, other))
	out, errOut, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	if !strings.Contains(out, "fits") {
		t.Fatalf("no fits verdict:\n%s", out)
	}
	if strings.Contains(out, "blocked") {
		t.Fatalf("an unwatched path was reported as blocked:\n%s", out)
	}
	// The verdict must name the thing it is about: a path is the question, and
	// an answer without the path in it cannot be checked.
	if !strings.Contains(out, watched) {
		t.Fatalf("the verdict does not name the path:\n%s", out)
	}
	dev, ino := devInoOf(t, watched)
	if !strings.Contains(out, strconv.FormatUint(ino, 10)) {
		t.Fatalf("the verdict does not carry the inode %d it compared (dev %#x):\n%s", ino, dev, out)
	}
}

func TestWantOnAWatchedPathIsBlockedAndNamesTheHolder(t *testing.T) {
	_, watched, _ := wantTree(t)
	tree := writeFixture(t, watching(t, watched))
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitNo {
		t.Fatalf("exit %d, want %d (a definite no is not a usage error)\n%s", code, exitNo, out)
	}
	if !strings.Contains(out, "blocked") {
		t.Fatalf("no blocked verdict:\n%s", out)
	}
	if strings.Contains(out, "fits") {
		t.Fatalf("a watched path was also reported as fitting:\n%s", out)
	}
	// The holder row: pid, which descriptor, which watch descriptor, which mask.
	row := fieldsOfLineWith(wantSection(t, out), "helper")
	if len(row) < 5 || row[0] != "100" || row[1] != "4" || row[2] != "1" || row[3] != "0xfff" || row[4] != "helper" {
		t.Fatalf("holder row = %v, want [100 4 1 0xfff helper]:\n%s", row, out)
	}
}

// TestWantIgnoresTheSameInodeOnAnotherDevice is the reverse assertion this
// feature cannot ship without: inode numbers repeat across mounts, so an inode
// compared without its device would report somebody else's filesystem as this
// path and refuse a path nobody is watching.
func TestWantIgnoresTheSameInodeOnAnotherDevice(t *testing.T) {
	_, watched, _ := wantTree(t)
	dev, ino := devInoOf(t, watched)
	files := ledger()
	files["proc/100/fd/4"] = "link:anon_inode:inotify"
	files["proc/100/fdinfo/4"] = watchLine(1, ino, dev+0x100000)
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitOK {
		t.Fatalf("exit %d, want 0: the watch is on another device\n%s", code, out)
	}
	if strings.Contains(out, "blocked") {
		t.Fatalf("an inode on another device was taken as this path:\n%s", out)
	}
}

func TestWantWithAGapIsUnknownAndNeverFits(t *testing.T) {
	_, watched, other := wantTree(t)
	files := watching(t, other)
	// A process whose status has no Uid line: readable directory, unreadable
	// identity. Exactly the shape that hides a holder.
	files["proc/300/status"] = "Name:\tmystery\n"
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d with an unreadable process\n%s", code, exitIncomplete, out)
	}
	if strings.Contains(out, "fits") {
		t.Fatalf("said fits while a process could not be read:\n%s", out)
	}
	if !strings.Contains(out, "could not be read") {
		t.Fatalf("the verdict does not say what was missing:\n%s", out)
	}
	if !strings.Contains(out, "pid 300") {
		t.Fatalf("the missing process is not named:\n%s", out)
	}
}

// TestWantIsNotFilteredByMinWatches: the filter is a view of the detail table.
// Letting it reach the verdict would let a flag hide the very holder that makes
// the answer "blocked".
func TestWantIsNotFilteredByMinWatches(t *testing.T) {
	_, watched, _ := wantTree(t)
	tree := writeFixture(t, watching(t, watched))
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-min-watches", "99", "-want", watched)
	if code != exitNo {
		t.Fatalf("exit %d, want %d\n%s", code, exitNo, out)
	}
	if !strings.Contains(out, "blocked") {
		t.Fatalf("a display filter changed the verdict:\n%s", out)
	}
	row := fieldsOfLineWith(wantSection(t, out), "helper")
	if len(row) < 5 || row[0] != "100" {
		t.Fatalf("the holder that makes this blocked was filtered out: %v\n%s", row, out)
	}
	// The detail table is still filtered, and still says that it is.
	if !strings.Contains(out, "1 holder(s) with fewer than 99 watch(es) are not listed") {
		t.Fatalf("the detail table stopped disclosing its own filter:\n%s", out)
	}
}

func TestWantWithAStoppedWalkIsUnknown(t *testing.T) {
	_, _, other := wantTree(t)
	dev, ino := devInoOf(t, other)
	files := ledger()
	// pid 101 sorts after pid 100, so a one-entry budget reads 100 and never
	// sees 101 — the holder of the path we are asking about.
	files["proc/101/fd/3"] = "link:anon_inode:inotify"
	files["proc/101/fdinfo/3"] = watchLine(1, ino, dev)
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-budget-procs", "1", "-want", other)
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d\n%s", code, exitIncomplete, out)
	}
	if strings.Contains(out, "fits") {
		t.Fatalf("said fits from a walk that stopped before the holder:\n%s", out)
	}
	if !strings.Contains(out, "stopped at a budget") {
		t.Fatalf("the verdict does not say the walk was cut short:\n%s", out)
	}
}

func TestWantPathProblemsAreThreeDifferentSentences(t *testing.T) {
	root, watched, _ := wantTree(t)
	tree := writeFixture(t, ledger())
	proc, sys := filepath.Join(tree, "proc"), filepath.Join(tree, "sys")

	cases := []struct {
		name  string
		path  string
		words string
	}{
		{"missing", filepath.Join(root, "data", "nope.txt"), "does not exist"},
		{"not-a-directory", filepath.Join(watched, "child"), "not a directory"},
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		out, errOut, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys, "-want", tc.path)
		if code != exitIncomplete {
			t.Fatalf("%s: exit %d, want %d (no answer, not a malformed command)\n%s", tc.name, code, exitIncomplete, out)
		}
		// A ledger for a question we could not form is an answer to something
		// else; the diagnostic goes to stderr and the report stays empty.
		if out != "" {
			t.Fatalf("%s: printed a report for an unresolvable path:\n%s", tc.name, out)
		}
		if !strings.Contains(errOut, tc.words) {
			t.Fatalf("%s: stderr = %q, want it to say %q", tc.name, errOut, tc.words)
		}
		seen[errOut] = true
	}
	if len(seen) != len(cases) {
		t.Fatalf("both path failures produced the same sentence: %v", seen)
	}
}

// TestWantWithNoWatchRoomBlamesTheLimitNotAWatch. Two different "blocked"
// answers: somebody watches this inode, or nobody does and there is no room
// left. They need different sentences, because only one of them can be fixed by
// picking another path.
func TestWantWithNoWatchRoomBlamesTheLimitNotAWatch(t *testing.T) {
	_, watched, other := wantTree(t)
	files := watching(t, other)
	files["sys/max_user_watches"] = "1\n" // exactly the one watch in use
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitNo {
		t.Fatalf("exit %d, want %d\n%s", code, exitNo, out)
	}
	if !strings.Contains(out, "watch limit for uid 4242 is spent") {
		t.Fatalf("the verdict does not blame the limit:\n%s", out)
	}
	if strings.Contains(out, "already point at this inode") {
		t.Fatalf("a full limit was reported as somebody watching this path:\n%s", out)
	}
}

// TestWantWithNoInstanceRoomSaysThereIsNothingToAttach: a watch lives in an
// instance, and instances belong to one process. Nobody in this UID holds one
// and the limit allows no new one, so the watch cannot be added even though the
// watch limit has room to spare.
func TestWantWithNoInstanceRoomSaysThereIsNothingToAttach(t *testing.T) {
	_, watched, _ := wantTree(t)
	files := ledger()
	// The holder goes away, so the UID holds no instance at all.
	delete(files, "proc/100/fd/4")
	delete(files, "proc/100/fdinfo/4")
	files["proc/100/comm"] = "idle-only\n"
	files["sys/max_user_instances"] = "0\n"
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitNo {
		t.Fatalf("exit %d, want %d\n%s", code, exitNo, out)
	}
	if !strings.Contains(out, "holds no inotify instance") {
		t.Fatalf("the verdict does not say there is nothing to attach to:\n%s", out)
	}
	// The watch limit is not the problem here and must not be blamed for it.
	if strings.Contains(out, "watch limit for uid") {
		t.Fatalf("an instance problem was reported as a watch-limit problem:\n%s", out)
	}
}

// TestWantWithAnUnreadableLimitIsUnknown: the answer is a claim about the whole
// budget, so a budget we could not read means no answer, not a hopeful one.
func TestWantWithAnUnreadableLimitIsUnknown(t *testing.T) {
	_, watched, other := wantTree(t)
	files := watching(t, other)
	delete(files, "sys/max_queued_events")
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-want", watched)
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d\n%s", code, exitIncomplete, out)
	}
	if strings.Contains(out, "fits") {
		t.Fatalf("said fits with a limit that could not be read:\n%s", out)
	}
	if !strings.Contains(out, "max_queued_events") {
		t.Fatalf("the verdict does not name the unreadable limit:\n%s", out)
	}
}

// TestWantFixtureProcess holds one real watch until its stdin closes. It only
// runs when the test below asks for it.
func TestWantFixtureProcess(t *testing.T) {
	if os.Getenv("WATCHWHY_WANT_FIXTURE") != "1" {
		return
	}
	target := os.Getenv("WATCHWHY_WANT_TARGET")
	ready := os.Getenv("WATCHWHY_WANT_READY")
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify_init1: %v", err)
	}
	if _, err := syscall.InotifyAddWatch(fd, target, syscall.IN_ALL_EVENTS); err != nil {
		t.Fatalf("add_watch %s: %v", target, err)
	}
	// Publish the marker by rename: a parent that only checks for existence can
	// otherwise read the file in the window between create and write.
	tmp := ready + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(fd)+"\n"), 0o644); err != nil {
		t.Fatalf("write ready: %v", err)
	}
	if err := os.Rename(tmp, ready); err != nil {
		t.Fatalf("publish ready: %v", err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// TestWantSeesARealWatchHeldByARealProcess is the one that cannot be faked: a
// real inotify instance in a real child process, and the answer found by reading
// the real /proc.
func TestWantSeesARealWatchHeldByARealProcess(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "watched")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	ready := filepath.Join(dir, "ready")

	cmd := exec.Command(os.Args[0], "-test.run=TestWantFixtureProcess")
	cmd.Env = append(os.Environ(),
		"WATCHWHY_WANT_FIXTURE=1",
		"WATCHWHY_WANT_TARGET="+target,
		"WATCHWHY_WANT_READY="+ready,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	log := &strings.Builder{}
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fixture: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = stdin.Close()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Logf("fixture output: %s", log.String())
		}
	})

	deadline := time.Now().Add(20 * time.Second)
	for {
		if body, err := os.ReadFile(ready); err == nil && len(body) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture never became ready: %s", log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	out, _, code := runWith(t, "-uid", strconv.Itoa(os.Getuid()), "-want", target)
	// A hit outranks a gap: this verdict is definite even if the scan of a busy
	// machine could not read every process of the same uid.
	if code != exitNo {
		t.Fatalf("exit %d, want %d: a real watch is held on %s\n%s", code, exitNo, target, out)
	}
	if !strings.Contains(out, "blocked") {
		t.Fatalf("the real watch was not found:\n%s", out)
	}
	if !strings.Contains(out, strconv.Itoa(cmd.Process.Pid)) {
		t.Fatalf("the verdict does not name pid %d, the process holding it:\n%s", cmd.Process.Pid, out)
	}

	stopped = true
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("fixture exit: %v\n%s", err, log.String())
	}
}
