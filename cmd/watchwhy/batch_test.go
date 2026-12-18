//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/pathfind"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/want"
)

// batchFiles builds a fixture for three UIDs:
//   - 4242: pid 100 holds one instance with one watch on a.txt;
//   - 7777: pid 200 holds one instance with three watches on b.txt, c.txt and
//     d.txt, and pid 201 holds no inotify descriptor;
//   - 8888: not in the table at all (a complete, measured zero).
//
// Every watch line carries the device and inode stat(2) reported for the real
// file, never numbers the test author typed. With gap, pid 201 (which belongs
// to 7777) holds an inotify descriptor whose fdinfo is malformed, so 7777's
// scan records it as an unreadable process while 4242's is still whole.
// (A status file with no Uid line would be a gap in every UID's scan, because
// an unreadable status cannot be attributed to any UID — the conservative
// answer, but not the per-row shape this fixture exists to test.)
func batchFiles(t *testing.T, gap bool) (map[string]string, string) {
	t.Helper()
	dir := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d"} {
		if err := os.WriteFile(filepath.Join(dir, n+".txt"), []byte(n), 0o644); err != nil {
			t.Fatalf("write %s: %v", n, err)
		}
	}
	files := map[string]string{
		"sys/max_user_watches":   "65536\n",
		"sys/max_user_instances": "128\n",
		"sys/max_queued_events":  "16384\n",
		"proc/100/status":        "Name:\thelper\nUid:\t4242\t4242\t4242\t4242\n",
		"proc/100/comm":          "helper\n",
		"proc/100/fd/4":          "link:anon_inode:inotify",
		"proc/200/status":        "Name:\tbusy\nUid:\t7777\t7777\t7777\t7777\n",
		"proc/200/comm":          "busy\n",
		"proc/200/fd/4":          "link:anon_inode:inotify",
		"proc/201/status":        "Name:\tidle7\nUid:\t7777\t7777\t7777\t7777\n",
		"proc/201/comm":          "idle7\n",
	}
	if gap {
		// Missing the mask field: fdinfo.Parse fails, which is a gap for the
		// UID that owns pid 201 (7777) and nobody else.
		files["proc/201/fd/4"] = "link:anon_inode:inotify"
		files["proc/201/fdinfo/4"] = "inotify wd:1 ino:100 sdev:4f ignored_mask:0\n"
	}
	devA, inoA := devInoOf(t, filepath.Join(dir, "a.txt"))
	files["proc/100/fdinfo/4"] = watchLine(1, inoA, devA)
	devB, inoB := devInoOf(t, filepath.Join(dir, "b.txt"))
	devC, inoC := devInoOf(t, filepath.Join(dir, "c.txt"))
	devD, inoD := devInoOf(t, filepath.Join(dir, "d.txt"))
	files["proc/200/fdinfo/4"] = watchLine(1, inoB, devB) + watchLine(2, inoC, devC) + watchLine(3, inoD, devD)
	return files, dir
}

func batchFixture(t *testing.T, gap bool) (fixture, dir string) {
	t.Helper()
	files, dir := batchFiles(t, gap)
	return writeFixture(t, files), dir
}

// runFixture runs watchwhy against a fixture's proc and sys roots.
func runFixture(t *testing.T, fixture string, extra ...string) (string, string, int) {
	t.Helper()
	args := []string{"-proc", filepath.Join(fixture, "proc"), "-sys", filepath.Join(fixture, "sys")}
	return runWith(t, append(args, extra...)...)
}

// decodeLines parses NDJSON: one complete JSON object per line, nothing else,
// no blank lines and no trailing blank line.
func decodeLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("NDJSON does not end with a newline: %q", out)
	}
	if strings.HasSuffix(out, "\n\n") {
		t.Fatalf("NDJSON has a blank line at the end: %q", out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	docs := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			t.Fatalf("NDJSON line %d is blank:\n%s", i+1, out)
		}
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("NDJSON line %d is not a JSON object: %v\n%s", i+1, err, line)
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			t.Fatalf("NDJSON line %d carries more than one JSON value\n%s", i+1, line)
		}
		docs = append(docs, doc)
	}
	return docs
}

// textSections splits a batch text report at its ===== uid N ===== headings.
// It requires the output to start with a heading, so a single-UID report can
// never be mistaken for a batch.
func textSections(t *testing.T, out string) (uids []int, bodies []string) {
	t.Helper()
	const head = "===== uid "
	parts := strings.Split(out, head)
	if len(parts) < 2 {
		t.Fatalf("no batch headings in the report:\n%s", out)
	}
	if strings.TrimSpace(parts[0]) != "" {
		t.Fatalf("output before the first heading is not blank: %q", parts[0])
	}
	for _, p := range parts[1:] {
		nl := strings.Index(p, " =====")
		if nl < 0 {
			t.Fatalf("heading is missing its closing marker: %q", p)
		}
		uid, err := strconv.Atoi(p[:nl])
		if err != nil {
			t.Fatalf("heading uid %q: %v", p[:nl], err)
		}
		rest := strings.TrimPrefix(p[nl:], " =====")
		rest = strings.TrimPrefix(rest, "\n")
		uids = append(uids, uid)
		bodies = append(bodies, rest)
	}
	return uids, bodies
}

