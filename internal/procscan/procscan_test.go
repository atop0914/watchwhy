//go:build linux

package procscan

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
)

// ---------- fixture tree ----------

type fixture struct {
	t    *testing.T
	root string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{t: t, root: t.TempDir()}
}

func (f *fixture) mkdir(parts ...string) string {
	f.t.Helper()
	p := filepath.Join(append([]string{f.root}, parts...)...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		f.t.Fatalf("mkdir %s: %v", p, err)
	}
	return p
}

func (f *fixture) write(rel string, body string) {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", p, err)
	}
}

// link creates the fd entry: readlink(2) on this path is how an inotify
// descriptor is recognised at all.
func (f *fixture) link(rel, target string) {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.Symlink(target, p); err != nil {
		f.t.Fatalf("symlink %s: %v", p, err)
	}
}

func statusBody(real, eff int) string {
	return "Name:\thelper\nUid:\t" + strconv.Itoa(real) + "\t" + strconv.Itoa(eff) + "\t" + strconv.Itoa(real) + "\t" + strconv.Itoa(real) + "\n"
}

func inotifyLine(wd int, ino uint64) string {
	return "inotify wd:" + strconv.FormatInt(int64(wd), 16) + " ino:" + strconv.FormatUint(ino, 16) +
		" sdev:4f mask:fff ignored_mask:0 fhandle-bytes:8 fhandle-type:1 f_handle:00ff\n"
}

// ---------- fixture-only assertions ----------

func TestScanKeepsOnlyTheSubjectUID(t *testing.T) {
	f := newFixture(t)
	// pid 100: our uid, two watches on one descriptor.
	f.write("100/status", statusBody(1000, 1000))
	f.write("100/comm", "helper\n")
	f.link("100/fd/4", "anon_inode:inotify")
	f.write("100/fdinfo/4", inotifyLine(1, 0x100)+inotifyLine(2, 0x200))
	// pid 101: same uid, an inotify descriptor with one watch, plus a plain fd.
	f.write("101/status", statusBody(1000, 1000))
	f.write("101/comm", "second\n")
	f.link("101/fd/3", "/tmp/a-file")
	f.write("101/fdinfo/3", "pos:\t0\nflags:\t02\n")
	f.link("101/fd/7", "anon_inode:inotify")
	f.write("101/fdinfo/7", inotifyLine(1, 0x300))
	// pid 200: another account, must be invisible.
	f.write("200/status", statusBody(0, 0))
	f.write("200/comm", "rooty\n")
	f.link("200/fd/4", "anon_inode:inotify")
	f.write("200/fdinfo/4", inotifyLine(1, 0x400)+inotifyLine(2, 0x500)+inotifyLine(3, 0x600))
	// The table also holds non-process names.
	f.mkdir("self")
	f.mkdir("net")
	f.write("uptime", "1 2\n")

	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Processes) != 2 {
		t.Fatalf("processes = %d (%+v), want 2", len(got.Processes), got.Processes)
	}
	if got.WatchCount() != 3 {
		t.Fatalf("watches = %d, want 3 (the other account's three must not be counted)", got.WatchCount())
	}
	if got.InstanceCount() != 2 {
		t.Fatalf("instances = %d, want 2 (the plain descriptor is not an instance)", got.InstanceCount())
	}
	if !got.Complete() {
		t.Fatalf("scan reported gaps on a clean fixture: %+v", got.Gaps)
	}
	if got.Processes[0].PID != 100 || got.Processes[1].PID != 101 {
		t.Fatalf("order = %d,%d, want ascending", got.Processes[0].PID, got.Processes[1].PID)
	}
	if got.Processes[0].Comm != "helper" {
		t.Fatalf("comm = %q", got.Processes[0].Comm)
	}
}

func TestVanishedProcessIsNotAGap(t *testing.T) {
	// A directory that exists with no status file is a process on its way out:
	// /proc drops the files before the directory. Counting that as unreadable
	// would make every scan on a busy machine incomplete.
	f := newFixture(t)
	f.mkdir("300")
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Gaps) != 0 {
		t.Fatalf("gaps = %+v, want none for a vanished process", got.Gaps)
	}
	if !got.Complete() {
		t.Fatal("Complete = false for a vanished process")
	}
}

