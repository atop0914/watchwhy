#!/bin/bash
# README rehearsal: run the commands the README tells a user to run, and assert
# both the exit code and the lines that make the answer the answer.
#
# It builds the binary from this tree and drives it against a fixture process
# table and limit directory under a temporary directory, plus one no-argument
# run against the real /proc. No network access is needed. The fixture uses the
# real UID of whoever runs the script, so -probe exercises the same-UID path the
# README describes instead of a mock.
#
# A check that only echoed the exit code would pass a binary that printed
# nothing, so every case also matches the sentences it must print and (where a
# wrong answer would be dangerous) rejects the sentence that must not appear.
#
# Requires: bash, coreutils (stat), grep, python3 (JSON is parsed, not grepped),
# go.
set -euo pipefail

cd "$(dirname "$0")/.."

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

PASS=0
OUT=""
ERR=""
RC=0

fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}

ok() {
	PASS=$((PASS + 1))
	printf 'ok %2d - %s\n' "$PASS" "$1"
}

dump() {
	# Only a regular file can be printed as evidence: OUT is /dev/null for the
	# /dev/full cases, and cat on a character device never ends.
	[ -f "$1" ] || return 0
	printf -- '--- %s ---\n' "$1" >&2
	cat "$1" >&2
}

# need_re LABEL FILE REGEX: FILE must have a line matching REGEX.
need_re() {
	if ! grep -qE -- "$3" "$2"; then
		dump "$2"
		fail "$1: no line matches /$3/"
	fi
	ok "$1"
}

# need_f LABEL FILE TEXT: FILE must contain TEXT literally.
need_f() {
	if ! grep -qF -- "$3" "$2"; then
		dump "$2"
		fail "$1: does not contain: $3"
	fi
	ok "$1"
}

# reject_re LABEL FILE REGEX: FILE must not have a line matching REGEX.
reject_re() {
	if grep -qE -- "$3" "$2"; then
		dump "$2"
		fail "$1: a line matches /$3/ but must not"
	fi
	ok "$1"
}

expect_rc() { # LABEL WANT
	if [ "$RC" -ne "$2" ]; then
		dump "$ERR"
		dump "$OUT"
		fail "$1: exit $RC, want $2"
	fi
	ok "$1"
}

run_case() { # OUT ERR ARGS...
	OUT=$1
	ERR=$2
	shift 2
	set +e
	"$BIN" "$@" >"$OUT" 2>"$ERR"
	RC=$?
	set -e
}

# ---------- build ----------

BIN=$TMP/watchwhy
go build -o "$BIN" ./cmd/watchwhy
echo "built $BIN"

# ---------- 0. version: names the tool and its release ----------

run_case "$TMP/version.out" "$TMP/version.err" version
expect_rc "version: exit 0" 0
need_re "version: one line names the tool and a version string" "$TMP/version.out" '^watchwhy (dev|v[0-9][^[:space:]]*)$'
if [ "$(wc -l < "$TMP/version.out")" -eq 1 ] && [ ! -s "$TMP/version.err" ]; then
	ok "version: exactly one line on stdout and nothing on stderr"
else
	dump "$TMP/version.out"
	dump "$TMP/version.err"
	fail "version: stdout should be one line and stderr empty"
fi

run_case "$TMP/version_extra.out" "$TMP/version_extra.err" version extra
expect_rc "version with a second word: exit 2" 2
if [ -s "$TMP/version_extra.out" ]; then
	dump "$TMP/version_extra.out"
	fail "version with a second word wrote to stdout"
fi
ok "version with a second word leaves stdout empty"
need_f "version with a second word: names the unexpected argument" "$TMP/version_extra.err" 'unexpected argument "version"'

run_case "$TMP/version_flag.out" "$TMP/version_flag.err" -version
expect_rc "-version is not a flag: exit 2" 2
if [ -s "$TMP/version_flag.out" ]; then
	dump "$TMP/version_flag.out"
	fail "-version wrote to stdout"
fi
ok "-version leaves stdout empty"
need_f "-version: names the unknown flag" "$TMP/version_flag.err" "flag provided but not defined: -version"

# ---------- fixture ----------
#
# The fixture is the same shape as the README's example: one process holding
# two instances of one watched file, a second process holding one instance of
# the same file, a third process of the same UID holding nothing, and a process
# of another UID holding an unrelated watch.
#
# The device number in fdinfo is the kernel's 12:20 encoding, while stat(2)
# reports the wide encoding, so the conversion is done the same way
# procscan.KernelDev does it. Using stat's raw number instead would be right
# on this machine's overlay/tmpfs and wrong on the CI runner's /tmp.

