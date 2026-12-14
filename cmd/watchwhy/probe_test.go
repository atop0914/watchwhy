//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// ledgerForUID is the standard fixture with the UID this test process runs as.
// Every probe test has to use the real uid: the command refuses to trial a call
// under somebody else's credentials, because the answer would be about the
// wrong account.
func ledgerForUID(t *testing.T, uid int) map[string]string {
	t.Helper()
	files := ledger()
	s := strconv.Itoa(uid)
	line := "Name:\tfixture\nUid:\t" + s + "\t" + s + "\t" + s + "\t" + s + "\n"
	files["proc/100/status"] = line
	files["proc/101/status"] = line
	return files
}

// watchingAs is `watching` for the real uid: pid 100 holds one watch on path.
func watchingAs(t *testing.T, path string, uid int) map[string]string {
	t.Helper()
	dev, ino := devInoOf(t, path)
	files := ledgerForUID(t, uid)
	files["proc/100/fd/4"] = "link:anon_inode:inotify"
	files["proc/100/fdinfo/4"] = watchLine(1, ino, dev)
	return files
}

// probeSection is the part of the report that describes the trial. Scoping the
// assertions to it matters: the ledger above contains the same words ("watch",
// "limit") and would let a test pass without the probe printing anything.
func probeSection(t *testing.T, out string) string {
	t.Helper()
	const head = "\nprobe\n"
	i := strings.Index(out, head)
	if i < 0 {
		t.Fatalf("no probe section in the report:\n%s", out)
	}
	return out[i+len(head):]
}

func TestProbeWithoutWantIsAUsageError(t *testing.T) {
	out, errOut, code := runWith(t, "-probe")
	if code != exitUsage {
		t.Fatalf("exit %d, want %d: -probe answers a -want question and has no path of its own\n%s", code, exitUsage, out)
	}
	if out != "" {
		t.Fatalf("wrote a report for a request it did not accept: %q", out)
	}
	if !strings.Contains(errOut, "-want") {
		t.Fatalf("the message does not say what is missing: %q", errOut)
	}
}