func TestStatusWithoutUIDIsAGap(t *testing.T) {
	// The other side of the same coin: the file is there but we cannot tell
	// whose process it is. That one *is* a gap, because it might be ours.
	f := newFixture(t)
	f.write("300/status", "Name:\tmystery\n")
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Gaps) != 1 || got.Gaps[0].PID != 300 {
		t.Fatalf("gaps = %+v, want one gap for pid 300", got.Gaps)
	}
	if !strings.Contains(got.Gaps[0].Reason, "no Uid line") {
		t.Fatalf("reason = %q", got.Gaps[0].Reason)
	}
	if got.Complete() {
		t.Fatal("Complete = true with an unidentifiable process")
	}
}

func TestEmptyTableIsComplete(t *testing.T) {
	// Nothing to report is a complete answer, not an incomplete one. If this
	// went the other way, every quiet container would exit non-zero.
	f := newFixture(t)
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Gaps) != 0 || len(got.Processes) != 0 {
		t.Fatalf("got %+v / %+v, want empty", got.Processes, got.Gaps)
	}
	if !got.Complete() {
		t.Fatal("Complete = false on an empty table")
	}
}

func TestBrokenWatchLineBecomesAGap(t *testing.T) {
	f := newFixture(t)
	f.write("100/status", statusBody(1000, 1000))
	f.write("100/comm", "broken\n")
	f.link("100/fd/4", "anon_inode:inotify")
	f.write("100/fdinfo/4", inotifyLine(1, 0x100)+"inotify wd:2 ino:200 sdev:4f\n")
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Gaps) != 1 {
		t.Fatalf("gaps = %+v, want one for the broken line", got.Gaps)
	}
	if got.WatchCount() != 0 {
		t.Fatalf("watches = %d; a descriptor with a broken line must not contribute a plausible partial count", got.WatchCount())
	}
}

func TestSetuidProcessIsReportedWithBothUIDs(t *testing.T) {
	// A sudo'd process holds its watches against the account that started it.
	// We must attribute it to the real UID and say the effective one differs,
	// because that is the case where "why is root out of watches" is really
	// "why is my account out of watches".
	f := newFixture(t)
	f.write("100/status", statusBody(1000, 0))
	f.write("100/comm", "sudo-ish\n")
	f.link("100/fd/4", "anon_inode:inotify")
	f.write("100/fdinfo/4", inotifyLine(1, 0x100))
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Processes) != 1 {
		t.Fatalf("processes = %+v, want the real UID to own it", got.Processes)
	}
	p := got.Processes[0]
	if p.RealUID != 1000 || p.EffUID != 0 {
		t.Fatalf("uids = %d/%d, want 1000/0", p.RealUID, p.EffUID)
	}
	// And it must not show up in root's budget.
	root, err := Scan(f.root, 0, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(root.Processes) != 0 {
		t.Fatalf("root sees %+v; a setuid process must not be charged to root", root.Processes)
	}
}

func TestProcessBudgetTruncatesAndSaysSo(t *testing.T) {
	f := newFixture(t)
	for _, pid := range []int{100, 101, 102} {
		f.write(strconv.Itoa(pid)+"/status", statusBody(1000, 1000))
		f.write(strconv.Itoa(pid)+"/comm", "p\n")
	}
	got, err := Scan(f.root, 1000, Options{MaxProcesses: 2})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Truncations) != 1 {
		t.Fatalf("truncations = %+v, want exactly one for the process budget", got.Truncations)
	}
	if cut := got.Truncations[0]; cut.Kind != KindProcesses || cut.Limit != 2 || cut.PID != 0 {
		t.Fatalf("truncation = %+v, want {PID:0 Kind:%s Limit:2}", cut, KindProcesses)
	}
	// A budget is our own stop, not the kernel's refusal. Calling it a gap would
	// put a limit we chose into the section that blames permission.
	if len(got.Gaps) != 0 {
		t.Fatalf("gaps = %+v, want none: a budget is not an unreadable process", got.Gaps)
	}
	if got.Complete() {
		t.Fatal("Complete = true on a truncated scan")
	}
}