NOW=$(id -u)
OTHER=65534
if [ "$NOW" -eq "$OTHER" ]; then
	OTHER=65533
fi
if [ "$NOW" -lt "$OTHER" ]; then
	LOW=$NOW
	HIGH=$OTHER
else
	LOW=$OTHER
	HIGH=$NOW
fi

ROOT=$TMP/fixture
DATA=$ROOT/data
PROC=$ROOT/proc
SYS=$ROOT/sys
SYS_MISSING=$ROOT/sys-missing-watch-limit
mkdir -p "$DATA" "$PROC" "$SYS" "$SYS_MISSING"
printf 'watched\n' >"$DATA/watched.txt"
printf 'other\n' >"$DATA/other.txt"
printf '65536\n' >"$SYS/max_user_watches"
printf '128\n' >"$SYS/max_user_instances"
printf '16384\n' >"$SYS/max_queued_events"
# Same limits except the one -want depends on: value null + error, never zero.
printf '128\n' >"$SYS_MISSING/max_user_instances"
printf '16384\n' >"$SYS_MISSING/max_queued_events"

sdev_ino() { # PATH -> "sdev ino"
	local stats d i major minor
	stats=$(stat -c '%d %i' -- "$1")
	d=${stats%% *}
	i=${stats##* }
	major=$(((d >> 8) & 0xfff))
	minor=$(((d & 0xff) | ((d >> 12) & 0xfff00)))
	printf '%s %s\n' "$(((major << 20) | minor))" "$i"
}

read -r WATCHED_SDEV WATCHED_INO < <(sdev_ino "$DATA/watched.txt")
read -r OTHER_SDEV OTHER_INO < <(sdev_ino "$DATA/other.txt")

new_proc() { # PID UID COMM
	mkdir -p "$PROC/$1/fd" "$PROC/$1/fdinfo"
	printf 'Name:\t%s\nUid:\t%s\t%s\t%s\t%s\n' "$3" "$2" "$2" "$2" "$2" >"$PROC/$1/status"
	printf '%s\n' "$3" >"$PROC/$1/comm"
}

add_watch() { # PID FD WD SDEV INO
	printf 'inotify wd:%x ino:%x sdev:%x mask:fff ignored_mask:0\n' "$3" "$5" "$4" >"$PROC/$1/fdinfo/$2"
	ln -s anon_inode:inotify "$PROC/$1/fd/$2"
}

new_proc 100 "$NOW" holder
add_watch 100 4 1 "$WATCHED_SDEV" "$WATCHED_INO"
add_watch 100 5 1 "$WATCHED_SDEV" "$WATCHED_INO"
new_proc 101 "$NOW" repeat
add_watch 101 4 1 "$WATCHED_SDEV" "$WATCHED_INO"
new_proc 102 "$NOW" idle
ln -s /dev/null "$PROC/102/fd/3"
printf 'pos:\t0\nflags:\t02\n' >"$PROC/102/fdinfo/3"
new_proc 200 "$OTHER" other
add_watch 200 4 1 "$OTHER_SDEV" "$OTHER_INO"

FIX=(-proc "$PROC" -sys "$SYS")

# ---------- 1. no arguments: the whole report against the real /proc ----------

run_case "$TMP/noargs.out" "$TMP/noargs.err"
# The no-argument command reads the ambient /proc. Where every process of the
# caller's UID can be read the report is whole (exit 0). On GitHub's runner
# three same-UID processes refuse fdinfo, so the same command correctly answers
# "incomplete" (exit 3). Both are documented answers: what is asserted is that
# the code is one of the two and that the body agrees with the code it printed.
case "$RC" in
0)
	reject_re "no arguments: exit 0 and the report does not say incomplete" "$TMP/noargs.out" '^incomplete$'
	;;
3)
	need_re "no arguments: exit 3 is disclosed as incomplete" "$TMP/noargs.out" '^incomplete$'
	need_re "no arguments: incomplete names an unreadable pid" "$TMP/noargs.out" '^  pid [0-9]+ unreadable -> '
	need_re "no arguments: says only the readable processes are accounted" "$TMP/noargs.out" '^none of the [0-9]+ processes we could read holds an inotify descriptor; .*could not be read'
	reject_re "no arguments: a gapped report must not say no process holds one" "$TMP/noargs.out" '^no process of uid '
	;;
