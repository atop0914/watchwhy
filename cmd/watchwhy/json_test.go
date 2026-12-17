//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// decodeReport reads stdout as exactly one JSON object and nothing after it.
func decodeReport(t *testing.T, out string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("stdout has data after the JSON object (%v)\n%s", err, out)
	}
	return doc
}

func jsonObj(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%q is %T, want a JSON object", key, v)
	}
	return obj
}

func jsonPath(t *testing.T, doc map[string]any, path ...string) map[string]any {
	t.Helper()
	cur := doc
	for _, key := range path {
		cur = jsonObj(t, cur, key)
	}
	return cur
}

func jsonInt(t *testing.T, m map[string]any, key string) int64 {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	num, ok := v.(json.Number)
	if !ok {
		t.Fatalf("%q is %T (%v), want a number", key, v, v)
	}
	n, err := num.Int64()
	if err != nil {
		t.Fatalf("%q = %s is not an integer: %v", key, num, err)
	}
	return n
}

func jsonUint(t *testing.T, m map[string]any, key string) uint64 {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	num, ok := v.(json.Number)
	if !ok {
		t.Fatalf("%q is %T (%v), want a number", key, v, v)
	}
	n, err := strconv.ParseUint(num.String(), 10, 64)
	if err != nil {
		t.Fatalf("%q = %s is not an unsigned integer: %v", key, num, err)
	}
	return n
}

func jsonStr(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("%q is %T (%v), want a string", key, v, v)
	}
	return s
}

func jsonBool(t *testing.T, m map[string]any, key string) bool {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("%q is %T (%v), want a boolean", key, v, v)
	}
	return b
}

// jsonNull asserts the key exists and is null: not absent, not 0, not {}.
func jsonNull(t *testing.T, m map[string]any, key string) {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("key %q is absent; null must be explicit in %v", key, m)
	}
	if v != nil {
		t.Fatalf("%q is %T (%v), want null", key, v, v)
	}
}

func jsonArr(t *testing.T, m map[string]any, key string) []any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("%q is %T (%v), want a JSON array ([] or elements, never null)", key, v, v)
	}
	return arr
}

func runJSON(t *testing.T, fixture string, extra ...string) (map[string]any, string, string, int) {
	t.Helper()
	return runJSONAs(t, fixture, 4242, extra...)
}

func runJSONAs(t *testing.T, fixture string, uid int, extra ...string) (map[string]any, string, string, int) {
	t.Helper()
	args := []string{"-json", "-uid", strconv.Itoa(uid),
		"-proc", filepath.Join(fixture, "proc"), "-sys", filepath.Join(fixture, "sys")}
	args = append(args, extra...)
	out, errOut, code := runWith(t, args...)
	return decodeReport(t, out), out, errOut, code
}

