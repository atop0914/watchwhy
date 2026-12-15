//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/atop0914/watchwhy/internal/env"
	"github.com/atop0914/watchwhy/internal/limits"
)

// envLedger is the complete ledger plus the files the environment section
// reads. The two mount-namespace entries are ordinary files, so their inode
// numbers come from the filesystem: a hard link makes them equal, two files
// make them different, and a missing file makes the answer unknown.
func envLedger() map[string]string {
	files := ledger()
	files["proc/self/ns/mnt"] = "self-namespace\n"
	files["proc/1/ns/mnt"] = "pid1-namespace\n"
	files["proc/self/uid_map"] = "         0          0 4294967295\n"
	return files
}

func envArgs(root string, extra ...string) []string {
	args := []string{"-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys")}
	return append(args, extra...)
}

func fileIno(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s: stat returned no Stat_t", path)
	}
	return uint64(st.Ino)
}

func linkSameMount(t *testing.T, root string) {
	t.Helper()
	self := filepath.Join(root, "proc", "self", "ns", "mnt")
	pid1 := filepath.Join(root, "proc", "1", "ns", "mnt")
	if err := os.Remove(pid1); err != nil {
		t.Fatalf("remove pid1 ns: %v", err)
	}
	if err := os.Link(self, pid1); err != nil {
		t.Fatalf("link pid1 ns to self ns: %v", err)
	}
}

func environmentSection(t *testing.T, out string) string {
	t.Helper()
	const head = "\nenvironment\n"
	i := strings.Index(out, head)
	if i < 0 {
		t.Fatalf("no environment section in the report:\n%s", out)
	}
	rest := out[i+len(head):]
	if j := strings.Index(rest, "\n\n"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func envLine(t *testing.T, section, label string) string {
	t.Helper()
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), label) {
			return line
		}
	}
	t.Fatalf("environment section has no %q line:\n%s", label, section)
	return ""
}

