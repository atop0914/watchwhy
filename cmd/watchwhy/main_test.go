//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		// A value with no newline and no tab is a link target, not file content.
		// readlink(2) on an inotify descriptor returns "anon_inode:inotify", and
		// that is the only way to tell an empty instance from a plain file.
		if strings.HasPrefix(body, "link:") {
			if err := os.Symlink(strings.TrimPrefix(body, "link:"), p); err != nil {
				t.Fatalf("symlink %s: %v", rel, err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

// ledger is a complete fixture: three readable limits, one process holding a
// watch, and one process of the same UID holding nothing but a plain descriptor.
func ledger() map[string]string {
	return map[string]string{
		"sys/max_user_watches":   "65536\n",
		"sys/max_user_instances": "128\n",
		"sys/max_queued_events":  "16384\n",
		"proc/100/status":        "Name:\thelper\nUid:\t4242\t4242\t4242\t4242\n",
		"proc/100/comm":          "helper\n",
		"proc/100/fd/4":          "link:anon_inode:inotify",
		"proc/100/fdinfo/4":      "inotify wd:1 ino:100 sdev:4f mask:fff ignored_mask:0\n",
		"proc/101/status":        "Name:\tidle\nUid:\t4242\t4242\t4242\t4242\n",
		"proc/101/comm":          "idle\n",
		"proc/101/fd/3":          "link:/tmp/a-file",
		"proc/101/fdinfo/3":      "pos:\t0\nflags:\t02\n",
	}
}

func runWith(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut strings.Builder
	code = run(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

// tailOfLineWith returns the last field of the first line containing label,
// which is how a padded table is read back.
func tailOfLineWith(text, label string) string {
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, label) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			return ""
		}
		return fields[len(fields)-1]
	}
	return ""
}

// fieldsOfLineWith returns the fields of the first line containing label, with
// the padding stripped: the only way to check column order in a padded table.
func fieldsOfLineWith(text, label string) []string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, label) {
			return strings.Fields(line)
		}
	}
	return nil
}

func TestUsageErrors(t *testing.T) {
	cases := [][]string{
		{"-uid", "abc"},
		{"-uid", "-1"},
		{"-nope"},
		{"somewhere"}, // a positional argument is a question we do not answer yet
	}
	for _, args := range cases {
		out, errOut, code := runWith(t, args...)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d (stdout %q)", args, code, exitUsage, out)
		}
		if errOut == "" {
			t.Fatalf("%v: exit 2 with no message", args)
		}
		if out != "" {
			t.Fatalf("%v: wrote a report for a malformed command: %q", args, out)
		}
	}
}

func TestCompleteLedgerExitsZero(t *testing.T) {
	root := writeFixture(t, ledger())
	out, errOut, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	for _, want := range []string{
		"max_user_watches", "65536",
		"max_user_instances", "128",
		"max_queued_events", "16384",
		"subject uid", "4242",
		"helper",
		"65535 left of 65536",
		"127 left of 128",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report is missing %q:\n%s", want, out)
		}
	}
	// The table is padded, so the number is checked on its own line rather than
	// as part of a sentence.
	for label, want := range map[string]string{"watches in use": "1", "instances in use": "1"} {
		if got := tailOfLineWith(out, label); got != want {
			t.Fatalf("%q line ends with %q, want %q:\n%s", label, got, want, out)
		}
	}
	if strings.Contains(out, "incomplete") {
		t.Fatalf("complete ledger reported as incomplete:\n%s", out)
	}
	// The idle process spends nothing, so it is not a row — but it must still be
	// accounted for, otherwise the table reads like the whole account.
	if strings.Contains(out, "idle") {
		t.Fatalf("a process holding nothing was listed as a holder:\n%s", out)
	}
	if !strings.Contains(out, "1 other process(es)") {
		t.Fatalf("the idle process is neither listed nor counted:\n%s", out)
	}
}