func TestFDsPerProcessBudgetTruncatesAndSaysSo(t *testing.T) {
	f := newFixture(t)
	f.write("100/status", statusBody(1000, 1000))
	f.write("100/comm", "manyfds\n")
	for i := 3; i < 7; i++ {
		f.link("100/fd/"+strconv.Itoa(i), "/tmp/a-file")
		f.write("100/fdinfo/"+strconv.Itoa(i), "pos:\t0\nflags:\t02\n")
	}
	// The inotify descriptor sorts last, so the budget stops before it: the
	// lowered count below is the reason a truncated number may not be printed
	// as a total.
	f.link("100/fd/7", "anon_inode:inotify")
	f.write("100/fdinfo/7", inotifyLine(1, 0x100))
	got, err := Scan(f.root, 1000, Options{MaxFDsPerProc: 2})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Truncations) != 1 {
		t.Fatalf("truncations = %+v, want one for the descriptor budget", got.Truncations)
	}
	if cut := got.Truncations[0]; cut.Kind != KindDescriptors || cut.PID != 100 || cut.Limit != 2 {
		t.Fatalf("truncation = %+v, want {PID:100 Kind:%s Limit:2}", cut, KindDescriptors)
	}
	if len(got.Gaps) != 0 {
		t.Fatalf("gaps = %+v, want none: our own budget is not a refusal", got.Gaps)
	}
	if got.Complete() {
		t.Fatal("Complete = true after stopping inside a process")
	}
	if got.InstanceCount() != 0 || got.WatchCount() != 0 {
		t.Fatalf("instances=%d watches=%d, want 0/0: the descriptor past the budget was never read", got.InstanceCount(), got.WatchCount())
	}
}

func TestHoldersExcludesProcessesThatSpendNothing(t *testing.T) {
	f := newFixture(t)
	f.write("100/status", statusBody(1000, 1000))
	f.write("100/comm", "spender\n")
	f.link("100/fd/4", "anon_inode:inotify")
	f.write("100/fdinfo/4", inotifyLine(1, 0x100))
	f.write("101/status", statusBody(1000, 1000))
	f.write("101/comm", "bystander\n")
	f.link("101/fd/3", "/tmp/a-file")
	f.write("101/fdinfo/3", "pos:\t0\nflags:\t02\n")
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Processes) != 2 {
		t.Fatalf("processes = %d, want both read", len(got.Processes))
	}
	holders := got.Holders()
	if len(holders) != 1 || holders[0].Comm != "spender" {
		t.Fatalf("holders = %+v, want only the process with a descriptor", holders)
	}
}

func TestEmptyInstanceStillCountsAsAHolder(t *testing.T) {
	// An inotify descriptor with no watches consumes the instance limit. Dropping
	// it from the holder list would hide exactly the budget that runs out first
	// on machines with many small watchers.
	f := newFixture(t)
	f.write("100/status", statusBody(1000, 1000))
	f.write("100/comm", "opened-only\n")
	f.link("100/fd/9", "anon_inode:inotify")
	// The kernel prints no inotify line for an instance with no watches: this
	// file is byte-for-byte what a plain descriptor's fdinfo looks like.
	f.write("100/fdinfo/9", "pos:\t0\nflags:\t02000000\n")
	got, err := Scan(f.root, 1000, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got.Holders()) != 1 {
		t.Fatalf("holders = %+v, want the descriptor counted even with 0 watches", got.Holders())
	}
	if got.InstanceCount() != 1 || got.WatchCount() != 0 {
		t.Fatalf("instances=%d watches=%d, want 1/0", got.InstanceCount(), got.WatchCount())
	}
}

// ---------- real side effects ----------