// TestProbeRefusesToAnswerForAnotherUID: the trial runs under this process's
// credentials, so a report about another UID would be a measurement of the
// wrong account wearing the right label.
func TestProbeRefusesToAnswerForAnotherUID(t *testing.T) {
	other := os.Getuid() + 1
	_, watched, _ := wantTree(t)
	tree := writeFixture(t, ledgerForUID(t, os.Getuid()))
	out, errOut, code := runWith(t, "-uid", strconv.Itoa(other),
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-probe", "-want", watched)
	if code != exitUsage {
		t.Fatalf("exit %d, want %d: probing under the wrong credentials is a malformed command, not an answer\n%s", code, exitUsage, out)
	}
	if out != "" {
		t.Fatalf("printed a report for an answer it refused to give:\n%s", out)
	}
	if !strings.Contains(errOut, "cannot answer for uid "+strconv.Itoa(other)) {
		t.Fatalf("the message does not name the UID it refuses: %q", errOut)
	}
}

// TestProbeDoesNotChangeTheLedger is the assertion that keeps a trial from
// becoming part of the measurement: the probe opens a descriptor of its own, and
// if that descriptor were counted the report would answer about a machine that
// includes the tool asking the question.
func TestProbeDoesNotChangeTheLedger(t *testing.T) {
	uid := os.Getuid()
	_, watched, other := wantTree(t)
	tree := writeFixture(t, watchingAs(t, other, uid))
	proc, sys := filepath.Join(tree, "proc"), filepath.Join(tree, "sys")

	plain, _, plainCode := runWith(t, "-uid", strconv.Itoa(uid), "-proc", proc, "-sys", sys, "-want", watched)
	probed, _, probedCode := runWith(t, "-uid", strconv.Itoa(uid), "-proc", proc, "-sys", sys, "-probe", "-want", watched)

	if plainCode != exitOK || probedCode != exitOK {
		t.Fatalf("exit %d/%d, want 0/0: an unwatched path in a healthy ledger fits, with or without the trial\n%s\n%s", plainCode, probedCode, plain, probed)
	}
	// Everything above the verdict must be byte-identical: that is the whole
	// account, and a probe may not move a number in it.
	cut := func(s string) string {
		if i := strings.Index(s, "\nwant\n"); i >= 0 {
			return s[:i]
		}
		return s
	}
	if cut(plain) != cut(probed) {
		t.Fatalf("the ledger changed because a trial ran:\n--- without -probe ---\n%s\n--- with -probe ---\n%s", cut(plain), cut(probed))
	}
	// And the trial really ran, under this process's uid.
	sec := probeSection(t, probed)
	if row := fieldsOfLineWith(sec, "granted"); len(row) < 2 || row[len(row)-1] != "granted" {
		t.Fatalf("the trial was not reported as granted: %v\n%s", row, sec)
	}
	if !strings.Contains(sec, "as uid") || !strings.Contains(sec, strconv.Itoa(uid)+" (this process)") {
		t.Fatalf("the trial does not say whose credentials it used:\n%s", sec)
	}
	// Reverse: without the flag there is no trial to report at all.
	if strings.Contains(plain, "\nprobe\n") {
		t.Fatalf("a report without -probe printed a probe section:\n%s", plain)
	}
}

// TestProbeGrantAgainstASpentLedgerSaysSo: the kernel has room (the real limit
// is hundreds of thousands of watches) while the fixture's limit is one and
// spent. Both measurements are true, so the report has to print both and say
// why they disagree — instead of quietly upgrading to fits or quietly keeping
// the story that the trial did not happen.
func TestProbeGrantAgainstASpentLedgerSaysSo(t *testing.T) {
	uid := os.Getuid()
	_, watched, other := wantTree(t)
	files := watchingAs(t, other, uid)
	files["sys/max_user_watches"] = "1\n" // exactly the one watch in use
	tree := writeFixture(t, files)
	out, _, code := runWith(t, "-uid", strconv.Itoa(uid),
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-probe", "-want", watched)
	if code != exitNo {
		t.Fatalf("exit %d, want %d: the ledger's answer is blocked, and a grant may not overturn it into fits\n%s", code, exitNo, out)
	}
	if strings.Contains(out, "fits") {
		t.Fatalf("a granted trial turned a spent ledger into fits:\n%s", out)
	}
	sec := probeSection(t, out)
	if !strings.Contains(sec, "snapshot") {
		t.Fatalf("the report does not say the totals are a snapshot of an earlier moment:\n%s", sec)
	}
}

// TestProbeGrantOnAWatchedPathDoesNotDenyTheHit: on a path somebody else holds,
// a trial succeeds — the kernel hands out the same watch descriptor — so a
// report that read the grant as "nobody watches this" would invert its own
// headline answer.
func TestProbeGrantOnAWatchedPathDoesNotDenyTheHit(t *testing.T) {
	uid := os.Getuid()
	_, watched, _ := wantTree(t)
	tree := writeFixture(t, watchingAs(t, watched, uid))
	out, _, code := runWith(t, "-uid", strconv.Itoa(uid),
		"-proc", filepath.Join(tree, "proc"), "-sys", filepath.Join(tree, "sys"),
		"-probe", "-want", watched)
	if code != exitNo {
		t.Fatalf("exit %d, want %d: pid 100 watches this inode in the fixture\n%s", code, exitNo, out)
	}
	if !strings.Contains(out, "already point at this inode") {
		t.Fatalf("the hit was dropped once the trial succeeded:\n%s", out)
	}
	sec := probeSection(t, out)
	if !strings.Contains(sec, "who holds this path") {
		t.Fatalf("the report does not say what the grant cannot answer:\n%s", sec)
	}
	// Reverse: the trial must not be reported as a refusal either.
	if strings.Contains(sec, "refused") || strings.Contains(sec, "no evidence") {
		t.Fatalf("a successful trial was reported as a failure:\n%s", sec)
	}
}