func TestUnreadableLimitExitsThreeAndSaysWhich(t *testing.T) {
	files := ledger()
	delete(files, "sys/max_user_instances")
	root := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d", code, exitIncomplete)
	}
	if !strings.Contains(out, "max_user_instances") || !strings.Contains(out, "unreadable") {
		t.Fatalf("report does not name the unreadable limit:\n%s", out)
	}
	// The dangerous rendering: an unreadable instance limit shown as "0 left".
	if strings.Contains(out, "0 left of") {
		t.Fatalf("an unknown limit was rendered as an exhausted one:\n%s", out)
	}
	if !strings.Contains(out, "127 left of 128") {
		// The watches limit is still readable and must still be shown; one
		// unknown limit does not make the others unknown.
		if !strings.Contains(out, "65535 left of 65536") {
			t.Fatalf("readable limits disappeared when one was unreadable:\n%s", out)
		}
	}
}

func TestOverTheLimitIsSaidOutLoud(t *testing.T) {
	// Lowering a limit leaves existing watches in place, so "over" is a real
	// state and must not be rendered as a negative headroom.
	files := ledger()
	files["sys/max_user_instances"] = "0\n"
	root := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitOK {
		t.Fatalf("exit %d, want 0 (the ledger is complete, just full)", code)
	}
	if !strings.Contains(out, "over by 1") {
		t.Fatalf("no over-limit line:\n%s", out)
	}
}

func TestUnreadableProcessTableIsFatalNotZero(t *testing.T) {
	root := writeFixture(t, ledger())
	out, errOut, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "nope"), "-sys", filepath.Join(root, "sys"))
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d", code, exitIncomplete)
	}
	if out != "" {
		t.Fatalf("printed a ledger without reading the table:\n%s", out)
	}
	if !strings.Contains(errOut, "cannot list") {
		t.Fatalf("stderr = %q, want it to name the failed read", errOut)
	}
}

func TestRealRunMatchesTheRealKernel(t *testing.T) {
	for _, name := range []string{"max_user_watches", "max_user_instances"} {
		raw, err := os.ReadFile(filepath.Join("/proc/sys/fs/inotify", name))
		if err != nil {
			t.Fatalf("cannot read the kernel's own %s: %v", name, err)
		}
		want := strings.TrimSpace(string(raw))
		out, errOut, code := runWith(t)
		// Exit 3 is legitimate here: as a non-root user, fdinfo of a same-UID
		// process can still be denied (a program that dropped dumpability, or one
		// in another user namespace — GitHub's runner hits this). What must hold
		// is that the report says so instead of quietly printing a smaller total.
		if code != exitOK && code != exitIncomplete {
			t.Fatalf("exit %d, want 0 or 3; stderr %q\n%s", code, errOut, out)
		}
		if code == exitIncomplete && !strings.Contains(out, "incomplete") {
			t.Fatalf("exit 3 without an incomplete section:\n%s", out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("report does not carry the kernel's own %s (%s):\n%s", name, want, out)
		}
		if !strings.Contains(out, name) {
			t.Fatalf("report does not name %s:\n%s", name, out)
		}
	}
	// The subject line must carry the UID we are actually running as, not a
	// default copied from somewhere.
	out, _, _ := runWith(t, "-uid", strconv.Itoa(os.Getuid()))
	if !strings.Contains(out, "subject uid") {
		t.Fatalf("no subject line:\n%s", out)
	}
	if !strings.Contains(out, "headroom") {
		t.Fatalf("no headroom section:\n%s", out)
	}
}

func TestNoHoldersWithGapsDoesNotClaimNothingIsHeld(t *testing.T) {
	// The sentence "no process holds one" is only sayable when every process was
	// read. With a gap, the unreadable process is exactly the candidate holder.
	files := ledger()
	delete(files, "proc/100/fd/4")
	delete(files, "proc/100/fdinfo/4")
	delete(files, "proc/101/fd/3")
	delete(files, "proc/101/fdinfo/3")
	files["proc/300/status"] = "Name:\tmystery\n" // no Uid line: unidentifiable
	root := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d", code, exitIncomplete)
	}
	if strings.Contains(out, "no process of uid") {
		t.Fatalf("claimed nothing is held while a process was unreadable:\n%s", out)
	}
	if !strings.Contains(out, "could not be read") {
		t.Fatalf("no qualified sentence about the gaps:\n%s", out)
	}
	if !strings.Contains(out, "pid 300") {
		t.Fatalf("the gap is not named:\n%s", out)
	}
}