func TestJSONCompleteLedgerUsesMeasuredValuesAndArrays(t *testing.T) {
	root := writeFixture(t, ledger())
	doc, raw, errOut, code := runJSON(t, root)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, raw)
	}
	if got := jsonInt(t, doc, "schema_version"); got != 1 {
		t.Fatalf("schema_version = %d, want 1", got)
	}
	if got := jsonInt(t, doc, "uid"); got != 4242 {
		t.Fatalf("uid = %d, want 4242", got)
	}
	watches := jsonPath(t, doc, "limits", "max_user_watches")
	if got := jsonInt(t, watches, "value"); got != 65536 {
		t.Fatalf("max_user_watches.value = %d, want 65536", got)
	}
	jsonNull(t, watches, "error")

	env := jsonObj(t, doc, "environment")
	for _, key := range []string{"mount_namespace", "limit_writability", "user_namespace"} {
		if state := jsonStr(t, jsonObj(t, env, key), "state"); state == "" {
			t.Fatalf("environment.%s.state is empty", key)
		}
	}
	// The fixture has no namespace files: unknown must carry an error, never a
	// fabricated same/writable/trivial.
	mount := jsonObj(t, env, "mount_namespace")
	if jsonStr(t, mount, "state") == "unknown" {
		if jsonStr(t, mount, "error") == "" {
			t.Fatalf("unknown mount namespace has no error: %v", mount)
		}
		jsonNull(t, mount, "self_inode")
		jsonNull(t, mount, "pid1_inode")
	}

	head := jsonObj(t, doc, "headroom")
	if got := jsonInt(t, head, "instances_left"); got != 127 {
		t.Fatalf("headroom.instances_left = %d, want 127", got)
	}
	if got := jsonInt(t, head, "watches_left"); got != 65535 {
		t.Fatalf("headroom.watches_left = %d, want 65535", got)
	}
	if jsonStr(t, head, "scope") == "" {
		t.Fatalf("headroom.scope is empty")
	}

	ledger := jsonObj(t, doc, "ledger")
	if !jsonBool(t, ledger, "complete") {
		t.Fatalf("complete ledger reported as incomplete: %v", ledger)
	}
	for key, want := range map[string]int64{
		"processes_read":   2,
		"instances_in_use": 1,
		"watches_in_use":   1,
		"holders_hidden":   0,
		"other_processes":  1,
	} {
		if got := jsonInt(t, ledger, key); got != want {
			t.Fatalf("ledger.%s = %d, want %d", key, got, want)
		}
	}
	holders := jsonArr(t, ledger, "holders")
	if len(holders) != 1 {
		t.Fatalf("ledger.holders = %v, want one row", holders)
	}
	row := holders[0].(map[string]any)
	if got := jsonInt(t, row, "pid"); got != 100 {
		t.Fatalf("holder pid = %d, want 100", got)
	}
	if got := jsonInt(t, row, "watches"); got != 1 {
		t.Fatalf("holder watches = %d, want 1", got)
	}
	if got := jsonInt(t, row, "instances"); got != 1 {
		t.Fatalf("holder instances = %d, want 1", got)
	}
	if got := jsonStr(t, row, "command"); got != "helper" {
		t.Fatalf("holder command = %q, want helper", got)
	}
	for _, key := range []string{"gaps", "truncations", "identity"} {
		if len(jsonArr(t, ledger, key)) != 0 {
			t.Fatalf("ledger.%s should be an empty array, got %v", key, ledger[key])
		}
	}
	// Reverse: unrequested sections are null, never fabricated empty objects or
	// zero-valued measurements.
	jsonNull(t, doc, "want")
	jsonNull(t, doc, "paths")
	jsonNull(t, doc, "by_path")
}

func TestJSONUnreadableLimitIsNullAndReadableZeroStaysZero(t *testing.T) {
	// Unknown must be null with a reason, and the readable limit next to it
	// must still be a number.
	files := ledger()
	delete(files, "sys/max_user_instances")
	root := writeFixture(t, files)
	doc, raw, _, code := runJSON(t, root)
	if code != exitIncomplete {
		t.Fatalf("exit %d, want %d for an unreadable limit", code, exitIncomplete)
	}
	limitsObj := jsonObj(t, doc, "limits")
	inst := jsonObj(t, limitsObj, "max_user_instances")
	jsonNull(t, inst, "value")
	if msg := jsonStr(t, inst, "error"); !strings.Contains(msg, "max_user_instances") {
		t.Fatalf("unreadable limit error does not name the path: %q", msg)
	}
	if !strings.Contains(raw, `"value": null`) {
		t.Fatalf("unknown limit did not serialize as null:\n%s", raw)
	}
	if got := jsonInt(t, jsonObj(t, limitsObj, "max_user_watches"), "value"); got != 65536 {
		t.Fatalf("readable limit vanished when a sibling was unreadable: %d", got)
	}
	head := jsonObj(t, doc, "headroom")
	jsonNull(t, head, "instances_left")
	if got := jsonInt(t, head, "watches_left"); got != 65535 {
		t.Fatalf("headroom for a readable limit must stay a number, got %d", got)
	}
	// Reverse: a limit that was really read as zero is 0, not null.
	zero := ledger()
	zero["sys/max_queued_events"] = "0\n"
	zroot := writeFixture(t, zero)
	zdoc, zraw, _, zcode := runJSON(t, zroot)
	if zcode != exitOK {
		t.Fatalf("exit %d, want 0 for readable limits including zero\n%s", zcode, zraw)
	}
	q := jsonObj(t, jsonObj(t, zdoc, "limits"), "max_queued_events")
	if got := jsonInt(t, q, "value"); got != 0 {
		t.Fatalf("readable zero limit = %d, want 0", got)
	}
	jsonNull(t, q, "error")
}