*)
	dump "$TMP/noargs.out"
	dump "$TMP/noargs.err"
	fail "no arguments: exit $RC, want 0 (whole) or 3 (incomplete)"
	;;
esac
need_re "no arguments: limits heading names the kernel directory" "$TMP/noargs.out" '^inotify limits[[:space:]]+/proc/sys/fs/inotify$'
need_re "no arguments: all three limits are printed" "$TMP/noargs.out" '^  max_user_watches[[:space:]]+[0-9]+$'
need_re "no arguments: environment section is printed" "$TMP/noargs.out" '^environment$'
need_re "no arguments: mount namespace line" "$TMP/noargs.out" '^  mount namespace[[:space:]]+'
need_re "no arguments: limit writability line" "$TMP/noargs.out" '^  limit writability[[:space:]]+'
need_re "no arguments: user namespace line" "$TMP/noargs.out" '^  user namespace[[:space:]]+'
need_re "no arguments: subject names the caller uid" "$TMP/noargs.out" "^subject uid[[:space:]]+$NOW\$"
need_re "no arguments: headroom section is printed" "$TMP/noargs.out" '^headroom$'
reject_re "no arguments: unrequested -want section is absent" "$TMP/noargs.out" '^want$'
reject_re "no arguments: unrequested -paths section is absent" "$TMP/noargs.out" '^paths$'

# ---------- 2. -uid against the fixture ----------

run_case "$TMP/uid.out" "$TMP/uid.err" -uid "$NOW" "${FIX[@]}"
expect_rc "-uid: exit 0" 0
need_re "-uid: limits come from -sys" "$TMP/uid.out" '^  max_user_watches[[:space:]]+65536$'
need_re "-uid: instance headroom is 128 - 3" "$TMP/uid.out" '^  instance[[:space:]]+125 left of 128$'
need_re "-uid: watch headroom is 65536 - 3" "$TMP/uid.out" '^  watch[[:space:]]+65533 left of 65536$'
need_re "-uid: holder 100 lists 2 watches and 2 instances" "$TMP/uid.out" '^  100[[:space:]]+2[[:space:]]+2[[:space:]]+holder$'
need_re "-uid: holder 101 lists 1 watch and 1 instance" "$TMP/uid.out" '^  101[[:space:]]+1[[:space:]]+1[[:space:]]+repeat$'
need_re "-uid: the idle process is counted but not listed" "$TMP/uid.out" '^1 other process\(es\) of this uid hold no inotify descriptor$'
reject_re "-uid: a process holding nothing is not a table row" "$TMP/uid.out" '^  102[[:space:]]'
reject_re "-uid: a whole report does not say incomplete" "$TMP/uid.out" '^incomplete$'

# ---------- 3. -json: one object, null versus zero ----------

run_case "$TMP/uid.json" "$TMP/uid.json.err" -json -uid "$NOW" "${FIX[@]}"
expect_rc "-json: exit 0 (same code as text)" 0
if ! python3 - "$TMP/uid.json" "$NOW" <<'PY'
import json, sys

doc = json.load(open(sys.argv[1]))
now = int(sys.argv[2])

def want(cond, msg):
    if not cond:
        raise SystemExit(msg)

want(doc["schema_version"] == 1, "schema_version")
want(doc["uid"] == now, "uid")
want(doc["limits"]["max_user_watches"] == {"value": 65536, "error": None}, "max_user_watches")
want(doc["limits"]["max_user_instances"] == {"value": 128, "error": None}, "max_user_instances")
want(doc["limits"]["max_queued_events"] == {"value": 16384, "error": None}, "max_queued_events")
want(doc["headroom"]["instances_left"] == 125, "instances_left")
want(doc["headroom"]["watches_left"] == 65533, "watches_left")
ledger = doc["ledger"]
want(ledger["complete"] is True, "ledger.complete")
want(ledger["processes_read"] == 3, "ledger.processes_read")
want(ledger["instances_in_use"] == 3, "ledger.instances_in_use")
want(ledger["watches_in_use"] == 3, "ledger.watches_in_use")
want([h["pid"] for h in ledger["holders"]] == [100, 101], "ledger.holders")
want(ledger["other_processes"] == 1, "ledger.other_processes")
want(ledger["holders_hidden"] == 0, "ledger.holders_hidden")
want(ledger["gaps"] == [] and ledger["truncations"] == [] and ledger["identity"] == [], "empty lists are []")
want(doc["want"] is None and doc["paths"] is None and doc["by_path"] is None, "unrequested sections are null")
PY
then
	dump "$TMP/uid.json"
	fail "-json: document does not match the measured fixture"