// ---------- attribution: identity, filtering, budgets ----------

// oneWatch is one fdinfo watch line in the kernel's own format.
func oneWatch(wd int) string {
	return "inotify wd:" + strconv.FormatInt(int64(wd), 16) + " ino:100 sdev:4f mask:fff ignored_mask:0\n"
}

// emptyFDInfo is byte-for-byte what the kernel prints for an inotify descriptor
// with no watches. It is indistinguishable from a plain file's fdinfo, which is
// why readlink and not this file decides what the descriptor is.
const emptyFDInfo = "pos:\t0\nflags:\t02000000\n"

// holders3 has three processes of the subject UID: one watch, three watches on
// a single instance, and one process that holds nothing.
func holders3() map[string]string {
	files := ledger()
	files["proc/200/status"] = "Name:\tbusy\nUid:\t4242\t4242\t4242\t4242\n"
	files["proc/200/comm"] = "busy\n"
	files["proc/200/fd/4"] = "link:anon_inode:inotify"
	files["proc/200/fdinfo/4"] = oneWatch(1) + oneWatch(2) + oneWatch(3)
	return files
}

func TestSetuidHolderIsChargedToItsRealUID(t *testing.T) {
	files := ledger()
	files["proc/100/status"] = "Name:\tsudoish\nUid:\t4242\t0\t4242\t4242\n"
	root := writeFixture(t, files)
	out, errOut, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	// The kernel charges inotify to the real UID. Printing the effective one
	// would send the reader to root's budget, where this process never appears.
	if !strings.Contains(out, "runs as uid 0 (effective), charged to uid 4242 (real)") {
		t.Fatalf("no identity note for a setuid holder:\n%s", out)
	}
	if got := tailOfLineWith(out, "watches in use"); got != "1" {
		t.Fatalf("the setuid process did not pay into the real uid's ledger (watches %q):\n%s", got, out)
	}
}

func TestSameUIDHolderGetsNoIdentityNote(t *testing.T) {
	// Reverse of the note above: a line that appears on every row is a line
	// nobody reads, and it would make the real case harder to spot.
	root := writeFixture(t, ledger())
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	if strings.Contains(out, "identity") || strings.Contains(out, "charged to uid") {
		t.Fatalf("identity note on a process whose two uids are equal:\n%s", out)
	}
}

func TestMinWatchesFiltersRowsNotTheLedger(t *testing.T) {
	root := writeFixture(t, holders3())
	proc, sys := filepath.Join(root, "proc"), filepath.Join(root, "sys")

	all, _, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys)
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, all)
	}
	if !strings.Contains(all, "helper") || !strings.Contains(all, "busy") {
		t.Fatalf("the unfiltered table is missing a holder:\n%s", all)
	}

	out, _, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys, "-min-watches", "3")
	if code != exitOK {
		t.Fatalf("exit %d, want 0 with a filter\n%s", code, out)
	}
	if strings.Contains(out, "helper") {
		t.Fatalf("a holder with 1 watch was listed under -min-watches 3:\n%s", out)
	}
	// The boundary is inclusive: a process holding exactly 3 must stay. A filter
	// that loses its own threshold hides the row the user asked for.
	if !strings.Contains(out, "busy") {
		t.Fatalf("a holder with exactly 3 watches was filtered out by -min-watches 3:\n%s", out)
	}
	// The numbers are the ledger, not the view. Filtering them here is the
	// mistake that silently shrinks an account and turns it into headroom.
	for label, want := range map[string]string{"watches in use": "4", "instances in use": "2"} {
		if got := tailOfLineWith(out, label); got != want {
			t.Fatalf("%q = %q under -min-watches 3, want %q:\n%s", label, got, want, out)
		}
	}
	if !strings.Contains(out, "1 other process(es) of this uid hold no inotify descriptor") {
		t.Fatalf("the count of processes holding nothing changed under a display filter:\n%s", out)
	}
	if !strings.Contains(out, "1 holder(s) with fewer than 3 watch(es) are not listed") {
		t.Fatalf("the filter hid a row without saying so:\n%s", out)
	}
}

