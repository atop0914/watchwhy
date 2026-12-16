//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/atop0914/watchwhy/internal/fdinfo"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/repeat"
)

// byPathSection edits out the by-path part of the report. The ledger above and
// the paths section before it carry the same paths and pids, so a test that
// searched the whole report could pass without by-path printing anything.
func byPathSection(t *testing.T, out string) string {
	t.Helper()
	const head = "\nby path\n"
	i := strings.Index(out, head)
	if i < 0 {
		t.Fatalf("no by path section in the report:\n%s", out)
	}
	return out[i+len(head):]
}

// repeatFixture builds a real file watched by two processes through three
// instances: pid 100 holds fd 4 and fd 9 on the same inode, pid 200 holds fd 4.
// All three rows come from stat(2) on the real file, never hand-typed numbers.
func repeatFixture(t *testing.T) (fixture, real, watched string) {
	t.Helper()
	real = t.TempDir()
	watched = filepath.Join(real, "watched.txt")
	if err := os.WriteFile(watched, []byte("x"), 0o644); err != nil {
		t.Fatalf("write watched: %v", err)
	}
	dev, ino := devInoOf(t, watched)

	files := ledger()
	files["proc/100/fd/4"] = "link:anon_inode:inotify"
	files["proc/100/fdinfo/4"] = watchLine(1, ino, dev)
	files["proc/100/fd/9"] = "link:anon_inode:inotify"
	files["proc/100/fdinfo/9"] = watchLine(1, ino, dev)
	files["proc/200/status"] = "Name:\tbusy\nUid:\t4242\t4242\t4242\t4242\n"
	files["proc/200/comm"] = "busy\n"
	files["proc/200/fd/4"] = "link:anon_inode:inotify"
	files["proc/200/fdinfo/4"] = watchLine(7, ino, dev)
	return writeFixture(t, files), real, watched
}

func runByPath(t *testing.T, fixture, real string, extra ...string) (string, string, int) {
	t.Helper()
	args := []string{"-uid", "4242",
		"-proc", filepath.Join(fixture, "proc"), "-sys", filepath.Join(fixture, "sys"),
		"-paths", "-by-path", "-paths-root", real}
	return runWith(t, append(args, extra...)...)
}

// holderRow returns the fields of a holder line in section for (pid, fd).
func holderRow(section string, pid, fd int) []string {
	for _, line := range strings.Split(section, "\n") {
		f := strings.Fields(line)
		if len(f) == 4 && f[0] == strconv.Itoa(pid) && f[1] == strconv.Itoa(fd) {
			return f
		}
	}
	return nil
}

func TestByPathGroupsOneInodeAcrossProcessesAndInstances(t *testing.T) {
	fixture, real, watched := repeatFixture(t)
	dev, ino := devInoOf(t, watched)
	major, minor := fdinfo.SplitDev(dev)

	out, errOut, code := runByPath(t, fixture, real)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := byPathSection(t, out)
	if !strings.Contains(section, fmt.Sprintf("%d:%d ino %d", major, minor, ino)) {
		t.Fatalf("the group heading does not carry the watched inode %d:%d/%d:\n%s", major, minor, ino, section)
	}
	// Two processes, three instances, three watch rows: neither collapsed to 1
	// (a watcher is not one row) nor deduplicated by fd number (both processes
	// number an instance 4).
	if !strings.Contains(section, "watches 3, instances 3, processes 2") {
		t.Fatalf("counts are not 3 watches / 3 instances / 2 processes:\n%s", section)
	}
	if !strings.Contains(section, watched) || !strings.Contains(section, "direct") {
		t.Fatalf("the inode's name and its evidence are missing:\n%s", section)
	}
	// Each holder is its own row with pid, fd, wd and command; the kernel
	// hands out wd 1 for each instance, so pid 200's row proves the wd column
	// is its own and not copied from the first intance.
	if row := holderRow(section, 100, 4); row == nil || row[2] != "1" || row[3] != "helper" {
		t.Fatalf("pid 100 fd 4 row = %v, want [100 4 1 helper]:\n%s", row, section)
	}
	if row := holderRow(section, 100, 9); row == nil || row[2] != "1" || row[3] != "helper" {
		t.Fatalf("pid 100 fd 9 row = %v, want [100 9 1 helper]:\n%s", row, section)
	}
	if row := holderRow(section, 200, 4); row == nil || row[2] != "7" || row[3] != "busy" {
		t.Fatalf("pid 200 fd 4 row = %v, want [200 4 7 busy]:\n%s", row, section)
	}
}