fi
ok "-json: document is one object with the measured values and null unrequested sections"

# ---------- 4. an unreadable limit is null plus a reason, and exits 3 ----------

run_case "$TMP/limit_missing.json" "$TMP/limit_missing.json.err" -json -uid "$NOW" -proc "$PROC" -sys "$SYS_MISSING"
expect_rc "-json with a missing limit file: exit 3" 3
if ! python3 - "$TMP/limit_missing.json" <<'PY'
import json, sys

doc = json.load(open(sys.argv[1]))
watch = doc["limits"]["max_user_watches"]
if not (watch["value"] is None and isinstance(watch["error"], str) and watch["error"]):
    raise SystemExit("unreadable limit must be value:null plus a non-empty error, got %r" % (watch,))
if doc["limits"]["max_user_instances"] != {"value": 128, "error": None}:
    raise SystemExit("the readable limits must stay numbers")
if doc["headroom"]["watches_left"] is not None:
    raise SystemExit("headroom over an unreadable limit must be null, not 0")
if doc["headroom"]["instances_left"] != 125:
    raise SystemExit("headroom over a readable limit must still be a number")
PY
then
	dump "$TMP/limit_missing.json"
	fail "-json with a missing limit file: null/error semantics broken"
fi
ok "-json with a missing limit file: value is null with an error, readable limits stay numbers, headroom is null"
run_case "$TMP/limit_missing.out" "$TMP/limit_missing.err" -uid "$NOW" -proc "$PROC" -sys "$SYS_MISSING"
expect_rc "text with a missing limit file: exit 3" 3
need_re "text with a missing limit file: says the limit is unreadable" "$TMP/limit_missing.out" '^  limit unreadable -> '
need_re "text with a missing limit file: limit line says unknown" "$TMP/limit_missing.out" '^  max_user_watches[[:space:]]+unknown \('

# ---------- 5. -uids: sections, order, dedupe, collapse ----------

run_case "$TMP/uids.out" "$TMP/uids.err" -uids "$HIGH,$LOW,$HIGH" "${FIX[@]}"
expect_rc "-uids with duplicates out of order: exit 0" 0
headings=$(grep -c '^===== uid ' "$TMP/uids.out" || true)
if [ "$headings" -ne 2 ]; then
	dump "$TMP/uids.out"
	fail "-uids: expected 2 UID headings, got $headings"
fi
ok "-uids: deduplicated to two UID headings"
first=$(grep -m1 '^===== uid ' "$TMP/uids.out" | cut -d' ' -f3)
second=$(grep '^===== uid ' "$TMP/uids.out" | tail -n1 | cut -d' ' -f3)
if [ "$first" -ne "$LOW" ] || [ "$second" -ne "$HIGH" ]; then
	dump "$TMP/uids.out"
	fail "-uids: headings were $first then $second, want ascending $LOW then $HIGH"
fi
ok "-uids: headings ascend and duplicates collapse ($LOW then $HIGH)"
need_re "-uids: first section answers for the lower uid" "$TMP/uids.out" "^subject uid[[:space:]]+$LOW\$"
need_re "-uids: second section answers for the upper uid" "$TMP/uids.out" "^subject uid[[:space:]]+$HIGH\$"
# The lower uid is the caller's fixture (3 watches); the other uid holds 1.
need_re "-uids: the other uid's own numbers are printed" "$TMP/uids.out" '^  pid[[:space:]]+watches[[:space:]]+instances[[:space:]]+command$'
need_re "-uids: the other uid's holder is pid 200" "$TMP/uids.out" '^  200[[:space:]]+1[[:space:]]+1[[:space:]]+other$'

run_case "$TMP/collapsed.out" "$TMP/collapsed.err" -uids "$NOW,$NOW,$NOW" "${FIX[@]}"
expect_rc "-uids with one distinct uid: exit 0" 0
if ! cmp -s "$TMP/collapsed.out" "$TMP/uid.out"; then
	fail "-uids with one distinct uid must print exactly the -uid report byte for byte"