func TestMinWatchesAboveEveryHolderKeepsBothNumbers(t *testing.T) {
	root := writeFixture(t, holders3())
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"),
		"-min-watches", "99")
	if code != exitOK {
		t.Fatalf("exit %d, want 0 (the ledger is complete, the view is empty)\n%s", code, out)
	}
	if strings.Contains(out, "helper") || strings.Contains(out, "busy") {
		t.Fatalf("a row survived a filter no holder can pass:\n%s", out)
	}
	// Two processes do hold instances, so the confident sentence would be false
	// here even though the table is empty. This is the trap of filtering first.
	if strings.Contains(out, "no process of uid") {
		t.Fatalf("an empty filtered table was reported as an empty ledger:\n%s", out)
	}
	if !strings.Contains(out, "2 holder(s) with fewer than 99 watch(es) are not listed") {
		t.Fatalf("both hidden holders are not accounted for:\n%s", out)
	}
	for label, want := range map[string]string{"watches in use": "4", "instances in use": "2"} {
		if got := tailOfLineWith(out, label); got != want {
			t.Fatalf("%q = %q, want %q:\n%s", label, got, want, out)
		}
	}
}

func TestEmptyInstancesSpendTheInstanceLimitAndNoWatches(t *testing.T) {
	// Three descriptors, none of them watching anything. The instance limit is
	// the one that runs out first on machines with many small watchers, so this
	// shape has to be counted as 3 instances and 0 watches.
	files := ledger()
	delete(files, "proc/100/fd/4")
	delete(files, "proc/100/fdinfo/4")
	files["proc/100/comm"] = "opened-only\n"
	for _, fd := range []string{"3", "5", "7"} {
		files["proc/100/fd/"+fd] = "link:anon_inode:inotify"
		files["proc/100/fdinfo/"+fd] = emptyFDInfo
	}
	root := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	for label, want := range map[string]string{"instances in use": "3", "watches in use": "0"} {
		if got := tailOfLineWith(out, label); got != want {
			t.Fatalf("%q = %q, want %q:\n%s", label, got, want, out)
		}
	}
	if !strings.Contains(out, "opened-only") {
		t.Fatalf("a process holding three empty instances is not listed:\n%s", out)
	}
	if !strings.Contains(out, "125 left of 128") {
		t.Fatalf("three instances did not consume three of the instance limit:\n%s", out)
	}
}

func TestWatchesAndInstancesAreCountedApart(t *testing.T) {
	// One instance with three watches plus one empty instance is 2 instances and
	// 3 watches. Adding the two counters, or counting watches per descriptor,
	// both produce a number a reader cannot recompute from the table.
	files := ledger()
	files["proc/100/fdinfo/4"] = oneWatch(1) + oneWatch(2) + oneWatch(3)
	files["proc/100/fd/9"] = "link:anon_inode:inotify"
	files["proc/100/fdinfo/9"] = emptyFDInfo
	root := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys"))
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	for label, want := range map[string]string{"instances in use": "2", "watches in use": "3"} {
		if got := tailOfLineWith(out, label); got != want {
			t.Fatalf("%q = %q, want %q:\n%s", label, got, want, out)
		}
	}
	// Column order, not just totals: a row whose two counters are swapped makes
	// the table unrecomputable while every aggregate still adds up.
	row := fieldsOfLineWith(out, "helper")
	if len(row) < 4 || row[0] != "100" || row[1] != "3" || row[2] != "2" || row[3] != "helper" {
		t.Fatalf("holder row = %v, want [100 3 2 helper] (pid, watches, instances, command):\n%s", row, out)
	}
}

