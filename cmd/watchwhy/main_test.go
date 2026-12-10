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