fi
ok "-uids collapsing to one uid is byte-identical to -uid (no heading)"
run_case "$TMP/collapsed.json" "$TMP/collapsed.json.err" -json -uids "$NOW,$NOW" "${FIX[@]}"
expect_rc "-json -uids with one distinct uid: exit 0" 0
if ! cmp -s "$TMP/collapsed.json" "$TMP/uid.json"; then
	fail "-json -uids collapsing to one uid must print exactly the -json document byte for byte"
fi
ok "-json -uids collapsing to one uid is byte-identical to -json"

# ---------- 6. -json -uids: NDJSON, one complete document per line ----------

run_case "$TMP/uids.ndjson" "$TMP/uids.ndjson.err" -json -uids "$HIGH,$LOW" "${FIX[@]}"
expect_rc "-json -uids: exit 0" 0
if ! python3 - "$TMP/uids.ndjson" "$TMP/uid.json" <<'PY'
import json, sys

lines = open(sys.argv[1]).read().splitlines()
if len(lines) != 2:
    raise SystemExit("expected 2 NDJSON lines, got %d" % len(lines))
docs = [json.loads(line) for line in lines]
keys = ["schema_version", "uid", "limits", "environment", "headroom", "ledger", "want", "paths", "by_path"]
for d in docs:
    if list(d.keys()) != keys:
        raise SystemExit("each line must be one complete document with all 9 keys; got %r" % (list(d.keys()),))
if docs[0]["uid"] >= docs[1]["uid"]:
    raise SystemExit("NDJSON lines must ascend by uid: %r" % ([d["uid"] for d in docs],))
single = json.load(open(sys.argv[2]))
mine = [d for d in docs if d["uid"] == single["uid"]][0]
if mine != single:
    raise SystemExit("a batch line must equal the single-uid document for that uid")
PY
then
	dump "$TMP/uids.ndjson"
	fail "-json -uids: lines are not complete ascending NDJSON documents"
fi
ok "-json -uids: two complete NDJSON documents, ascending, equal to the single-uid document"
reject_re "-json -uids: output is not a JSON array" "$TMP/uids.ndjson" '^\[$'

# ---------- 7. -want: fits, blocked, unknown ----------

run_case "$TMP/want_fits.out" "$TMP/want_fits.err" -uid "$NOW" "${FIX[@]}" -want "$DATA/other.txt"
expect_rc "-want on an unwatched path: exit 0" 0
need_re "-want fits: verdict sentence" "$TMP/want_fits.out" "^  verdict[[:space:]]+fits — uid $NOW does not watch this inode, and 65533 of 65536 watch\\(es\\) are left\$"
need_f "-want fits: names the path asked about" "$TMP/want_fits.out" "$DATA/other.txt"
reject_re "-want fits: must not also say blocked" "$TMP/want_fits.out" '^  verdict[[:space:]]+blocked'
reject_re "-want fits: must not also say unknown" "$TMP/want_fits.out" '^  verdict[[:space:]]+unknown'

run_case "$TMP/want_blocked.out" "$TMP/want_blocked.err" -uid "$NOW" "${FIX[@]}" -want "$DATA/watched.txt"
expect_rc "-want on a watched path: exit 1" 1
need_re "-want blocked: names the count and the uid" "$TMP/want_blocked.out" "^  verdict[[:space:]]+blocked — 3 watch\\(es\\) of uid $NOW already point at this inode\$"
need_re "-want blocked: lists the holder rows" "$TMP/want_blocked.out" '^  100[[:space:]]+4[[:space:]]+1[[:space:]]+0xfff[[:space:]]+holder$'
need_re "-want blocked: lists the second holder" "$TMP/want_blocked.out" '^  101[[:space:]]+4[[:space:]]+1[[:space:]]+0xfff[[:space:]]+repeat$'
reject_re "-want blocked: must not also say fits" "$TMP/want_blocked.out" 'verdict[[:space:]]+fits'
reject_re "-want blocked: must not say unknown" "$TMP/want_blocked.out" 'verdict[[:space:]]+unknown'

# A detail filter must not reach the verdict.
run_case "$TMP/want_filtered.out" "$TMP/want_filtered.err" -uid "$NOW" "${FIX[@]}" -want "$DATA/watched.txt" -min-watches 5
expect_rc "-want blocked with -min-watches 5: exit 1" 1
need_re "-want blocked with -min-watches 5: verdict is still blocked" "$TMP/want_filtered.out" '^  verdict[[:space:]]+blocked —'
need_re "-want blocked with -min-watches 5: hidden holders are disclosed" "$TMP/want_filtered.out" '^2 holder\(s\) with fewer than 5 watch\(es\) are not listed; the totals above include them$'
need_re "-want blocked with -min-watches 5: totals still count every watch" "$TMP/want_filtered.out" '^  watches in use[[:space:]]+3$'