func TestProcessBudgetSaysLowerBoundAndExitsThree(t *testing.T) {
	root := writeFixture(t, holders3())
	proc, sys := filepath.Join(root, "proc"), filepath.Join(root, "sys")
	out, _, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys,
		"-budget-procs", "1")
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d: a partial scan is not an answer\n%s", code, exitIncomplete, out)
	}
	if !strings.Contains(out, "stopped at the 1-entry process budget") {
		t.Fatalf("the truncation is not named:\n%s", out)
	}
	if !strings.Contains(out, "lower bound") {
		t.Fatalf("a truncated total was printed as a total:\n%s", out)
	}
	// The scan genuinely saw less: one process, one watch.
	if got := tailOfLineWith(out, "watches in use"); got != "1" {
		t.Fatalf("watches in use = %q, want the one process that was read\n%s", got, out)
	}

	// Reverse: with room, the same fixture is complete and never says so.
	full, _, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys)
	if code != exitOK {
		t.Fatalf("exit %d, want 0 without a budget\n%s", code, full)
	}
	if strings.Contains(full, "lower bound") {
		t.Fatalf("a complete scan called itself a lower bound:\n%s", full)
	}
}

func TestDescriptorBudgetSaysLowerBoundAndExitsThree(t *testing.T) {
	files := ledger()
	files["proc/100/fd/3"] = "link:/tmp/a-file" // sorts before the inotify fd
	files["proc/100/fdinfo/3"] = "pos:\t0\nflags:\t02\n"
	root := writeFixture(t, files)
	proc, sys := filepath.Join(root, "proc"), filepath.Join(root, "sys")
	out, _, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys, "-budget-fds", "1")
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d\n%s", code, exitIncomplete, out)
	}
	if !strings.Contains(out, "pid 100: stopped at the 1-descriptor budget") {
		t.Fatalf("the per-process truncation is not named:\n%s", out)
	}
	if !strings.Contains(out, "lower bound") {
		t.Fatalf("a truncated process was reported as a whole one:\n%s", out)
	}
	// The inotify descriptor is the one past the budget, so the count really is
	// lower than the truth rather than merely flagged as such.
	if got := tailOfLineWith(out, "watches in use"); got != "0" {
		t.Fatalf("watches in use = %q, want 0 (the descriptor was never read)\n%s", got, out)
	}

	full, _, code := runWith(t, "-uid", "4242", "-proc", proc, "-sys", sys)
	if code != exitOK {
		t.Fatalf("exit %d, want 0 without a budget\n%s", code, full)
	}
	if got := tailOfLineWith(full, "watches in use"); got != "1" {
		t.Fatalf("watches in use = %q without a budget, want 1\n%s", got, full)
	}
}

func TestBadBudgetsAreUsageErrors(t *testing.T) {
	// A budget of zero would read nothing and answer "nothing is held", which is
	// the empty-result failure this project exists to avoid.
	for _, args := range [][]string{
		{"-min-watches", "-1"},
		{"-budget-procs", "0"},
		{"-budget-procs", "-5"},
		{"-budget-fds", "0"},
	} {
		out, errOut, code := runWith(t, args...)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, exitUsage, out)
		}
		if errOut == "" {
			t.Fatalf("%v: exit 2 with no message", args)
		}
		if out != "" {
			t.Fatalf("%v: printed a ledger for a malformed command:\n%s", args, out)
		}
	}
}