func TestJSONZeroWatchScanUsesEmptyArraysNotNull(t *testing.T) {
	files := ledger()
	for k := range files {
		if strings.HasPrefix(k, "proc/100/") {
			delete(files, k)
		}
	}
	root := writeFixture(t, files)
	doc, raw, _, code := runJSON(t, root, "-paths", "-by-path")
	if code != exitOK {
		t.Fatalf("exit %d, want 0 for a complete scan with no watches\n%s", code, raw)
	}
	ledger := jsonObj(t, doc, "ledger")
	if got := jsonInt(t, ledger, "instances_in_use"); got != 0 {
		t.Fatalf("instances_in_use = %d, want 0", got)
	}
	if got := jsonInt(t, ledger, "watches_in_use"); got != 0 {
		t.Fatalf("watches_in_use = %d, want 0", got)
	}
	if got := jsonInt(t, ledger, "other_processes"); got != 1 {
		t.Fatalf("other_processes = %d, want 1", got)
	}
	for _, key := range []string{"holders", "gaps", "truncations", "identity"} {
		if arr := jsonArr(t, ledger, key); len(arr) != 0 {
			t.Fatalf("ledger.%s should be [], got %v", key, arr)
		}
	}
	for _, want := range []string{`"holders": []`, `"gaps": []`, `"truncations": []`, `"identity": []`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("empty list did not encode as %s:\n%s", want, raw)
		}
	}
	// -paths was asked for, and there was nothing to resolve: answers is [],
	// the walk is null because no search ran.
	paths := jsonObj(t, doc, "paths")
	if arr := jsonArr(t, paths, "answers"); len(arr) != 0 {
		t.Fatalf("paths.answers should be [], got %v", arr)
	}
	jsonNull(t, paths, "walk")
	if !strings.Contains(raw, `"answers": []`) {
		t.Fatalf("answers should encode as []:\n%s", raw)
	}
	byPath := jsonObj(t, doc, "by_path")
	if got := jsonInt(t, byPath, "watches"); got != 0 {
		t.Fatalf("by_path.watches = %d, want 0", got)
	}
	if arr := jsonArr(t, byPath, "groups"); len(arr) != 0 {
		t.Fatalf("by_path.groups should be [], got %v", arr)
	}
	if !strings.Contains(raw, `"groups": []`) {
		t.Fatalf("groups should encode as []:\n%s", raw)
	}
}

func TestJSONDoesNotChangeExitCodeInAnyState(t *testing.T) {
	// One fixture per exit state, each run with and without -json.
	type tc struct {
		name  string
		setup func(t *testing.T) (string, []string)
		want  int
	}
	cases := []tc{
		{
			name: "complete",
			setup: func(t *testing.T) (string, []string) {
				return writeFixture(t, ledger()), nil
			},
			want: exitOK,
		},
		{
			name: "want blocked",
			setup: func(t *testing.T) (string, []string) {
				_, watched, _ := wantTree(t)
				return writeFixture(t, watching(t, watched)), []string{"-want", watched}
			},
			want: exitNo,
		},
		{
			name: "want fits",
			setup: func(t *testing.T) (string, []string) {
				_, watched, other := wantTree(t)
				return writeFixture(t, watching(t, watched)), []string{"-want", other}
			},
			want: exitOK,
		},
		{
			name: "budget truncated",
			setup: func(t *testing.T) (string, []string) {
				return writeFixture(t, ledger()), []string{"-budget-procs", "1"}
			},
			want: exitIncomplete,
		},
		{
			name: "unreadable limit",
			setup: func(t *testing.T) (string, []string) {
				files := ledger()
				delete(files, "sys/max_user_instances")
				return writeFixture(t, files), nil
			},
			want: exitIncomplete,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, extra := c.setup(t)
			base := []string{"-uid", "4242",
				"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys")}
			base = append(base, extra...)
			textOut, _, textCode := runWith(t, base...)
			jsonOut, errOut, jsonCode := runWith(t, append([]string{"-json"}, base...)...)
			if textCode != c.want {
				t.Fatalf("text exit %d, want %d\n%s", textCode, c.want, textOut)
			}
			if jsonCode != textCode {
				t.Fatalf("-json exit %d, text exit %d (stderr %q)", jsonCode, textCode, errOut)
			}
			decodeReport(t, jsonOut)
			// Reverse: the text encoding is still text.
			if !strings.HasPrefix(strings.TrimSpace(textOut), "inotify limits") {
				t.Fatalf("text report changed shape: %q", textOut)
			}
		})
	}
}