// TestFixtureProcess is not a test: it is the child process that holds real
// watches. It runs only when the environment asks for it.
func TestFixtureProcess(t *testing.T) {
	if os.Getenv("WATCHWHY_FIXTURE") != "1" {
		return
	}
	dir := os.Getenv("WATCHWHY_FIXTURE_DIR")
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify_init1: %v", err)
	}
	n := 0
	for _, name := range strings.Split(os.Getenv("WATCHWHY_FIXTURE_FILES"), ",") {
		if _, err := syscall.InotifyAddWatch(fd, filepath.Join(dir, name), syscall.IN_ALL_EVENTS); err != nil {
			t.Fatalf("add_watch %s: %v", name, err)
		}
		n++
	}
	// Write the marker through a rename: a reader that only tests for existence
	// can otherwise open the file in the window between create and write and see
	// an empty marker. That window is small, which is exactly how it survives
	// every local run and fails on a loaded runner.
	readyPath := filepath.Join(dir, "ready")
	tmp := readyPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(fd)+" "+strconv.Itoa(n)+"\n"), 0o644); err != nil {
		t.Fatalf("write ready: %v", err)
	}
	if err := os.Rename(tmp, readyPath); err != nil {
		t.Fatalf("publish ready: %v", err)
	}
	// Block until the parent closes stdin. A pipe, not a sleep: the parent must
	// see a live process, not a racing one.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestScanSeesWatchesHeldByARealProcess(t *testing.T) {
	dir := t.TempDir()
	files := []string{"a.txt", "b.txt", "c.txt"}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestFixtureProcess")
	cmd.Env = append(os.Environ(),
		"WATCHWHY_FIXTURE=1",
		"WATCHWHY_FIXTURE_DIR="+dir,
		"WATCHWHY_FIXTURE_FILES="+strings.Join(files, ","),
	)
	cmd.Dir = dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	out := &strings.Builder{}
	cmd.Stdout = out
	cmd.Stderr = out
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
			t.Logf("fixture output: %s", out.String())
		}
	})

	ready := filepath.Join(dir, "ready")
	deadline := time.Now().Add(20 * time.Second)
	var raw []byte
	for {
		if body, err := os.ReadFile(ready); err == nil && len(body) > 0 {
			raw = body
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture never became ready: %s", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 || fields[1] != strconv.Itoa(len(files)) {
		t.Fatalf("fixture reported %q, want it to have added %d watches", string(raw), len(files))
	}

	got, err := Scan(DefaultRoot, os.Getuid(), Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	var found *Process
	for i := range got.Processes {
		if got.Processes[i].PID == cmd.Process.Pid {
			found = &got.Processes[i]
		}
	}
	if found == nil {
		t.Fatalf("pid %d not in the scan of uid %d (%d processes seen)", cmd.Process.Pid, os.Getuid(), len(got.Processes))
	}
	if found.WatchCount() != len(files) {
		t.Fatalf("pid %d shows %d watches, want %d", found.PID, found.WatchCount(), len(files))
	}
	if len(found.Instances) != 1 {
		t.Fatalf("instances = %d, want 1", len(found.Instances))
	}
	// The inodes must be the ones we actually created: a count alone could come
	// from anywhere.
	seen := map[uint64]bool{}
	for _, w := range found.Instances[0].Watches {
		seen[w.Ino] = true
	}
	for _, name := range files {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		st := info.Sys().(*syscall.Stat_t)
		if !seen[st.Ino] {
			t.Fatalf("inode of %s (%d) missing from the reported watches: %+v", name, st.Ino, found.Instances[0].Watches)
		}
	}

	// Reverse: a different UID must not see this process at all.
	other, err := Scan(DefaultRoot, os.Getuid()+4242, Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	for _, p := range other.Processes {
		if p.PID == cmd.Process.Pid {
			t.Fatalf("pid %d leaked into another UID's budget", p.PID)
		}
	}

	stopped = true
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("fixture exit: %v\n%s", err, out.String())
	}
}

// ---------- scanning the real table ----------

func TestRealTableIsReadable(t *testing.T) {
	got, err := Scan(DefaultRoot, os.Getuid(), Options{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if got.ProcSeen == 0 {
		t.Fatal("saw zero processes in a live /proc; the scan is not reading anything")
	}
	if !strings.Contains(DefaultRoot, "proc") {
		t.Fatalf("unexpected default root %q", DefaultRoot)
	}
	// Our own process must be in there: we know it exists.
	self := os.Getpid()
	found := false
	for _, p := range got.Processes {
		if p.PID == self {
			found = true
		}
	}
	if !found {
		t.Fatalf("pid %d (the test binary) is missing from its own UID's scan", self)
	}
}