func TestByPathKeepsSameInodeNumberOnDifferentDevicesApart(t *testing.T) {
	// Reverse: same inode number on another device is another object. Folding
	// the two together would advertise two watchers of a file that has one.
	_, real, watched := pathTree(t)
	dev, ino := devInoOf(t, watched)
	files := ledger()
	files["proc/200/status"] = "Name:\tother\nUid:\t4242\t4242\t4242\t4242\n"
	files["proc/200/comm"] = "other\n"
	files["proc/200/fd/4"] = "link:anon_inode:inotify"
	files["proc/200/fdinfo/4"] = watchLine(1, ino, dev+0x100000)
	fixture := writeFixture(t, files)

	out, _, code := runByPath(t, fixture, real)
	if code != exitOK {
		t.Fatalf("exit %d, want 0 (the group whose inode is on no mounted device is not-found, an answer)\n%s", code, out)
	}
	section := byPathSection(t, out)
	if strings.Contains(section, "watches 2") {
		t.Fatalf("the same inode number on two devices was merged into one group:\n%s", section)
	}
	if got := strings.Count(section, "watches 1, instances 1, processes 1"); got != 2 {
		t.Fatalf("want two separate 1-watch groups, got %d occurrences:\n%s", got, section)
	}
	// The unmounted device's group has no name, and that is written as the
	// answer it is, not left blank.
	if !strings.Contains(section, "not-found") {
		t.Fatalf("a nameless group does not say not-found:\n%s", section)
	}
}

func TestByPathIgnoresTheMinWatchesViewFilter(t *testing.T) {
	fixture, real, _ := repeatFixture(t)
	out, errOut, code := runByPath(t, fixture, real, "-min-watches", "99")
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := byPathSection(t, out)
	// The ledger table above is filtered to empty; the by-path groups are not.
	if !strings.Contains(section, "watches 3, instances 3, processes 2") {
		t.Fatalf("the view filter changed or hid the group:\n%s", section)
	}
	for _, h := range [][2]int{{100, 4}, {100, 9}, {200, 4}} {
		if row := holderRow(section, h[0], h[1]); row == nil {
			t.Fatalf("holder %v disappeared under -min-watches:\n%s", h, section)
		}
	}
	// Filtering the detail table must not turn a table with three watches into
	// a claim that there are zero watches, and it must not claim there is
	// nothing to group.
	if !strings.Contains(out, "2 holder(s) with fewer than 99 watch(es) are not listed") {
		t.Fatalf("the filtered ledger table does not disclose the hidden holders:\n%s", out)
	}
	if strings.Contains(section, "zero watches") {
		t.Fatalf("a display filter made the by-path section claim there are no watches:\n%s", section)
	}
	if got := tailOfLineWith(out, "watches in use"); got != "3" {
		t.Fatalf("watches in use = %q under the filter, want 3", got)
	}
}

func TestByPathAloneIsAUsageErrorWithNoReport(t *testing.T) {
	out, errOut, code := runWith(t, "-by-path")
	if code != exitUsage {
		t.Fatalf("exit %d, want %d\n%s", code, exitUsage, out)
	}
	if out != "" {
		t.Fatalf("printed a report for -by-path without -paths: %q", out)
	}
	if !strings.Contains(errOut, "-paths") {
		t.Fatalf("the usage message does not say -paths is required: %q", errOut)
	}
	// Same rule with a uid set: the flag still has nothing to attach to.
	out, errOut, code = runWith(t, "-uid", "4242", "-by-path")
	if code != exitUsage || out != "" || !strings.Contains(errOut, "-paths") {
		t.Fatalf("-uid with -by-path alone: exit %d, stdout %q, stderr %q; want usage error and empty stdout", code, out, errOut)
	}
}