func TestJSONUsageErrorLeavesStdoutEmpty(t *testing.T) {
	cases := [][]string{
		{"-json", "-nope"},
		{"-json", "-by-path"},
		{"-json", "-uid", "-1"},
		{"-json", "positional"},
		{"-json", "-min-watches", "-2"},
	}
	for _, args := range cases {
		out, errOut, code := runWith(t, args...)
		if code != exitUsage {
			t.Fatalf("%v: exit %d, want %d", args, code, exitUsage)
		}
		if out != "" {
			t.Fatalf("%v: usage error wrote to stdout: %q", args, out)
		}
		if errOut == "" {
			t.Fatalf("%v: usage error printed no diagnostic", args)
		}
	}
}

func TestJSONMinWatchesFiltersOnlyTheDetailList(t *testing.T) {
	fixture, real, _ := repeatFixture(t)
	args := []string{"-paths", "-by-path", "-paths-root", real}

	doc, raw, errOut, code := runJSON(t, fixture, append(args, "-min-watches", "2")...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, raw)
	}
	ledger := jsonObj(t, doc, "ledger")
	if got := jsonInt(t, ledger, "watches_in_use"); got != 3 {
		t.Fatalf("filtered scan changed watches_in_use: %d", got)
	}
	if got := jsonInt(t, ledger, "instances_in_use"); got != 3 {
		t.Fatalf("filtered scan changed instances_in_use: %d", got)
	}
	if got := jsonInt(t, ledger, "holders_hidden"); got != 1 {
		t.Fatalf("holders_hidden = %d, want 1", got)
	}
	shown := jsonArr(t, ledger, "holders")
	if len(shown) != 1 {
		t.Fatalf("holders = %v, want only the pid with >= 2 watches", shown)
	}
	if got := jsonInt(t, shown[0].(map[string]any), "pid"); got != 100 {
		t.Fatalf("shown pid = %d, want 100", got)
	}
	if !strings.Contains(raw, `"holders_hidden": 1`) {
		t.Fatalf("hidden count missing from JSON:\n%s", raw)
	}
	by := jsonObj(t, doc, "by_path")
	if got := jsonInt(t, by, "watches"); got != 3 {
		t.Fatalf("by_path.watches = %d, want the whole scan's 3", got)
	}
	groups := jsonArr(t, by, "groups")
	if len(groups) != 1 {
		t.Fatalf("by_path.groups = %v, want the group built from the whole scan", groups)
	}
	grp := groups[0].(map[string]any)
	if got := jsonInt(t, grp, "watches"); got != 3 {
		t.Fatalf("group watches = %d, want 3", got)
	}
	if got := jsonInt(t, grp, "instances"); got != 3 {
		t.Fatalf("group instances = %d, want 3", got)
	}
	if got := jsonInt(t, grp, "processes"); got != 2 {
		t.Fatalf("group processes = %d, want 2", got)
	}

	// Reverse: without the filter both rows are listed and nothing is hidden;
	// the totals and the group do not change either way.
	unfiltered, _, _, ucode := runJSON(t, fixture, args...)
	if ucode != exitOK {
		t.Fatalf("unfiltered exit %d", ucode)
	}
	ul := jsonObj(t, unfiltered, "ledger")
	if got := jsonInt(t, ul, "holders_hidden"); got != 0 {
		t.Fatalf("unfiltered holders_hidden = %d, want 0", got)
	}
	if got := len(jsonArr(t, ul, "holders")); got != 2 {
		t.Fatalf("unfiltered holders = %d rows, want 2", got)
	}
	if got := jsonInt(t, ul, "watches_in_use"); got != 3 {
		t.Fatalf("unfiltered watches_in_use = %d, want 3", got)
	}
	ugroups := jsonArr(t, jsonObj(t, unfiltered, "by_path"), "groups")
	if len(ugroups) != 1 || jsonInt(t, ugroups[0].(map[string]any), "watches") != 3 {
		t.Fatalf("unfiltered group changed: %v", ugroups)
	}

	// Filtering everything out must leave [] (not null) and still disclose 2.
	empty, eraw, _, ecode := runJSON(t, fixture, append(args, "-min-watches", "4")...)
	if ecode != exitOK {
		t.Fatalf("all-hidden exit %d", ecode)
	}
	el := jsonObj(t, empty, "ledger")
	if got := jsonInt(t, el, "holders_hidden"); got != 2 {
		t.Fatalf("all-hidden holders_hidden = %d, want 2", got)
	}
	if arr := jsonArr(t, el, "holders"); len(arr) != 0 {
		t.Fatalf("all-hidden holders should be [], got %v", arr)
	}
	if !strings.Contains(eraw, `"holders": []`) {
		t.Fatalf("all-hidden holders did not encode as []:\n%s", eraw)
	}
	eg := jsonArr(t, jsonObj(t, empty, "by_path"), "groups")
	if len(eg) != 1 {
		t.Fatalf("all-hidden filter removed the group: %v", eg)
	}
}