func TestEnvironmentSectionFollowsLimitsWithThreeLines(t *testing.T) {
	root := writeFixture(t, envLedger())
	linkSameMount(t, root)
	out, errOut, code := runWith(t, envArgs(root)...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := environmentSection(t, out)
	if lines := strings.Split(section, "\n"); len(lines) != 3 {
		t.Fatalf("environment section has %d lines, want 3:\n%s", len(lines), section)
	}
	for _, label := range []string{"mount namespace", "limit writability", "user namespace"} {
		if line := envLine(t, section, label); strings.TrimSpace(line) == "" {
			t.Fatalf("environment line %q is empty:\n%s", label, section)
		}
	}
	limitsEnd := strings.Index(out, "max_queued_events")
	envStart := strings.Index(out, "\nenvironment\n")
	subject := strings.Index(out, "subject uid")
	if limitsEnd < 0 || envStart < 0 || subject < 0 {
		t.Fatalf("expected limits, environment and subject sections in:\n%s", out)
	}
	if limitsEnd >= envStart || envStart >= subject {
		t.Fatalf("environment section is not between the limits and the subject (%d, %d, %d):\n%s",
			limitsEnd, envStart, subject, out)
	}
}

func TestEnvironmentReportsSharedMountWritableLimitAndTrivialMapping(t *testing.T) {
	root := writeFixture(t, envLedger())
	linkSameMount(t, root)
	out, errOut, code := runWith(t, envArgs(root)...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := environmentSection(t, out)
	ino := fileIno(t, filepath.Join(root, "proc", "self", "ns", "mnt"))
	mount := envLine(t, section, "mount namespace")
	if !strings.Contains(mount, "same as pid 1") {
		t.Fatalf("a hard-linked namespace file is not reported as the pid 1 namespace: %q", mount)
	}
	if !strings.Contains(mount, "inode "+itoa(ino)) {
		t.Fatalf("mount line %q does not carry the inode %d it compared", mount, ino)
	}
	write := envLine(t, section, "limit writability")
	if !strings.Contains(write, string(limits.Writable)) {
		t.Fatalf("a file this process could open for writing is not reported writable: %q", write)
	}
	if strings.Contains(write, string(limits.ReadOnly)) {
		t.Fatalf("the writability line claims both answers: %q", write)
	}
	user := envLine(t, section, "user namespace")
	if !strings.Contains(user, "trivial (0 0 4294967295)") {
		t.Fatalf("the host mapping is not named as trivial: %q", user)
	}
	// Reverse of the unknown cases: the full identity mapping must say the
	// budget is shared with the host, or a reader assumes a container has its own.
	if !strings.Contains(user, "shares the host's budget") {
		t.Fatalf("a trivial mapping did not state that it shares the host's budget: %q", user)
	}
}

func TestEnvironmentDifferentMountNamespaceNeverSaysSameOrInitial(t *testing.T) {
	root := writeFixture(t, envLedger())
	out, errOut, code := runWith(t, envArgs(root)...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	section := environmentSection(t, out)
	mount := envLine(t, section, "mount namespace")
	if !strings.Contains(mount, "different from pid 1") {
		t.Fatalf("two distinct namespace files are not reported as different: %q", mount)
	}
	selfIno := fileIno(t, filepath.Join(root, "proc", "self", "ns", "mnt"))
	pid1Ino := fileIno(t, filepath.Join(root, "proc", "1", "ns", "mnt"))
	if !strings.Contains(mount, itoa(selfIno)) || !strings.Contains(mount, itoa(pid1Ino)) {
		t.Fatalf("different line %q does not carry both inodes %d and %d", mount, selfIno, pid1Ino)
	}
	if strings.Contains(out, "same") {
		t.Fatalf("a different mount namespace report still contains \"same\":\n%s", out)
	}
	if strings.Contains(out, "initial") {
		t.Fatalf("the mount namespace sentence claims an initial namespace:\n%s", out)
	}
}

func TestEnvironmentMountNamespaceUnreadableStaysUnknown(t *testing.T) {
	files := envLedger()
	delete(files, "proc/1/ns/mnt")
	root := writeFixture(t, files)
	out, _, code := runWith(t, envArgs(root)...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0: the ledger itself is complete\n%s", code, out)
	}
	section := environmentSection(t, out)
	mount := envLine(t, section, "mount namespace")
	if !strings.Contains(mount, "unknown") || !strings.Contains(mount, "ns/mnt") {
		t.Fatalf("unreadable pid 1 namespace line does not say unknown and where: %q", mount)
	}
	if strings.Contains(mount, "different") {
		t.Fatalf("a missing read was rendered as a measured difference: %q", mount)
	}
	if strings.Contains(out, "same") {
		t.Fatalf("an unknown mount namespace must not print \"same\":\n%s", out)
	}
	if strings.Contains(out, "initial") {
		t.Fatalf("an unknown mount namespace must not claim an initial namespace:\n%s", out)
	}
}

func TestEnvironmentUIDMapUnreadableStaysUnknown(t *testing.T) {
	files := envLedger()
	delete(files, "proc/self/uid_map")
	root := writeFixture(t, files)
	out, _, code := runWith(t, envArgs(root)...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0: the ledger itself is complete\n%s", code, out)
	}
	section := environmentSection(t, out)
	user := envLine(t, section, "user namespace")
	if !strings.Contains(user, "unknown") || !strings.Contains(user, "uid_map") {
		t.Fatalf("unreadable uid_map line does not say unknown and where: %q", user)
	}
	if strings.Contains(out, "shares the host's budget") {
		t.Fatalf("an unreadable uid_map still claimed the host budget is shared:\n%s", out)
	}
	if strings.Contains(user, "trivial") {
		t.Fatalf("an unreadable uid_map was rendered as a known mapping: %q", user)
	}
}

func TestEnvironmentNonTrivialUIDMapRetractsHostBudget(t *testing.T) {
	files := envLedger()
	files["proc/self/uid_map"] = "         0       1000          1\n"
	root := writeFixture(t, files)
	out, _, code := runWith(t, envArgs(root)...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	section := environmentSection(t, out)
	user := envLine(t, section, "user namespace")
	if !strings.Contains(user, "non-trivial (0 1000 1)") {
		t.Fatalf("remapped uid_map line does not show the non-trivial mapping: %q", user)
	}
	if !strings.Contains(user, "user namespace") {
		t.Fatalf("non-trivial mapping does not say it is in a user namespace: %q", user)
	}
	if strings.Contains(out, "shares the host's budget") {
		t.Fatalf("inside a user namespace the report still claimed to share the host's budget:\n%s", out)
	}
}

// TestUnknownLimitScopeFollowsUserNamespace: the headroom line for an
// unreadable limit also said "across containers". That is the host-budget
// claim in another place, so it must follow the same evidence.
func TestUnknownLimitScopeFollowsUserNamespace(t *testing.T) {
	cases := []struct {
		name      string
		uidMap    string
		dropUID   bool
		wantScope string
		absent    []string
	}{
		{"trivial", "0 0 4294967295\n", false, "shared by uid, across containers", nil},
		{"inside", "0 1000 1\n", false, "charged inside this user namespace", []string{"across containers", "shares the host's budget"}},
		{"unknown", "", true, "whether containers share it is unknown", []string{"across containers", "shares the host's budget"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := envLedger()
			delete(files, "sys/max_user_watches")
			if tc.dropUID {
				delete(files, "proc/self/uid_map")
			} else {
				files["proc/self/uid_map"] = tc.uidMap
			}
			root := writeFixture(t, files)
			out, _, code := runWith(t, envArgs(root)...)
			if code != exitIncomplete {
				t.Fatalf("exit %d, want %d with an unreadable limit\n%s", code, exitIncomplete, out)
			}
			line := envLine(t, out, "watch ")
			if !strings.Contains(line, tc.wantScope+" (limit unknown") {
				t.Fatalf("unreadable-limit headroom line = %q, want scope %q", line, tc.wantScope)
			}
			for _, bad := range tc.absent {
				if strings.Contains(out, bad) {
					t.Fatalf("report still contains %q for case %q:\n%s", bad, tc.name, out)
				}
			}
		})
	}
}

// TestEnvironmentUnknownDoesNotChangeTheLedgerExit: the environment is
// context, not part of the account. A complete ledger with unreadable
// surroundings stays exit 0 and says unknown on the lines that could not be
// read; only an unreadable limit file itself makes the answer incomplete.
func TestEnvironmentUnknownDoesNotChangeTheLedgerExit(t *testing.T) {
	t.Run("complete ledger without env files", func(t *testing.T) {
		root := writeFixture(t, ledger())
		out, errOut, code := runWith(t, envArgs(root)...)
		if code != exitOK {
			t.Fatalf("exit %d, want 0: environment reads are not the ledger\n%s%s", code, errOut, out)
		}
		section := environmentSection(t, out)
		for _, label := range []string{"mount namespace", "user namespace"} {
			if line := envLine(t, section, label); !strings.Contains(line, "unknown") {
				t.Fatalf("%s line = %q, want unknown when the fixture files are absent", label, line)
			}
		}
		// The temp fixture's limit file is writable by this test process: that
		// line is measured, not unknown, and saying otherwise would be a lie.
		if line := envLine(t, section, "limit writability"); !strings.Contains(line, string(limits.Writable)) {
			t.Fatalf("writability line = %q, want it measured as writable", line)
		}
	})

	t.Run("missing limit file is unknown and incomplete", func(t *testing.T) {
		files := ledger()
		delete(files, "sys/max_user_watches")
		root := writeFixture(t, files)
		out, _, code := runWith(t, envArgs(root)...)
		if code != exitIncomplete {
			t.Fatalf("exit %d, want %d when a limit itself is missing\n%s", code, exitIncomplete, out)
		}
		if line := envLine(t, environmentSection(t, out), "limit writability"); !strings.Contains(line, "unknown") {
			t.Fatalf("writability line = %q, want unknown when the file is missing", line)
		}
	})
}

// TestReadOnlyLimitSentenceOffersNoWayToRaiseIt: the one sentence that must
// never read like advice. A read-only file gets "the tool will not change it
// either, it cannot be changed here" and none of the words that suggest a
// sysctl, a flag or a writable file.
func TestReadOnlyLimitSentenceOffersNoWayToRaiseIt(t *testing.T) {
	line := writeSentence(limits.WriteAccess{State: limits.ReadOnly})
	for _, want := range []string{"read-only", "will not change it either", "cannot be changed here"} {
		if !strings.Contains(line, want) {
			t.Fatalf("read-only sentence %q is missing %q", line, want)
		}
	}
	for _, forbidden := range []string{"raise", "increase", "enlarge", "writable", "you can", "set it"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("read-only sentence %q contains advice wording %q", line, forbidden)
		}
	}
	// Reverse: writable and unknown are distinct sentences, not variants of
	// read-only that could be mistaken for one another.
	writable := writeSentence(limits.WriteAccess{State: limits.Writable})
	unknown := writeSentence(limits.WriteAccess{State: limits.WriteUnknown, Problem: "open x: permission denied"})
	if writable == line || unknown == line || writable == unknown {
		t.Fatalf("write sentences merged: %q / %q / %q", writable, line, unknown)
	}
}

func TestMountSentenceNeverClaimsAnInitialNamespace(t *testing.T) {
	same := mountSentence(env.MountNS{State: env.Same, SelfIno: 4026532221, Pid1Ino: 4026532221})
	diff := mountSentence(env.MountNS{State: env.Different, SelfIno: 4026532222, Pid1Ino: 4026532221})
	unknown := mountSentence(env.MountNS{State: env.MountUnknown, Problem: "stat ns: permission denied"})
	for name, line := range map[string]string{"same": same, "different": diff, "unknown": unknown} {
		if strings.Contains(line, "initial") {
			t.Fatalf("%s sentence %q claims an initial namespace", name, line)
		}
	}
	if !strings.Contains(same, "same as pid 1") || strings.Contains(same, "different") {
		t.Fatalf("same sentence = %q", same)
	}
	if !strings.Contains(diff, "different from pid 1") || strings.Contains(diff, "same") {
		t.Fatalf("different sentence = %q", diff)
	}
	if !strings.Contains(unknown, "unknown (") || strings.Contains(unknown, "same") || strings.Contains(unknown, "different") {
		t.Fatalf("unknown sentence = %q", unknown)
	}
}

func TestUserNSSentenceOnlyTrivialClaimsHostBudget(t *testing.T) {
	trivial := userNSSentence(env.UserNS{State: env.Trivial, Mapping: "0 0 4294967295"})
	inside := userNSSentence(env.UserNS{State: env.NonTrivial, Mapping: "0 1000 1"})
	unknown := userNSSentence(env.UserNS{State: env.UserNSUnknown, Problem: "open uid_map: permission denied"})
	if !strings.Contains(trivial, "shares the host's budget") {
		t.Fatalf("trivial sentence = %q, want the shared-budget statement", trivial)
	}
	for name, line := range map[string]string{"non-trivial": inside, "unknown": unknown} {
		if strings.Contains(line, "shares the host's budget") {
			t.Fatalf("%s sentence %q still claims the host budget is shared", name, line)
		}
	}
	if !strings.Contains(inside, "non-trivial (0 1000 1)") || strings.Contains(inside, "trivial (0 0") {
		t.Fatalf("non-trivial sentence = %q", inside)
	}
	if !strings.Contains(unknown, "unknown (") || strings.Contains(unknown, "trivial") {
		t.Fatalf("unknown sentence = %q", unknown)
	}
}

func itoa(n uint64) string {
	return strconv.FormatUint(n, 10)
}