func TestByPathOnAnEmptyScanSaysZeroWatches(t *testing.T) {
	files := ledger()
	delete(files, "proc/100/fd/4")
	delete(files, "proc/100/fdinfo/4")
	fixture := writeFixture(t, files)
	out, errOut, code := runByPath(t, fixture, t.TempDir())
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := byPathSection(t, out)
	if !strings.Contains(section, "zero watches") || !strings.Contains(section, "uid 4242") {
		t.Fatalf("an empty scan was not stated as zero watches for the uid:\n%s", section)
	}
	if strings.Contains(section, "not-found") || strings.Contains(section, "error") {
		t.Fatalf("zero watches was rendered as a failed group:\n%s", section)
	}
}

func TestByPathBudgetStopSaysLowerBoundAndExitsThree(t *testing.T) {
	fixture, real, _ := repeatFixture(t)

	// Process budget: pid 100 is the only process read, so the group shows its
	// two instances and the totals are explicitly a lower bound.
	out, _, code := runByPath(t, fixture, real, "-budget-procs", "1")
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d for a truncated scan\n%s", code, exitIncomplete, out)
	}
	section := byPathSection(t, out)
	if !strings.Contains(section, "lower bound") {
		t.Fatalf("a truncated scan did not mark the counts as a lower bound:\n%s", section)
	}
	if !strings.Contains(section, "watches 2, instances 2, processes 1") {
		t.Fatalf("the group does not show the two watches that were read:\n%s", section)
	}
	if !strings.Contains(section, "scan incomplete") {
		t.Fatalf("the by-path section did not say the scan was incomplete:\n%s", section)
	}

	// Descriptor budget: pid 100 has fd 4 then fd 9, so reading one descriptor
	// drops the second watch; pid 200 only has one and fits. The group is a
	// lower bound of two watches, not the whole three, and says so.
	out, _, code = runByPath(t, fixture, real, "-budget-fds", "1")
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d for a descriptor-truncated scan\n%s", code, exitIncomplete, out)
	}
	section = byPathSection(t, out)
	if !strings.Contains(section, "lower bound") {
		t.Fatalf("a descriptor-truncated scan did not mark the counts as a lower bound:\n%s", section)
	}
	if !strings.Contains(section, "watches 2, instances 2, processes 2") {
		t.Fatalf("the group does not show the two watches that were read:\n%s", section)
	}
	if !strings.Contains(out, "pid 100: stopped at the 1-descriptor budget") {
		t.Fatalf("the descriptor truncation is not named:\n%s", out)
	}

	// Search budget: the counts are exact, the name is not yet known — and the
	// section prints the reason as budget-reached, not as not-found.
	out, _, code = runByPath(t, fixture, real, "-paths-budget", "1")
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d for a truncated name search\n%s", code, exitIncomplete, out)
	}
	section = byPathSection(t, out)
	if !strings.Contains(section, "budget-reached") {
		t.Fatalf("the truncated name search is not named as budget-reached:\n%s", section)
	}
	if strings.Contains(section, "not-found") {
		t.Fatalf("a search that stopped at its budget claimed the inode has no name:\n%s", section)
	}
	if !strings.Contains(out, "incomplete") {
		t.Fatalf("the report has no incomplete section for a budget-truncated search:\n%s", out)
	}
	if !strings.Contains(section, "watches 3, instances 3, processes 2") {
		t.Fatalf("a name-search budget changed the watch counts:\n%s", section)
	}
}