func TestJSONWantCarriesHitsReasonAndNullableProbe(t *testing.T) {
	_, watched, other := wantTree(t)
	fixture := writeFixture(t, watching(t, watched))
	dev, ino := devInoOf(t, watched)

	doc, raw, _, code := runJSON(t, fixture, "-want", watched)
	if code != exitNo {
		t.Fatalf("-want watched path exit %d, want %d\n%s", code, exitNo, raw)
	}
	wantObj := jsonObj(t, doc, "want")
	if got := jsonStr(t, wantObj, "state"); got != "blocked" {
		t.Fatalf("want.state = %q, want blocked", got)
	}
	if got := jsonStr(t, wantObj, "reason"); got != "already-watched" {
		t.Fatalf("want.reason = %q, want already-watched", got)
	}
	if got := jsonStr(t, wantObj, "path"); got != watched {
		t.Fatalf("want.path = %q, want %q", got, watched)
	}
	if got := jsonUint(t, wantObj, "dev"); got != dev {
		t.Fatalf("want.dev = %d, want %d", got, dev)
	}
	if got := jsonUint(t, wantObj, "ino"); got != ino {
		t.Fatalf("want.ino = %d, want %d", got, ino)
	}
	hits := jsonArr(t, wantObj, "hits")
	if len(hits) != 1 {
		t.Fatalf("want.hits = %v, want one hit", hits)
	}
	hit := hits[0].(map[string]any)
	if got := jsonInt(t, hit, "pid"); got != 100 {
		t.Fatalf("hit.pid = %d, want 100", got)
	}
	if got := jsonInt(t, hit, "fd"); got != 4 {
		t.Fatalf("hit.fd = %d, want 4", got)
	}
	if got := jsonInt(t, hit, "wd"); got != 1 {
		t.Fatalf("hit.wd = %d, want 1", got)
	}
	if got := jsonInt(t, hit, "mask"); got != 0xfff {
		t.Fatalf("hit.mask = %#x, want 0xfff", got)
	}
	if got := jsonStr(t, hit, "command"); got != "helper" {
		t.Fatalf("hit.command = %q, want helper", got)
	}
	if got := jsonInt(t, wantObj, "watch_limit"); got != 65536 {
		t.Fatalf("watch_limit = %d, want 65536", got)
	}
	if got := jsonInt(t, wantObj, "watch_left"); got != 65535 {
		t.Fatalf("watch_left = %d, want 65535", got)
	}
	if got := jsonInt(t, wantObj, "instance_limit"); got != 128 {
		t.Fatalf("instance_limit = %d, want 128", got)
	}
	if got := jsonInt(t, wantObj, "instance_left"); got != 127 {
		t.Fatalf("instance_left = %d, want 127", got)
	}
	if got := jsonInt(t, wantObj, "gaps"); got != 0 {
		t.Fatalf("gaps = %d, want 0", got)
	}
	if arr := jsonArr(t, wantObj, "unreadable_limits"); len(arr) != 0 {
		t.Fatalf("unreadable_limits should be [] when all read, got %v", arr)
	}
	jsonNull(t, wantObj, "caveat")
	// Reverse: no probe was requested, so it is null rather than a fabricated
	// "granted" object.
	jsonNull(t, wantObj, "probe")

	// A fits verdict has no reason: null, not an empty string.
	fitsDoc, fitsRaw, _, fcode := runJSON(t, fixture, "-want", other)
	if fcode != exitOK {
		t.Fatalf("-want unwatched path exit %d, want 0\n%s", fcode, fitsRaw)
	}
	fits := jsonObj(t, fitsDoc, "want")
	if got := jsonStr(t, fits, "state"); got != "fits" {
		t.Fatalf("want.state = %q, want fits", got)
	}
	jsonNull(t, fits, "reason")
	if arr := jsonArr(t, fits, "hits"); len(arr) != 0 {
		t.Fatalf("fits.hits should be [], got %v", arr)
	}

	// -probe runs for real: an unwatched path fits and the trial grants. It
	// answers only for this process's own real UID, so the fixture is built
	// for os.Getuid() rather than the synthetic 4242.
	probeFixture := writeFixture(t, watchingAs(t, watched, os.Getuid()))
	probeDoc, probeRaw, _, pcode := runJSONAs(t, probeFixture, os.Getuid(), "-want", other, "-probe")
	if pcode != exitOK {
		t.Fatalf("-probe exit %d, want 0\n%s", pcode, probeRaw)
	}
	probe := jsonObj(t, jsonObj(t, probeDoc, "want"), "probe")
	if got := jsonStr(t, probe, "outcome"); got != "granted" {
		t.Fatalf("probe.outcome = %q, want granted", got)
	}
	jsonNull(t, probe, "call")
	jsonNull(t, probe, "errno")
	jsonNull(t, probe, "reason")

	// Unreadable watch limit: unknown with null numbers, never 0 left.
	limFiles := watching(t, watched)
	delete(limFiles, "sys/max_user_watches")
	limFixture := writeFixture(t, limFiles)
	udoc, uraw, _, ucode := runJSON(t, limFixture, "-want", other)
	if ucode != exitIncomplete {
		t.Fatalf("unreadable-limit -want exit %d, want %d\n%s", ucode, exitIncomplete, uraw)
	}
	unknown := jsonObj(t, udoc, "want")
	if got := jsonStr(t, unknown, "state"); got != "unknown" {
		t.Fatalf("want.state = %q, want unknown", got)
	}
	if got := jsonStr(t, unknown, "reason"); got != "limits-unreadable" {
		t.Fatalf("want.reason = %q, want limits-unreadable", got)
	}
	jsonNull(t, unknown, "watch_limit")
	jsonNull(t, unknown, "watch_left")
	if arr := jsonArr(t, unknown, "unreadable_limits"); len(arr) == 0 {
		t.Fatalf("unreadable_limits is empty although the watch limit was unreadable")
	}
	head := jsonObj(t, udoc, "headroom")
	jsonNull(t, head, "watches_left")
}