# An incomplete walk cannot say "fits".
run_case "$TMP/want_unknown.out" "$TMP/want_unknown.err" -uid "$NOW" "${FIX[@]}" -budget-procs 1 -want "$DATA/other.txt"
expect_rc "-want with a truncated walk: exit 3" 3
need_re "-want unknown: says the walk stopped at a budget" "$TMP/want_unknown.out" '^  verdict[[:space:]]+unknown — the walk stopped at a budget, so the set of holders is a lower bound$'
need_re "-want unknown: the incomplete section names the budget" "$TMP/want_unknown.out" '^  stopped at the 1-entry process budget; the totals are a lower bound$'
reject_re "-want unknown: must not render as fits" "$TMP/want_unknown.out" 'verdict[[:space:]]+fits'

# An unreadable limit is unknown too, not blocked and not fits.
run_case "$TMP/want_limit.out" "$TMP/want_limit.err" -uid "$NOW" -proc "$PROC" -sys "$SYS_MISSING" -want "$DATA/other.txt"
expect_rc "-want with an unreadable limit: exit 3" 3
need_re "-want with an unreadable limit: verdict is unknown, not fits" "$TMP/want_limit.out" '^  verdict[[:space:]]+unknown — not every limit this answer depends on could be read$'
reject_re "-want with an unreadable limit: must not say fits" "$TMP/want_limit.out" 'verdict[[:space:]]+fits'

# ---------- 8. -probe: one real call, and the refusals of misuse ----------

run_case "$TMP/probe.out" "$TMP/probe.err" -probe -want "$DATA/other.txt" -uid "$NOW" "${FIX[@]}"
expect_rc "-probe on a fitting path: exit 0" 0
need_re "-probe: names the uid it ran as" "$TMP/probe.out" "^  as uid[[:space:]]+$NOW \\(this process\\)\$"
need_re "-probe: prints the call it made" "$TMP/probe.out" '^  call[[:space:]]+inotify_init1 \+ inotify_add_watch\(IN_ALL_EVENTS\) \+ inotify_rm_watch \+ close$'
need_re "-probe: a real file gives granted" "$TMP/probe.out" '^  result[[:space:]]+granted$'
need_re "-probe: says the trial is not in the ledger" "$TMP/probe.out" '^  ledger[[:space:]]+unchanged: the trial ran after the scan'
need_re "-probe: the verdict remains fits" "$TMP/probe.out" '^  verdict[[:space:]]+fits — '

# The ledger section must be byte-identical with and without the trial.
sed -n '/^subject uid/,/^want$/p' "$TMP/want_fits.out" | sed '$d' >"$TMP/ledger_plain.txt"
sed -n '/^subject uid/,/^want$/p' "$TMP/probe.out" | sed '$d' >"$TMP/ledger_probe.txt"
if ! cmp -s "$TMP/ledger_plain.txt" "$TMP/ledger_probe.txt"; then
	fail "-probe changed the ledger section; the trial must not be part of the account"
fi
ok "-probe leaves the ledger section byte-identical"

# A grant can never turn blocked into fits.
run_case "$TMP/probe_blocked.out" "$TMP/probe_blocked.err" -probe -want "$DATA/watched.txt" -uid "$NOW" "${FIX[@]}"
expect_rc "-probe on a watched path: exit 1 (blocked stays blocked)" 1
need_re "-probe on a watched path: verdict stays blocked" "$TMP/probe_blocked.out" '^  verdict[[:space:]]+blocked — '
need_re "-probe on a watched path: the real call was still granted" "$TMP/probe_blocked.out" '^  result[[:space:]]+granted$'
reject_re "-probe on a watched path: a grant must not render the verdict as fits" "$TMP/probe_blocked.out" 'verdict[[:space:]]+fits'

# Misuse is refused before any table is read.
run_case "$TMP/probe_multi.out" "$TMP/probe_multi.err" -probe -want "$DATA/other.txt" -uids "$NOW,$OTHER" "${FIX[@]}"
expect_rc "-probe with two uids: exit 2" 2
if [ -s "$TMP/probe_multi.out" ]; then
	dump "$TMP/probe_multi.out"
	fail "-probe with two uids wrote to stdout"