func TestByPathShowsSymlinkAsAnAliasNotADirectName(t *testing.T) {
	_, real, watched := pathTree(t)
	link := filepath.Join(real, "data", "alias.txt")
	if err := os.Symlink(watched, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	fixture := writeFixture(t, watching(t, watched))
	out, errOut, code := runByPath(t, fixture, real, "-paths-all")
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := byPathSection(t, out)
	if !strings.Contains(section, "watches 1, instances 1, processes 1") {
		t.Fatalf("the symlink fixture did not produce one single-watch group:\n%s", section)
	}
	var sawLink, sawDirect bool
	for _, line := range strings.Split(section, "\n") {
		if !strings.Contains(line, "name") {
			continue
		}
		if strings.Contains(line, link) {
			sawLink = true
			if !strings.Contains(line, "via symlink") {
				t.Fatalf("the symlink name was not marked via symlink: %q", line)
			}
		}
		if strings.Contains(line, watched) {
			sawDirect = true
			if !strings.Contains(line, "direct") || strings.Contains(line, "via symlink") {
				t.Fatalf("the real file name is not marked direct: %q", line)
			}
		}
	}
	if !sawLink || !sawDirect {
		t.Fatalf("missing name lines (link=%v direct=%v):\n%s", sawLink, sawDirect, section)
	}
}

// TestRenderByPathWithoutAnswerIsNamed is the defensive edge: if a caller ever
// builds groups without path answers, the section says it did not search
// instead of presenting the inode as unnamed.
func TestRenderByPathWithoutAnswerIsNamed(t *testing.T) {
	var buf strings.Builder
	p := &printer{w: &buf}
	rep := repeat.Report{Groups: []repeat.Group{{
		Key: procscan.Key{Dev: 1, Ino: 2}, Watches: 1, Instances: 1, Processes: 1,
		Holders: []repeat.Holder{{PID: 7, FD: 4, WD: 1, Comm: "x"}},
	}}, Watches: 1}
	renderByPath(p, rep, 4242, true, procscan.Walk{})
	if p.err != nil {
		t.Fatalf("render error: %v", p.err)
	}
	if !strings.Contains(buf.String(), "not searched") {
		t.Fatalf("a group without a path answer was not disclosed:\n%s", buf.String())
	}
}

// ---------- real side effect: two real processes watching one real file ----------

// TestByPathFixtureProcess is the child: it opens one or more real inotify
// instances, adds a watch on the target to each, records (fd, wd) in the ready
// file by rename, and holds them until stdin closes.
func TestByPathFixtureProcess(t *testing.T) {
	if os.Getenv("WATCHWHY_BYPATH_FIXTURE") != "1" {
		return
	}
	target := os.Getenv("WATCHWHY_BYPATH_TARGET")
	ready := os.Getenv("WATCHWHY_BYPATH_READY")
	n, err := strconv.Atoi(os.Getenv("WATCHWHY_BYPATH_INSTANCES"))
	if err != nil || n <= 0 {
		t.Fatalf("bad instance count: %q", os.Getenv("WATCHWHY_BYPATH_INSTANCES"))
	}
	var body strings.Builder
	for i := 0; i < n; i++ {
		fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
		if err != nil {
			t.Fatalf("inotify_init1: %v", err)
		}
		wd, err := syscall.InotifyAddWatch(fd, target, syscall.IN_ALL_EVENTS)
		if err != nil {
			t.Fatalf("add_watch %s: %v", target, err)
		}
		fmt.Fprintf(&body, "%d %d\n", fd, wd)
	}
	tmp := ready + ".tmp"
	if err := os.WriteFile(tmp, []byte(body.String()), 0o644); err != nil {
		t.Fatalf("write ready: %v", err)
	}
	if err := os.Rename(tmp, ready); err != nil {
		t.Fatalf("publish ready: %v", err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

type watcherChild struct {
	pid  int
	cmd  *exec.Cmd
	in   io.WriteCloser
	log  *strings.Builder
	rows [][2]int // (fd, wd) per instance
}

func startWatcherChild(t *testing.T, target, dir, name string, instances int) *watcherChild {
	t.Helper()
	ready := filepath.Join(dir, name+".ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestByPathFixtureProcess$")
	cmd.Env = append(os.Environ(),
		"WATCHWHY_BYPATH_FIXTURE=1",
		"WATCHWHY_BYPATH_TARGET="+target,
		"WATCHWHY_BYPATH_READY="+ready,
		"WATCHWHY_BYPATH_INSTANCES="+strconv.Itoa(instances),
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("%s stdin pipe: %v", name, err)
	}
	log := &strings.Builder{}
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s start: %v", name, err)
	}
	child := &watcherChild{pid: cmd.Process.Pid, cmd: cmd, in: stdin, log: log}
	done := false
	t.Cleanup(func() {
		if !done {
			_ = stdin.Close()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Logf("%s output: %s", name, log.String())
		}
	})

	deadline := time.Now().Add(20 * time.Second)
	var body string
	for {
		raw, err := os.ReadFile(ready)
		if err == nil && len(raw) > 0 {
			body = string(raw)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never became ready: %s", name, log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			t.Fatalf("%s ready line %q is not (fd wd)", name, line)
		}
		fd, err1 := strconv.Atoi(f[0])
		wd, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			t.Fatalf("%s ready line %q is not numeric", name, line)
		}
		child.rows = append(child.rows, [2]int{fd, wd})
	}
	if len(child.rows) != instances {
		t.Fatalf("%s reported %d watch(es), want %d", name, len(child.rows), instances)
	}
	return child
}

// TestByPathAggregatesRealWatchesOfRealProcesses is the one a fixture cannot
// fake: two child processes hold real inotify watches on one real file (three
// instances in total), and the report built from the real /proc must put all
// three rows into one group with each pid/fd/wd listed.
func TestByPathAggregatesRealWatchesOfRealProcesses(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "watched.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	dev, ino := devInoOf(t, target)
	major, minor := fdinfo.SplitDev(dev)

	// Child A: two instances on the same inode. Child B: one instance. Three
	// watches, three instances, two processes.
	a := startWatcherChild(t, target, dir, "a", 2)
	b := startWatcherChild(t, target, dir, "b", 1)

	out, errOut, code := runWith(t, "-uid", strconv.Itoa(os.Getuid()),
		"-paths", "-by-path", "-paths-root", dir)
	// A non-root runner can legitimately fail to read another same-UID
	// process's fdinfo; the real watches are still present, and the report
	// must say incomplete rather than pretend the account is whole.
	if code != exitOK && code != exitIncomplete {
		t.Fatalf("exit %d, want 0 or %d; stderr %q\n%s", code, exitIncomplete, errOut, out)
	}
	section := byPathSection(t, out)
	if !strings.Contains(section, fmt.Sprintf("%d:%d ino %d", major, minor, ino)) {
		t.Fatalf("no group for the real watched inode %d:%d/%d:\n%s", major, minor, ino, section)
	}
	if !strings.Contains(section, "watches 3, instances 3, processes 2") {
		t.Fatalf("real watches were not aggregated to 3 / 3 / 2:\n%s", section)
	}
	if !strings.Contains(section, target) || !strings.Contains(section, "direct") {
		t.Fatalf("the real watched path is not named as direct:\n%s", section)
	}
	for _, c := range []*watcherChild{a, b} {
		for _, row := range c.rows {
			fd, wd := row[0], row[1]
			line := holderRow(section, c.pid, fd)
			if line == nil {
				t.Fatalf("no holder row for real pid %d fd %d (wd %d):\n%s", c.pid, fd, wd, section)
			}
			if line[2] != strconv.Itoa(wd) || line[3] == "" {
				t.Fatalf("holder row for pid %d fd %d = %v, want wd %d and a command", c.pid, fd, line, wd)
			}
		}
	}

	for _, c := range []*watcherChild{a, b} {
		if err := c.in.Close(); err != nil {
			t.Fatalf("close child %d stdin: %v", c.pid, err)
		}
		if err := c.cmd.Wait(); err != nil {
			t.Fatalf("child %d exit: %v\n%s", c.pid, err, c.log.String())
		}
	}
}