func TestJSONPathsAndByPathCarrySearchResults(t *testing.T) {
	fixture, real, watched := repeatFixture(t)
	dev, ino := devInoOf(t, watched)
	args := []string{"-paths", "-by-path", "-paths-root", real}

	doc, raw, errOut, code := runJSON(t, fixture, args...)
	if code != exitOK {
		t.Fatalf("exit %d, want 0; stderr %q\n%s", code, errOut, raw)
	}
	paths := jsonObj(t, doc, "paths")
	answers := jsonArr(t, paths, "answers")
	if len(answers) != 1 {
		t.Fatalf("paths.answers = %v, want one answer", answers)
	}
	ans := answers[0].(map[string]any)
	if got := jsonUint(t, ans, "dev"); got != dev {
		t.Fatalf("paths answer dev = %d, want %d", got, dev)
	}
	if got := jsonUint(t, ans, "ino"); got != ino {
		t.Fatalf("paths answer ino = %d, want %d", got, ino)
	}
	names := jsonArr(t, ans, "names")
	if len(names) == 0 {
		t.Fatalf("paths answer carries no name")
	}
	name := names[0].(map[string]any)
	if got := jsonStr(t, name, "path"); got != watched {
		t.Fatalf("name.path = %q, want %q", got, watched)
	}
	if got := jsonStr(t, name, "evidence"); got != "direct" {
		t.Fatalf("name.evidence = %q, want direct", got)
	}
	jsonNull(t, ans, "missing")
	walk := jsonObj(t, paths, "walk")
	roots := jsonArr(t, walk, "roots")
	if len(roots) != 1 || roots[0] != real {
		t.Fatalf("walk.roots = %v, want [%s]", roots, real)
	}
	if got := jsonInt(t, walk, "entries_read"); got <= 0 {
		t.Fatalf("walk.entries_read = %d, want > 0", got)
	}
	if got := jsonInt(t, walk, "entries_limit"); got != 200000 {
		t.Fatalf("walk.entries_limit = %d, want 200000", got)
	}

	by := jsonObj(t, doc, "by_path")
	if got := jsonInt(t, by, "watches"); got != 3 {
		t.Fatalf("by_path.watches = %d, want 3", got)
	}
	groups := jsonArr(t, by, "groups")
	if len(groups) != 1 {
		t.Fatalf("by_path.groups = %v, want one group", groups)
	}
	grp := groups[0].(map[string]any)
	if got := jsonInt(t, grp, "watches"); got != 3 {
		t.Fatalf("group.watches = %d, want 3", got)
	}
	if got := jsonInt(t, grp, "instances"); got != 3 {
		t.Fatalf("group.instances = %d, want 3", got)
	}
	if got := jsonInt(t, grp, "processes"); got != 2 {
		t.Fatalf("group.processes = %d, want 2", got)
	}
	gh := jsonArr(t, grp, "holders")
	if len(gh) != 3 {
		t.Fatalf("group holders = %v, want 3 rows", gh)
	}
	groupName := jsonObj(t, grp, "name")
	gnames := jsonArr(t, groupName, "names")
	if len(gnames) == 0 || jsonStr(t, gnames[0].(map[string]any), "path") != watched {
		t.Fatalf("group name = %v, want %s", gnames, watched)
	}
	jsonNull(t, groupName, "missing")

	// Same input twice: byte-identical JSON.
	_, second, _, code2 := runJSON(t, fixture, args...)
	if code2 != exitOK {
		t.Fatalf("second run exit %d", code2)
	}
	if second != raw {
		t.Fatalf("two JSON runs over the same fixture differ:\n%s\n%s", raw, second)
	}
}

// brokenWriter fails every write, simulating a closed pipe or full disk.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

func TestJSONWriteFailureDoesNotExitZero(t *testing.T) {
	root := writeFixture(t, ledger())
	base := []string{"-uid", "4242",
		"-proc", filepath.Join(root, "proc"), "-sys", filepath.Join(root, "sys")}

	var errOut strings.Builder
	code := run(append([]string{"-json"}, base...), brokenWriter{}, &errOut)
	if code == exitOK {
		t.Fatalf("a JSON write failure exited 0; stderr %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "write JSON report") {
		t.Fatalf("write failure was not reported: %q", errOut.String())
	}
	// Reverse: the same command with a working stdout succeeds.
	okOut, _, okCode := runWith(t, append([]string{"-json"}, base...)...)
	if okCode != exitOK {
		t.Fatalf("control run exit %d", okCode)
	}
	decodeReport(t, okOut)

	// The text renderer keeps its own write-error guarantee after the refactor.
	var textErr strings.Builder
	if tcode := run(base, brokenWriter{}, &textErr); tcode == exitOK {
		t.Fatalf("a text report write failure exited 0")
	}
}