fi
ok "-probe with two uids leaves stdout empty"
need_f "-probe with two uids: names the reason" "$TMP/probe_multi.err" "can only answer for one uid"

run_case "$TMP/probe_other.out" "$TMP/probe_other.err" -probe -want "$DATA/other.txt" -uid "$OTHER" "${FIX[@]}"
expect_rc "-probe for another uid: exit 2" 2
if [ -s "$TMP/probe_other.out" ]; then
	dump "$TMP/probe_other.out"
	fail "-probe for another uid wrote to stdout"
fi
ok "-probe for another uid leaves stdout empty"
need_f "-probe for another uid: refuses to relabel root's trial" "$TMP/probe_other.err" "cannot answer for uid $OTHER"

run_case "$TMP/probe_nowant.out" "$TMP/probe_nowant.err" -probe -uid "$NOW" "${FIX[@]}"
expect_rc "-probe without -want: exit 2" 2
if [ -s "$TMP/probe_nowant.out" ]; then
	dump "$TMP/probe_nowant.out"
	fail "-probe without -want wrote to stdout"
fi
ok "-probe without -want leaves stdout empty"
need_f "-probe without -want: names the missing flag" "$TMP/probe_nowant.err" "-probe needs -want"

# ---------- 9. -paths and -by-path ----------

run_case "$TMP/paths.out" "$TMP/paths.err" -uid "$NOW" "${FIX[@]}" -paths -paths-root "$DATA"
expect_rc "-paths against a scoped root: exit 0" 0
need_re "-paths: prints the searched surface" "$TMP/paths.out" '^paths$'
need_f "-paths: names the root that was searched" "$TMP/paths.out" "searched  $DATA"
need_re "-paths: counts the entries the walk read" "$TMP/paths.out" '^  entries[[:space:]]+3 read \(budget 200000\)$'
need_re "-paths: found one direct name for the watched inode" "$TMP/paths.out" "^  [0-9]+:[0-9]+ ino $WATCHED_INO[[:space:]]+1 name\\(s\\)\$"
need_re "-paths: the name is the watched path, direct" "$TMP/paths.out" "^    .*/watched\\.txt[[:space:]]+direct\$"
reject_re "-paths: no symlink name was invented" "$TMP/paths.out" 'symlink'
reject_re "-paths: found names does not say incomplete" "$TMP/paths.out" '^incomplete$'

run_case "$TMP/paths_budget.out" "$TMP/paths_budget.err" -uid "$NOW" "${FIX[@]}" -paths -paths-root "$DATA" -paths-budget 1
expect_rc "-paths with a 1-entry budget: exit 3" 3
need_re "-paths with a budget: says the search stopped at the budget" "$TMP/paths_budget.out" '^  paths: stopped at the 1-entry budget; the name lists are a lower bound$'
need_re "-paths with a budget: names the answer as stopped at the budget" "$TMP/paths_budget.out" '^    no name in the first 1 entries: the search stopped at its budget'
reject_re "-paths with a budget: a truncated search must not claim a direct name" "$TMP/paths_budget.out" 'direct$'

run_case "$TMP/bypath.out" "$TMP/bypath.err" -uid "$NOW" "${FIX[@]}" -paths -paths-root "$DATA" -by-path
expect_rc "-paths -by-path: exit 0" 0
need_re "-by-path: prints the grouping section" "$TMP/bypath.out" '^by path$'
need_re "-by-path: three rows, three instances, two processes" "$TMP/bypath.out" "^  [0-9]+:[0-9]+ ino $WATCHED_INO[[:space:]]+watches 3, instances 3, processes 2\$"
need_re "-by-path: the group names the path and its evidence" "$TMP/bypath.out" '^    name[[:space:]]+.*/watched\.txt \(direct\)$'
need_re "-by-path: lists pid 100 fd 4" "$TMP/bypath.out" '^    100[[:space:]]+4[[:space:]]+1[[:space:]]+holder$'
need_re "-by-path: lists pid 100 fd 5 as a second instance" "$TMP/bypath.out" '^    100[[:space:]]+5[[:space:]]+1[[:space:]]+holder$'
need_re "-by-path: lists pid 101 fd 4" "$TMP/bypath.out" '^    101[[:space:]]+4[[:space:]]+1[[:space:]]+repeat$'