func TestParseUIDList(t *testing.T) {
	valid := []struct {
		in   string
		want []int
	}{
		{"0", []int{0}},
		{"4242", []int{4242}},
		{"1000,0,1000", []int{0, 1000}},
		{" 7 , 3 ", []int{3, 7}},
		{"007,7", []int{7}},
		{"4294967295", []int{4294967295}},
		{"4294967295,0", []int{0, 4294967295}},
	}
	for _, c := range valid {
		got, err := parseUIDList(c.in)
		if err != nil {
			t.Fatalf("parseUIDList(%q) error: %v", c.in, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Fatalf("parseUIDList(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	invalid := []string{
		"", "   ", "0,", ",0", "0,,1", "0, ,1", "-1", "abc", "+5", "0x10",
		"1_000", "4294967296", "0,4294967296", "１２",
	}
	for _, in := range invalid {
		if got, err := parseUIDList(in); err == nil {
			t.Fatalf("parseUIDList(%q) = %v, want an error (a malformed list must not be answered for)", in, got)
		}
	}
}

func TestBatchUsageErrors(t *testing.T) {
	cases := [][]string{
		{"-uids", ""},
		{"-uids", "0,"},
		{"-uids", ",0"},
		{"-uids", "0,,1"},
		{"-uids", "-1"},
		{"-uids", "abc"},
		{"-uids", "0,abc"},
		{"-uids", "4294967296"},
		{"-uids", "4294967296,0"},
		{"-uid", "4242", "-uids", "4242"},
		{"-probe", "-want", "/x", "-uids", "4242,7777"},
	}
	for _, args := range cases {
		out, errOut, code := runWith(t, args...)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d (stdout %q)", args, code, exitUsage, out)
		}
		if out != "" {
			t.Fatalf("%v: usage error wrote to stdout: %q", args, out)
		}
		if errOut == "" {
			t.Fatalf("%v: usage error printed no diagnostic", args)
		}
	}
	// Reverse: a well-formed list is accepted, and -uid with one UID is still
	// accepted on its own.
	fixture, _ := batchFixture(t, false)
	if _, _, code := runFixture(t, fixture, "-uids", "4242,7777"); code != exitOK {
		t.Fatalf("-uids 4242,7777: exit %d, want 0", code)
	}
	if _, _, code := runFixture(t, fixture, "-uids", "4242,-7777"); code != exitUsage {
		t.Fatalf("-uids with a negative entry: exit %d, want 2", code)
	}
}

func TestSingleUIDFromUidsIsByteIdentical(t *testing.T) {
	fixture, _ := batchFixture(t, false)
	singleOut, singleErr, singleCode := runFixture(t, fixture, "-uid", "4242")
	if singleCode != exitOK || singleErr != "" {
		t.Fatalf("-uid 4242: exit %d, stderr %q", singleCode, singleErr)
	}
	listOut, listErr, listCode := runFixture(t, fixture, "-uids", "4242")
	if listCode != singleCode {
		t.Fatalf("-uids 4242 exit %d, -uid 4242 exit %d", listCode, singleCode)
	}
	if listErr != "" || listOut != singleOut {
		t.Fatalf("-uids 4242 differs from -uid 4242:\n--- uid ---\n%s\n--- uids ---\n%s", singleOut, listOut)
	}
	// A list that collapses to one UID must not print two rows or a heading.
	dupOut, _, dupCode := runFixture(t, fixture, "-uids", "4242,4242")
	if dupCode != singleCode || dupOut != singleOut {
		t.Fatalf("-uids 4242,4242 is not the single-UID report:\n%s", dupOut)
	}
	if strings.Contains(listOut, "===== uid") {
		t.Fatalf("a single UID got a batch heading:\n%s", listOut)
	}

	singleJSON, _, singleJCode := runFixture(t, fixture, "-json", "-uid", "4242")
	listJSON, _, listJCode := runFixture(t, fixture, "-json", "-uids", "4242")
	if singleJCode != exitOK || singleJCode != listJCode {
		t.Fatalf("-json exits: uid %d, uids %d, want 0", singleJCode, listJCode)
	}
	if listJSON != singleJSON {
		t.Fatalf("-json -uids 4242 differs from -json -uid 4242:\n%s\n%s", singleJSON, listJSON)
	}
	dupJSON, _, dupJCode := runFixture(t, fixture, "-json", "-uids", "4242, 4242")
	if dupJCode != singleJCode || dupJSON != singleJSON {
		t.Fatalf("-json -uids 4242,4242 is not the single indented document:\n%s", dupJSON)
	}
	// The single-UID JSON document is still the indented Day 8 shape, not NDJSON.
	if !strings.HasPrefix(listJSON, "{\n  \"schema_version\": 1,\n") {
		t.Fatalf("-json -uids 4242 is not the indented single document:\n%s", listJSON)
	}
}

func TestBatchTextSectionsAreTitledSortedAndSeparate(t *testing.T) {
	fixture, _ := batchFixture(t, false)
	out, errOut, code := runFixture(t, fixture, "-uids", "7777,4242,8888")
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	uids, bodies := textSections(t, out)
	wantUIDs := []int{4242, 7777, 8888}
	if !reflect.DeepEqual(uids, wantUIDs) {
		t.Fatalf("section uids = %v, want ascending %v regardless of input order", uids, wantUIDs)
	}
	for i := range bodies {
		if !strings.Contains(bodies[i], "inotify limits") {
			t.Fatalf("section for uid %d has no report body:\n%s", uids[i], bodies[i])
		}
	}
	// 4242 holds one watch; 7777 holds three; 8888 is a complete, measured zero.
	if got := tailOfLineWith(bodies[0], "watches in use"); got != "1" {
		t.Fatalf("uid 4242 watches in use = %q, want 1", got)
	}
	if got := tailOfLineWith(bodies[1], "watches in use"); got != "3" {
		t.Fatalf("uid 7777 watches in use = %q, want 3", got)
	}
	if got := tailOfLineWith(bodies[2], "watches in use"); got != "0" {
		t.Fatalf("uid 8888 watches in use = %q, want 0", got)
	}
	if !strings.Contains(bodies[2], "no process of uid 8888 holds an inotify instance (0 processes read)") {
		t.Fatalf("uid 8888 is not reported as a measured zero:\n%s", bodies[2])
	}
	if !strings.Contains(bodies[0], "helper") || !strings.Contains(bodies[1], "busy") {
		t.Fatalf("a section lost its holder row:\n4242:\n%s\n7777:\n%s", bodies[0], bodies[1])
	}
	// Reverse: one UID's section must not carry another UID's numbers or rows.
	for i, other := range []string{"7777", "4242", "4242"} {
		if strings.Contains(bodies[i], other) {
			t.Fatalf("section for uid %d mentions uid %s:\n%s", uids[i], other, bodies[i])
		}
	}
	// The same set typed in a different order is the same report, byte for byte.
	same, _, sameCode := runFixture(t, fixture, "-uids", "8888,4242,7777,4242")
	if sameCode != code || same != out {
		t.Fatalf("input order or repetition changed the batch report:\n%s\n%s", out, same)
	}
}

func TestBatchNDJSONLinesAreSelfContainedDocuments(t *testing.T) {
	fixture, _ := batchFixture(t, false)
	out, errOut, code := runFixture(t, fixture, "-json", "-uids", "8888,7777,4242,7777")
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	// Not an enclosing array: the first character is the first object.
	if strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatalf("NDJSON is a JSON array:\n%s", out)
	}
	docs := decodeLines(t, out)
	if len(docs) != 3 {
		t.Fatalf("NDJSON has %d lines, want 3 distinct UIDs:\n%s", len(docs), out)
	}
	wantUIDs := []int{4242, 7777, 8888}
	topKeys := []string{"schema_version", "uid", "limits", "environment", "headroom", "ledger", "want", "paths", "by_path"}
	for i, doc := range docs {
		if got := jsonInt(t, doc, "uid"); got != int64(wantUIDs[i]) {
			t.Fatalf("line %d uid = %d, want %d", i+1, got, wantUIDs[i])
		}
		if got := jsonInt(t, doc, "schema_version"); got != 1 {
			t.Fatalf("line %d schema_version = %d, want 1", i+1, got)
		}
		// Every line is a complete document: all top-level keys, no extras.
		if len(doc) != len(topKeys) {
			t.Fatalf("line %d has %d top-level keys, want %d: %v", i+1, len(doc), len(topKeys), doc)
		}
		for _, k := range topKeys {
			if _, ok := doc[k]; !ok {
				t.Fatalf("line %d is missing top-level key %q", i+1, k)
			}
		}
		for _, opt := range []string{"want", "paths", "by_path"} {
			jsonNull(t, doc, opt)
		}
	}
	// Per-UID ledgers, not a shared aggregate.
	wantLedger := []struct {
		watches, instances, procs, other int64
		holders                          int
	}{
		{1, 1, 1, 0, 1},
		{3, 1, 2, 1, 1},
		{0, 0, 0, 0, 0},
	}
	for i, doc := range docs {
		l := jsonObj(t, doc, "ledger")
		if !jsonBool(t, l, "complete") {
			t.Fatalf("line %d ledger is not complete: %v", i+1, l)
		}
		for key, want := range map[string]int64{
			"watches_in_use":   wantLedger[i].watches,
			"instances_in_use": wantLedger[i].instances,
			"processes_read":   wantLedger[i].procs,
			"other_processes":  wantLedger[i].other,
		} {
			if got := jsonInt(t, l, key); got != want {
				t.Fatalf("line %d ledger.%s = %d, want %d", i+1, key, got, want)
			}
		}
		if got := len(jsonArr(t, l, "holders")); got != wantLedger[i].holders {
			t.Fatalf("line %d holders = %d, want %d", i+1, got, wantLedger[i].holders)
		}
		for _, key := range []string{"gaps", "truncations", "identity"} {
			if got := len(jsonArr(t, l, key)); got != 0 {
				t.Fatalf("line %d ledger.%s has %d entries, want []", i+1, key, got)
			}
		}
	}
	// The shared machine facts are read once, so every line repeats the same
	// limits and environment objects.
	for i := 1; i < len(docs); i++ {
		if !reflect.DeepEqual(docs[0]["limits"], docs[i]["limits"]) {
			t.Fatalf("line %d limits differ from line 1: %v vs %v", i+1, docs[i]["limits"], docs[0]["limits"])
		}
		if !reflect.DeepEqual(docs[0]["environment"], docs[i]["environment"]) {
			t.Fatalf("line %d environment differs from line 1: %v vs %v", i+1, docs[i]["environment"], docs[0]["environment"])
		}
	}
	// Deterministic: same input twice, and a reordered input, are byte-identical.
	again, _, againCode := runFixture(t, fixture, "-json", "-uids", "4242,8888,7777")
	if againCode != code || again != out {
		t.Fatalf("the same set of UIDs produced different NDJSON:\n%s\n%s", out, again)
	}
}

// TestRowExitAndCombineExit pins the per-UID exit rule and the batch
// combination on their own, including combinations the CLI cannot produce on a
// fixture whose limits are shared by every UID.
func TestRowExitAndCombineExit(t *testing.T) {
	known := limits.Limits{
		Watch: limits.Value{Known: true, Number: 10},
		Inst:  limits.Value{Known: true, Number: 5},
		Queue: limits.Value{Known: true, Number: 3},
	}
	unknownLim := known
	unknownLim.Queue = limits.Value{Known: false, Problem: "missing"}
	complete := procscan.Result{UID: 7}
	withGap := procscan.Result{UID: 7, Gaps: []procscan.Gap{{PID: 9, Reason: "denied"}}}
	withCut := procscan.Result{UID: 7, Truncations: []procscan.Truncation{{PID: 0, Kind: procscan.KindProcesses, Limit: 1}}}
	verdict := func(state want.State) *want.Verdict { return &want.Verdict{State: state} }
	pathBudget := &pathsView{answers: []pathfind.Answer{{Missing: pathfind.ReasonBudget}}}
	pathDenied := &pathsView{answers: []pathfind.Answer{{Missing: pathfind.ReasonDenied}}}
	pathNotFound := &pathsView{answers: []pathfind.Answer{{Missing: pathfind.ReasonNotFound}}}
	pathEmpty := &pathsView{empty: true}

	rows := []struct {
		name    string
		lim     limits.Limits
		scan    procscan.Result
		verdict *want.Verdict
		pv      *pathsView
		want    int
	}{
		{"verdict fits", known, complete, verdict(want.Fits), nil, exitOK},
		{"verdict blocked", known, complete, verdict(want.Blocked), nil, exitNo},
		{"verdict unknown", known, complete, verdict(want.Unknown), nil, exitIncomplete},
		{"whole report", known, complete, nil, nil, exitOK},
		{"unreadable limit", unknownLim, complete, nil, nil, exitIncomplete},
		{"gap in scan", known, withGap, nil, nil, exitIncomplete},
		{"truncated scan", known, withCut, nil, nil, exitIncomplete},
		{"path search out of budget", known, complete, nil, pathBudget, exitIncomplete},
		{"path search denied", known, complete, nil, pathDenied, exitIncomplete},
		{"path search finished without a name", known, complete, nil, pathNotFound, exitOK},
		{"no watch to resolve", known, complete, nil, pathEmpty, exitOK},
	}
	for _, c := range rows {
		if got := rowExit(c.lim, c.scan, c.verdict, c.pv); got != c.want {
			t.Fatalf("%s: rowExit = %d, want %d", c.name, got, c.want)
		}
	}

	combos := []struct {
		in   []int
		want int
	}{
		{[]int{exitOK}, exitOK},
		{[]int{exitOK, exitOK}, exitOK},
		{[]int{exitOK, exitNo}, exitNo},
		{[]int{exitNo, exitOK}, exitNo},
		{[]int{exitNo, exitNo}, exitNo},
		{[]int{exitOK, exitIncomplete}, exitIncomplete},
		{[]int{exitIncomplete, exitOK}, exitIncomplete},
		{[]int{exitIncomplete, exitIncomplete}, exitIncomplete},
		{[]int{exitNo, exitIncomplete}, exitIncomplete},
		{[]int{exitIncomplete, exitNo}, exitIncomplete},
		{[]int{exitOK, exitNo, exitIncomplete}, exitIncomplete},
		{[]int{exitIncomplete, exitNo, exitOK}, exitIncomplete},
	}
	for _, c := range combos {
		if got := combineExit(c.in); got != c.want {
			t.Fatalf("combineExit(%v) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestBatchExitIsTheWorstCode(t *testing.T) {
	fixture, dir := batchFixture(t, false)
	watched := filepath.Join(dir, "a.txt")

	// 4242 already watches a.txt -> blocked (1); 7777 does not and has room ->
	// fits (0). The batch exit must be 1.
	jsonOut, errOut, code := runFixture(t, fixture, "-json", "-want", watched, "-uids", "7777,4242")
	if code != exitNo {
		t.Fatalf("blocked+fits: exit %d, want %d; stderr %q\n%s", code, exitNo, errOut, jsonOut)
	}
	_, _, textCode := runFixture(t, fixture, "-want", watched, "-uids", "7777,4242")
	if textCode != code {
		t.Fatalf("-json exit %d, text exit %d", code, textCode)
	}
	docs := decodeLines(t, jsonOut)
	if len(docs) != 2 {
		t.Fatalf("NDJSON lines = %d, want 2:\n%s", len(docs), jsonOut)
	}
	blocked := jsonObj(t, docs[0], "want")
	if got := jsonStr(t, blocked, "state"); got != "blocked" {
		t.Fatalf("uid 4242 want.state = %q, want blocked", got)
	}
	hits := jsonArr(t, blocked, "hits")
	if len(hits) != 1 || jsonInt(t, hits[0].(map[string]any), "pid") != 100 {
		t.Fatalf("uid 4242 want.hits = %v, want one hit from pid 100", hits)
	}
	fits := jsonObj(t, docs[1], "want")
	if got := jsonStr(t, fits, "state"); got != "fits" {
		t.Fatalf("uid 7777 want.state = %q, want fits", got)
	}
	if got := len(jsonArr(t, fits, "hits")); got != 0 {
		t.Fatalf("uid 7777 want.hits has %d entries, want [] (the other UID's hit leaked)", got)
	}
	jsonNull(t, fits, "reason")
	// Reverse: the two individual runs really do return 1 and 0.
	if _, _, c := runFixture(t, fixture, "-want", watched, "-uid", "4242"); c != exitNo {
		t.Fatalf("-uid 4242 exit %d, want %d", c, exitNo)
	}
	if _, _, c := runFixture(t, fixture, "-want", watched, "-uid", "7777"); c != exitOK {
		t.Fatalf("-uid 7777 exit %d, want 0", c)
	}

	// All fits -> 0; adding the blocked UID on the same question -> 1.
	allFit, _, fitCode := runFixture(t, fixture, "-want", watched, "-uids", "7777,8888")
	if fitCode != exitOK {
		t.Fatalf("all fits: exit %d, want 0\n%s", fitCode, allFit)
	}
	_, _, blockedCode := runFixture(t, fixture, "-want", watched, "-uids", "7777,8888,4242")
	if blockedCode != exitNo {
		t.Fatalf("one blocked among fits: exit %d, want %d", blockedCode, exitNo)
	}
}

func TestBatchGapStaysInItsOwnRow(t *testing.T) {
	fixture, dir := batchFixture(t, true)
	watched := filepath.Join(dir, "a.txt")

	// 4242 is blocked (1); 7777 has an unreadable process and no hit -> unknown
	// (3). The batch exit must be 3, and both rows must still be printed.
	out, errOut, code := runFixture(t, fixture, "-json", "-want", watched, "-uids", "4242,7777")
	if code != exitIncomplete {
		t.Fatalf("blocked+gap: exit %d, want %d; stderr %q\n%s", code, exitIncomplete, errOut, out)
	}
	docs := decodeLines(t, out)
	if len(docs) != 2 {
		t.Fatalf("NDJSON lines = %d, want 2:\n%s", len(docs), out)
	}
	whole := jsonObj(t, docs[0], "ledger")
	if !jsonBool(t, whole, "complete") {
		t.Fatalf("uid 4242 ledger is incomplete; 7777's gap leaked into it: %v", whole)
	}
	if got := len(jsonArr(t, whole, "gaps")); got != 0 {
		t.Fatalf("uid 4242 lists %d gap(s), want 0 (7777's gap leaked)", got)
	}
	if got := jsonObj(t, docs[0], "want"); jsonStr(t, got, "state") != "blocked" {
		t.Fatalf("uid 4242 want.state = %q, want blocked", jsonStr(t, got, "state"))
	}
	gapped := jsonObj(t, docs[1], "ledger")
	if jsonBool(t, gapped, "complete") {
		t.Fatalf("uid 7777 ledger is complete despite an unreadable process: %v", gapped)
	}
	gaps := jsonArr(t, gapped, "gaps")
	if len(gaps) != 1 || jsonInt(t, gaps[0].(map[string]any), "pid") != 201 {
		t.Fatalf("uid 7777 gaps = %v, want one gap at pid 201", gaps)
	}
	if got := jsonInt(t, gapped, "watches_in_use"); got != 3 {
		t.Fatalf("uid 7777 watches_in_use = %d, want 3 (the readable process still counts)", got)
	}
	unknownWant := jsonObj(t, docs[1], "want")
	if got := jsonStr(t, unknownWant, "state"); got != "unknown" {
		t.Fatalf("uid 7777 want.state = %q, want unknown", got)
	}
	if got := jsonStr(t, unknownWant, "reason"); got != "gaps-in-walk" {
		t.Fatalf("uid 7777 want.reason = %q, want gaps-in-walk", got)
	}

	// Text mode: the gap is printed in 7777's section only.
	textOut, _, textCode := runFixture(t, fixture, "-want", watched, "-uids", "4242,7777")
	if textCode != code {
		t.Fatalf("-json exit %d, text exit %d", code, textCode)
	}
	uids, bodies := textSections(t, textOut)
	if !reflect.DeepEqual(uids, []int{4242, 7777}) {
		t.Fatalf("text sections = %v, want [4242 7777]", uids)
	}
	if strings.Contains(bodies[0], "incomplete") || strings.Contains(bodies[0], "pid 201") {
		t.Fatalf("uid 4242's section carries 7777's gap:\n%s", bodies[0])
	}
	if !strings.Contains(bodies[1], "incomplete") || !strings.Contains(bodies[1], "pid 201 unreadable") {
		t.Fatalf("uid 7777's section does not disclose its gap:\n%s", bodies[1])
	}

	// Reverse: on its own, 4242 is still a definite blocked (1), and 7777's gap
	// does not turn 4242's code into 3.
	if _, _, c := runFixture(t, fixture, "-want", watched, "-uid", "4242"); c != exitNo {
		t.Fatalf("-uid 4242 exit %d, want %d (7777's gap must not leak)", c, exitNo)
	}
	// Without -want: 4242 alone exits 0, 7777 alone exits 3, the batch exits 3.
	if _, _, c := runFixture(t, fixture, "-uid", "4242"); c != exitOK {
		t.Fatalf("-uid 4242 exit %d, want 0", c)
	}
	if _, _, c := runFixture(t, fixture, "-uid", "7777"); c != exitIncomplete {
		t.Fatalf("-uid 7777 exit %d, want %d", c, exitIncomplete)
	}
	both, errOut, bothCode := runFixture(t, fixture, "-uids", "4242,7777")
	if bothCode != exitIncomplete {
		t.Fatalf("batch exit %d, want %d; stderr %q\n%s", bothCode, exitIncomplete, errOut, both)
	}
}

func TestBatchMinWatchesIsPerRowView(t *testing.T) {
	fixture, _ := batchFixture(t, false)
	out, errOut, code := runFixture(t, fixture, "-json", "-uids", "4242,7777", "-min-watches", "2")
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	filtered := decodeLines(t, out)
	if len(filtered) != 2 {
		t.Fatalf("NDJSON lines = %d, want 2", len(filtered))
	}
	plainOut, _, _ := runFixture(t, fixture, "-json", "-uids", "4242,7777")
	plain := decodeLines(t, plainOut)

	// 4242's only holder has 1 watch: hidden from the list, still in the totals.
	l0 := jsonObj(t, filtered[0], "ledger")
	if got := len(jsonArr(t, l0, "holders")); got != 0 {
		t.Fatalf("uid 4242 holders under -min-watches 2 = %d, want 0", got)
	}
	if got := jsonInt(t, l0, "holders_hidden"); got != 1 {
		t.Fatalf("uid 4242 holders_hidden = %d, want 1", got)
	}
	if got := jsonInt(t, l0, "watches_in_use"); got != 1 {
		t.Fatalf("uid 4242 watches_in_use = %d, want 1 (filter must not change totals)", got)
	}
	// 7777's holder has 3 watches: listed, nothing hidden.
	l1 := jsonObj(t, filtered[1], "ledger")
	if holders := jsonArr(t, l1, "holders"); len(holders) != 1 || jsonInt(t, holders[0].(map[string]any), "pid") != 200 {
		t.Fatalf("uid 7777 holders = %v, want pid 200", holders)
	}
	if got := jsonInt(t, l1, "holders_hidden"); got != 0 {
		t.Fatalf("uid 7777 holders_hidden = %d, want 0", got)
	}
	// Reverse: totals are identical with and without the filter, per UID.
	for i := range plain {
		p := jsonObj(t, plain[i], "ledger")
		f := jsonObj(t, filtered[i], "ledger")
		for _, key := range []string{"watches_in_use", "instances_in_use", "other_processes"} {
			if jsonInt(t, p, key) != jsonInt(t, f, key) {
				t.Fatalf("line %d ledger.%s changed under -min-watches: %d vs %d", i+1, key, jsonInt(t, p, key), jsonInt(t, f, key))
			}
		}
	}

	// Text: 4242's section discloses the hidden holder and must not claim it
	// holds nothing.
	textOut, _, textCode := runFixture(t, fixture, "-uids", "4242,7777", "-min-watches", "2")
	if textCode != exitOK {
		t.Fatalf("text exit %d, want 0", textCode)
	}
	_, bodies := textSections(t, textOut)
	if !strings.Contains(bodies[0], "1 holder(s) with fewer than 2 watch(es) are not listed") {
		t.Fatalf("uid 4242 does not disclose its hidden holder:\n%s", bodies[0])
	}
	if strings.Contains(bodies[0], "no process of uid 4242 holds an inotify instance") {
		t.Fatalf("an empty filtered list was reported as an empty ledger:\n%s", bodies[0])
	}
	if !strings.Contains(bodies[1], "busy") || strings.Contains(bodies[1], "are not listed") {
		t.Fatalf("uid 7777 section is wrong under the filter:\n%s", bodies[1])
	}
}

func TestBatchPathsAndByPathPerRow(t *testing.T) {
	fixture, dir := batchFixture(t, false)
	out, errOut, code := runFixture(t, fixture, "-json", "-uids", "8888,4242,7777",
		"-paths", "-by-path", "-paths-root", dir)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, out)
	}
	docs := decodeLines(t, out)
	if len(docs) != 3 {
		t.Fatalf("NDJSON lines = %d, want 3", len(docs))
	}

	// 4242 watches a.txt: one answer, one group.
	p0 := jsonObj(t, docs[0], "paths")
	if _, ok := p0["walk"].(map[string]any); !ok {
		t.Fatalf("uid 4242 paths.walk = %T, want an object", p0["walk"])
	}
	a0 := jsonArr(t, p0, "answers")
	if len(a0) != 1 {
		t.Fatalf("uid 4242 paths.answers has %d entries, want 1", len(a0))
	}
	names0 := jsonArr(t, a0[0].(map[string]any), "names")
	if len(names0) != 1 {
		t.Fatalf("uid 4242 names = %v, want 1", names0)
	}
	if got := jsonStr(t, names0[0].(map[string]any), "path"); got != filepath.Join(dir, "a.txt") {
		t.Fatalf("uid 4242 name = %q, want a.txt", got)
	}
	if got := jsonStr(t, names0[0].(map[string]any), "evidence"); got != "direct" {
		t.Fatalf("uid 4242 evidence = %q, want direct", got)
	}
	b0 := jsonObj(t, docs[0], "by_path")
	if got := jsonInt(t, b0, "watches"); got != 1 {
		t.Fatalf("uid 4242 by_path.watches = %d, want 1", got)
	}
	g0 := jsonArr(t, b0, "groups")
	if len(g0) != 1 {
		t.Fatalf("uid 4242 by_path.groups = %d, want 1", len(g0))
	}
	group := g0[0].(map[string]any)
	for key, want := range map[string]int64{"watches": 1, "instances": 1, "processes": 1} {
		if got := jsonInt(t, group, key); got != want {
			t.Fatalf("uid 4242 group.%s = %d, want %d", key, got, want)
		}
	}
	holders := jsonArr(t, group, "holders")
	if len(holders) != 1 || jsonInt(t, holders[0].(map[string]any), "pid") != 100 {
		t.Fatalf("uid 4242 group holders = %v, want pid 100", holders)
	}

	// 7777 watches b, c and d: three answers, three groups.
	p1 := jsonObj(t, docs[1], "paths")
	a1 := jsonArr(t, p1, "answers")
	if len(a1) != 3 {
		t.Fatalf("uid 7777 paths.answers has %d entries, want 3", len(a1))
	}
	found := map[string]bool{}
	for _, ans := range a1 {
		ansObj := ans.(map[string]any)
		for _, n := range jsonArr(t, ansObj, "names") {
			found[jsonStr(t, n.(map[string]any), "path")] = true
		}
	}
	for _, n := range []string{"b.txt", "c.txt", "d.txt"} {
		if !found[filepath.Join(dir, n)] {
			t.Fatalf("uid 7777 names %v missing %s", found, n)
		}
	}
	if got := len(found); got != 3 {
		t.Fatalf("uid 7777 named %d files, want 3", got)
	}
	b1 := jsonObj(t, docs[1], "by_path")
	if got := jsonInt(t, b1, "watches"); got != 3 {
		t.Fatalf("uid 7777 by_path.watches = %d, want 3", got)
	}
	if got := len(jsonArr(t, b1, "groups")); got != 3 {
		t.Fatalf("uid 7777 by_path.groups = %d, want 3", got)
	}

	// 8888 has no watch: -paths was asked, so paths is an object with answers
	// [] and walk null; by_path is an object with zero counts and groups [].
	p2 := jsonObj(t, docs[2], "paths")
	if got := len(jsonArr(t, p2, "answers")); got != 0 {
		t.Fatalf("uid 8888 paths.answers has %d entries, want []", got)
	}
	jsonNull(t, p2, "walk")
	b2 := jsonObj(t, docs[2], "by_path")
	if got := jsonInt(t, b2, "watches"); got != 0 {
		t.Fatalf("uid 8888 by_path.watches = %d, want 0", got)
	}
	if got := len(jsonArr(t, b2, "groups")); got != 0 {
		t.Fatalf("uid 8888 by_path.groups has %d entries, want []", got)
	}
	// Reverse: 8888's paths/by_path are present (asked), not null.
	if docs[2]["paths"] == nil || docs[2]["by_path"] == nil {
		t.Fatalf("uid 8888 lost requested sections: %v", docs[2])
	}

	// Text mode has one paths and one by path section per UID.
	textOut, _, textCode := runFixture(t, fixture,
		"-uids", "8888,4242,7777", "-paths", "-by-path", "-paths-root", dir)
	if textCode != exitOK {
		t.Fatalf("text exit %d, want 0\n%s", textCode, textOut)
	}
	_, bodies := textSections(t, textOut)
	if got := strings.Count(textOut, "\npaths\n"); got != 3 {
		t.Fatalf("text report has %d paths sections, want 3", got)
	}
	if got := strings.Count(textOut, "\nby path\n"); got != 3 {
		t.Fatalf("text report has %d by path sections, want 3", got)
	}
	if !strings.Contains(bodies[2], "no watch to resolve") {
		t.Fatalf("uid 8888's paths section does not say there was nothing to resolve:\n%s", bodies[2])
	}
	if !strings.Contains(bodies[2], "zero watches") {
		t.Fatalf("uid 8888's by path section does not say zero watches:\n%s", bodies[2])
	}
}

// cutWriter accepts bytes up to a limit and fails after it, simulating a pipe
// closed part-way through a stream.
type cutWriter struct {
	buf       bytes.Buffer
	remaining int
}

func (w *cutWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, errors.New("stdout closed")
	}
	if len(p) > w.remaining {
		n := w.remaining
		w.buf.Write(p[:n])
		w.remaining = 0
		return n, errors.New("stdout closed")
	}
	w.buf.Write(p)
	w.remaining -= len(p)
	return len(p), nil
}

func TestBatchNDJSONWriteFailureDoesNotExitZero(t *testing.T) {
	fixture, _ := batchFixture(t, false)
	base := []string{"-json", "-uids", "4242,7777",
		"-proc", filepath.Join(fixture, "proc"), "-sys", filepath.Join(fixture, "sys")}
	full, _, fullCode := runWith(t, base...)
	if fullCode != exitOK {
		t.Fatalf("control run exit %d, want 0", fullCode)
	}
	firstLine := strings.SplitAfter(full, "\n")[0]

	// Allow exactly the first line, then fail on the second: the first line's
	// success must not let the command exit 0.
	w := &cutWriter{remaining: len(firstLine)}
	var errOut strings.Builder
	if code := run(base, w, &errOut); code != exitIncomplete {
		t.Fatalf("write failure after line 1: exit %d, want %d; stderr %q", code, exitIncomplete, errOut.String())
	}
	if w.buf.String() != firstLine {
		t.Fatalf("first line was not written intact:\n%q\nwant:\n%q", w.buf.String(), firstLine)
	}
	if !strings.Contains(errOut.String(), "write JSON report for uid 7777") {
		t.Fatalf("the failing UID is not named: %q", errOut.String())
	}

	// Failing on the very first write is also non-zero.
	var brokenErr strings.Builder
	if code := run(base, brokenWriter{}, &brokenErr); code == exitOK {
		t.Fatalf("NDJSON write failure exited 0")
	}
	if brokenErr.Len() == 0 {
		t.Fatalf("NDJSON write failure printed no diagnostic")
	}
	// Reverse: the same command with a working stdout exits 0 with two lines.
	if got := len(decodeLines(t, full)); got != 2 {
		t.Fatalf("control NDJSON has %d lines, want 2", got)
	}
}

func TestBatchFatalScanFailureLeavesStdoutEmpty(t *testing.T) {
	fixture, _ := batchFixture(t, false)
	for _, extra := range [][]string{nil, {"-json"}} {
		args := append(extra, "-uids", "4242,7777",
			"-proc", filepath.Join(fixture, "missing"), "-sys", filepath.Join(fixture, "sys"))
		out, errOut, code := runWith(t, args...)
		if code != exitIncomplete {
			t.Fatalf("%v: exit %d, want %d", extra, code, exitIncomplete)
		}
		if out != "" {
			t.Fatalf("%v: a failed table read still printed a partial batch:\n%s", extra, out)
		}
		if !strings.Contains(errOut, "cannot list") {
			t.Fatalf("%v: stderr does not name the failed read: %q", extra, errOut)
		}
	}
	// Reverse: a readable table produces the full batch.
	out, _, code := runFixture(t, fixture, "-uids", "4242,7777")
	if code != exitOK || out == "" {
		t.Fatalf("control run: exit %d, stdout %q", code, out)
	}
}

func TestBatchProbeRejectedButSingleProbeStillWorks(t *testing.T) {
	fixture, dir := batchFixture(t, false)
	watched := filepath.Join(dir, "a.txt")
	out, errOut, code := runFixture(t, fixture, "-probe", "-want", watched, "-uids", "4242,7777")
	if code != exitUsage {
		t.Fatalf("multi-UID -probe: exit %d, want %d\n%s", code, exitUsage, out)
	}
	if out != "" {
		t.Fatalf("multi-UID -probe wrote a report: %q", out)
	}
	if !strings.Contains(errOut, "-probe") || !strings.Contains(errOut, "one uid") {
		t.Fatalf("multi-UID -probe message = %q", errOut)
	}

	// Reverse: a single UID (here through -uids with one value) still probes,
	// and is byte-identical to the -uid form.
	self := os.Getuid()
	selfFixture := writeFixture(t, ledgerForUID(t, self))
	probeFile := filepath.Join(t.TempDir(), "probe-target.txt")
	if err := os.WriteFile(probeFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write probe target: %v", err)
	}
	uidOut, uidErr, uidCode := runFixture(t, selfFixture, "-probe", "-want", probeFile, "-uid", strconv.Itoa(self))
	if uidCode != exitOK || uidErr != "" {
		t.Fatalf("-uid self -probe: exit %d, stderr %q\n%s", uidCode, uidErr, uidOut)
	}
	if !strings.Contains(uidOut, "granted") {
		t.Fatalf("single-UID probe did not run: \n%s", uidOut)
	}
	uidsOut, uidsErr, uidsCode := runFixture(t, selfFixture, "-probe", "-want", probeFile, "-uids", strconv.Itoa(self))
	if uidsCode != uidCode || uidsErr != uidErr || uidsOut != uidOut {
		t.Fatalf("-uids self -probe differs from -uid self:\n%s\n%s", uidOut, uidsOut)
	}
}