# The display filter may not shrink a group either.
run_case "$TMP/bypath_filtered.out" "$TMP/bypath_filtered.err" -uid "$NOW" "${FIX[@]}" -paths -paths-root "$DATA" -by-path -min-watches 5
expect_rc "-by-path with -min-watches 5: exit 0" 0
need_re "-by-path with -min-watches 5: counts still cover the whole scan" "$TMP/bypath_filtered.out" "^  [0-9]+:[0-9]+ ino $WATCHED_INO[[:space:]]+watches 3, instances 3, processes 2\$"
need_re "-by-path with -min-watches 5: filtered ledger rows are disclosed" "$TMP/bypath_filtered.out" '^2 holder\(s\) with fewer than 5 watch\(es\) are not listed; the totals above include them$'

run_case "$TMP/bypath_alone.out" "$TMP/bypath_alone.err" -uid "$NOW" "${FIX[@]}" -by-path
expect_rc "-by-path without -paths: exit 2" 2
if [ -s "$TMP/bypath_alone.out" ]; then
	dump "$TMP/bypath_alone.out"
	fail "-by-path without -paths wrote to stdout"
fi
ok "-by-path without -paths leaves stdout empty"
need_f "-by-path without -paths: names the reason" "$TMP/bypath_alone.err" "-paths-all, -paths-root and -by-path only mean something with -paths"

# ---------- 10. usage errors are 2 with empty stdout ----------

run_case "$TMP/usage_both.out" "$TMP/usage_both.err" -uid "$NOW" -uids "$NOW" "${FIX[@]}"
expect_rc "-uid and -uids combined: exit 2" 2
if [ -s "$TMP/usage_both.out" ]; then
	fail "-uid and -uids combined wrote to stdout"
fi
ok "-uid and -uids combined leaves stdout empty"
need_f "-uid and -uids combined: names the conflict" "$TMP/usage_both.err" "-uid and -uids cannot be combined"

run_case "$TMP/usage_uids.out" "$TMP/usage_uids.err" -uids "12,x" "${FIX[@]}"
expect_rc "malformed -uids: exit 2" 2
if [ -s "$TMP/usage_uids.out" ]; then
	fail "malformed -uids wrote to stdout"
fi
ok "malformed -uids leaves stdout empty"
need_re "malformed -uids: says what was wrong" "$TMP/usage_uids.err" '^watchwhy: -uids '

# ---------- 11. write failures exit 3 instead of pretending to finish ----------

if [ ! -w /dev/full ]; then
	fail "/dev/full is not writable on this machine; cannot rehearse write failures"
fi
set +e
"$BIN" -json -uid "$NOW" "${FIX[@]}" >/dev/full 2>"$TMP/full_json.err"
RC=$?
set -e
ERR=$TMP/full_json.err
OUT=/dev/null
expect_rc "-json to /dev/full: exit 3" 3
need_f "-json to /dev/full: names the failed JSON write" "$TMP/full_json.err" "write JSON report"

set +e
"$BIN" -uid "$NOW" "${FIX[@]}" >/dev/full 2>"$TMP/full_text.err"
RC=$?
set -e
ERR=$TMP/full_text.err
OUT=/dev/null
expect_rc "text report to /dev/full: exit 3" 3
need_f "text report to /dev/full: reports the write failure on stderr" "$TMP/full_text.err" "watchwhy: write "

# ---------- 12. -min-watches is a view, not a change to the account ----------

run_case "$TMP/minw.out" "$TMP/minw.err" -uid "$NOW" "${FIX[@]}" -min-watches 2
expect_rc "-min-watches 2: exit 0" 0
need_re "-min-watches 2: the process above the threshold is listed" "$TMP/minw.out" '^  100[[:space:]]+2[[:space:]]+2[[:space:]]+holder$'
reject_re "-min-watches 2: the process below the threshold is hidden" "$TMP/minw.out" '^  101[[:space:]]'
need_re "-min-watches 2: hidden rows are counted" "$TMP/minw.out" '^1 holder\(s\) with fewer than 2 watch\(es\) are not listed; the totals above include them$'
need_re "-min-watches 2: watch total still includes the hidden row" "$TMP/minw.out" '^  watches in use[[:space:]]+3$'
need_re "-min-watches 2: instance total still includes the hidden row" "$TMP/minw.out" '^  instances in use[[:space:]]+3$'
need_re "-min-watches 2: headroom is unchanged" "$TMP/minw.out" '^  watch[[:space:]]+65533 left of 65536$'

printf '\nrehearsal passed: %d checks\n' "$PASS"
