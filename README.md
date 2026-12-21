# watchwhy

> Explain why an inotify watch does not fit: which limit, whose UID, and who is already holding them.

`inotify_add_watch` fails with `ENOSPC`. So does `inotify_init`. The advice you will
find is `sysctl fs.inotify.max_user_watches=524288` — and on a container host that
is often the wrong file, or the right file for the wrong UID, or the right file for
the right UID while one build tool is holding a hundred thousand watches of its own.

`watchwhy` answers the question the errno did not:

```
$ watchwhy
inotify limits        /proc/sys/fs/inotify
  max_user_watches    1048576
  max_user_instances  8192
  max_queued_events   16384

environment
  mount namespace    same as pid 1 (inode 4026532221)
  limit writability  read-only — this tool will not change it either, and it cannot be changed here
  user namespace     trivial (0 0 4294967295) — this uid shares the host's budget across containers

subject uid         0
  instances in use  2
  watches in use    3

headroom
  instance  8190 left of 8192
  watch     1048573 left of 1048576

  pid  watches  instances  command
  871  3        2          holder

3 other process(es) of this uid hold no inotify descriptor
```

## What it tells you

- **Which limit** is in play. There are three, and they are not interchangeable:
  `max_user_watches` fails `add_watch` with `ENOSPC`, `max_user_instances` fails
  `inotify_init` with `EMFILE`, and `max_queued_events` fails nothing at all — it
  drops events and leaves one `IN_Q_OVERFLOW` behind.
- **Whose limit it is.** The budget belongs to a UID, not to a process. With the
  trivial `0 0 4294967295` user-namespace mapping every process of that UID on
  the machine — including ones in other containers, including ones a `sudo`
  started — draws from the same two counters. Inside a non-trivial user
  namespace the account is scoped to that namespace instead, and the
  `environment` section says so.
- **What surroundings the numbers were measured in.** The `environment` section
  has three lines and each is three-valued:
  - `mount namespace`: `same as pid 1` / `different from pid 1` / `unknown`
    (compared by inode, never the link text). It never claims to be the host's
    *initial* mount namespace: inside a container pid 1 is the container's init.
  - `limit writability`: `writable` / `read-only` / `unknown`. The probe opens
    the watch-limit file for writing once and closes it without writing a byte;
    a read-only file is reported as read-only, with no suggestion to raise it.
  - `user namespace`: `trivial` (`0 0 4294967295`) / `non-trivial` (a remapped
    uid) / `unknown`. Only the trivial mapping says the UID shares the host's
    budget across containers; a non-trivial mapping retracts that claim.
  An unreadable file is printed as `unknown (<path>: <reason>)` — never as
  `same`, `writable`, or a shared host budget.
- **Who is holding them.** One line per process that actually holds a descriptor,
  with its watch count and instance count, read from `/proc/<pid>/fdinfo/<fd>`.
  Processes that hold nothing are counted but not listed.
- **Whose budget a setuid watcher spends.** The kernel charges inotify to the
  *real* UID, so a `sudo`-started watcher is billed to your account, not to root's.
  When a process's effective UID differs, the report says so on one line.
- **How much is left**, or that it is unknown — never a guessed zero.
- **Whether one particular path fits**, with `-want <path>`: already watched
  (and by which process and descriptor), no room left in the limit, or unknown.
- **Whether that is still true right now**, with `-probe`: one real
  `inotify_add_watch`, removed again, so the answer is a call and not a
  subtraction — and what it cannot tell you is printed next to it.

One more flag answers a different question about the same budget:

```
$ watchwhy -want /etc/passwd; echo $?
...
want
  path          /etc/passwd
  device/inode  0:79 / 405020
  verdict       blocked — 1 watch(es) of uid 0 already point at this inode

  pid  fd  wd  mask   command
  146  4   3   0xfff  holder
1
```

Three answers, never four: `fits` (exit 0), `blocked` (exit 1), `unknown`
(exit 3). `blocked` has three causes and they are worded differently — somebody
watches this inode, the watch limit is spent, or the UID holds no instance and
cannot open one. `unknown` means part of the walk or part of the limits was
missing, and it is never rendered as a fit.

`-probe` replaces one of those guesses with a call: it opens its own instance,
attaches one watch, removes it, and closes the instance.

```
$ watchwhy -probe -want /etc/hostname
...
probe
  as uid   0 (this process)
  call     inotify_init1 + inotify_add_watch(IN_ALL_EVENTS) + inotify_rm_watch + close
  result   granted
  meaning  a watch was attached to this path and released again, so this process could add one at this moment
  ledger   unchanged: the trial ran after the scan, so its own descriptor is not part of the numbers above
```

Three outcomes, not two — `granted`, `refused` (with the errno and the call that
produced it), or `no evidence`, meaning no instance could be opened and nothing
was learned. Only `ENOSPC` from `add_watch` is allowed to turn a `fits` into
`blocked`. A permission error is a refusal of the *call*, not of the budget, and
reporting it as "the limit is spent" would send you to change a sysctl that is
not the problem.

A grant never turns `blocked` into `fits`: a brand new instance can watch an inode
somebody else is already holding — the kernel hands back the same watch
descriptor — so a grant says nothing about who holds the path. When the kernel
grants a watch the ledger said could not fit, both statements are printed, and the
note says why: room was released between the scan and the trial.

`-probe` runs under your own credentials, so it refuses (exit 2) to answer for a
different `-uid`. Measuring root's ability and labelling it `1000`'s is the exact
mistake this tool exists to prevent.

`-paths` answers the other direction: the kernel gives each watch a device and an
inode, never a path, so the names have to be searched for.

```
$ watchwhy -uid 0 -paths
...
paths
  searched  /etc/hostname /etc/hosts /etc/resolv.conf
  entries   2 read (budget 200000)

  8:64 ino 552438  1 name(s)
    /etc/hosts     direct

  8:64 ino 552444  1 name(s)
    /etc/hostname  direct
```

The search is scoped by the mount table: a name for an inode on device `8:64`
cannot live on another filesystem, so only the mounts of that device are walked —
two files, two entries read, instead of a whole tree. The roots are always printed,
because every "not found" below them is a claim about exactly those paths.

`direct` is a directory entry that **is** the inode (several of them is a hard
link); `via symlink` is a name that **leads to** it, since `inotify_add_watch`
follows links. Deleting the alias leaves the watch alone; deleting the direct name
leaves the watch on an unlinked inode.

`-by-path` (with `-paths`) transposes the watch table: one group per watched
inode, with how many watch rows, how many descriptors and how many processes point
at it, the name and its evidence, and every holder's `pid fd wd command`.

```
$ watchwhy -uid 0 -paths -by-path
...
by path
  0:79 ino 560558  watches 3, instances 3, processes 2
    name           /tmp/evdir/target.txt (direct)
    pid            fd  wd  command
    293            4   1   repeat
    293            5   1   repeat
    294            4   1   repeat
```

Three rows, three instances, two processes: one process watching the same inode
through two instances counts twice as a watch row and twice as a descriptor, not
once. Inode numbers are unique only per filesystem, so the group key is device
**and** inode; two devices with the same inode number stay two groups. Groups are
built from the whole scan — `-min-watches` still filters only the ledger table
above — and a group with no name prints its reason (`not-found`, `budget-reached`,
`look-denied`) rather than an empty line. A complete scan with no watches is
printed as `zero watches`; an incomplete scan says the groups are a lower bound.

## Several UIDs at once

`-uids 1000,0,1000` asks the same question about several accounts in one run.
The list is comma-separated decimal UIDs; it is deduplicated and answered in
ascending order, so the same set typed another way is the same report byte for
byte. A list that collapses to one UID is exactly the single-UID report — same
bytes, same exit code, no heading. Every UID is measured before anything is
written: a table that cannot be read for the second UID leaves stdout empty and
exits 3 rather than printing half a batch.

```
$ watchwhy -uids 1000,0
===== uid 0 =====
…report for uid 0, byte-for-byte what -uid 0 prints…

===== uid 1000 =====
…report for uid 1000…
```

With `-json` a batch prints **NDJSON**: one complete JSON document per line in
the same field shape as a single `-json` run, each line carrying its own
`schema_version`, `uid` and every top-level key. There is no enclosing array,
so a consumer can parse any line on its own. The write is checked per line: a
stream that fails after line 1 exits 3, not 0.

Every other option answers per UID — `-want`, `-paths`, `-by-path` and
`-min-watches` are computed against that UID's own ledger, and a gap in one
UID's scan never appears in another's section. The exit code is the most severe
per-UID code: `3` (incomplete) outranks `1` (blocked), which outranks `0`
(whole), so one UID's good news cannot hide another's bad news. `-probe` is
refused when `-uids` names more than one UID (exit 2, empty stdout): one trial
runs under this process's credentials and can only answer for one account.
`-uid` and `-uids` cannot be combined.

## Machine-readable output

`-json` prints the same report as one JSON object on stdout (with `-uids`
naming several UIDs: one complete object per line, NDJSON) and changes nothing
else — not the scan, not the measurements, and not the exit code (a blocked
`-want` still exits 1, a partial report still exits 3, and a usage error still
exits 2 with empty stdout). The rule it keeps as strictly as the text table:
`null` means not measured (or not asked), while `0` and `[]` mean measured and
empty. An unreadable limit is `{"value": null, "error": "..."}`; a limit read as
zero is `{"value": 0, "error": null}`. Sections that were not requested (`want`,
`paths`, `by_path`) are explicit `null` rather than fabricated zeroes.

```json
{
  "schema_version": 1,
  "uid": 0,
  "limits": {
    "dir": "/proc/sys/fs/inotify",
    "max_user_watches": { "value": 1048576, "error": null },
    "max_user_instances": { "value": 8192, "error": null },
    "max_queued_events": { "value": 16384, "error": null }
  },
  "headroom": {
    "instances_left": 8192,
    "watches_left": 1048576,
    "scope": "shared by uid, across containers"
  },
  "ledger": {
    "complete": true,
    "processes_read": 2,
    "instances_in_use": 0,
    "watches_in_use": 0,
    "holders": [],
    "holders_hidden": 0,
    "other_processes": 2,
    "gaps": [],
    "truncations": [],
    "identity": []
  },
  "want": null,
  "paths": null,
  "by_path": null
}
```

`-min-watches` stays a view in JSON too: `ledger.instances_in_use` and
`ledger.watches_in_use` are whole-scan totals, `ledger.holders` is the filtered
list the text table shows, and `ledger.holders_hidden` says how many rows were
left out. `by_path` is built from the whole scan and is never filtered. Array
order is deterministic, so two runs over the same measurement are byte-identical,
and a failed JSON write exits 3 rather than 0. The complete field table (with
null semantics) lives in [`docs/json-schema.md`](docs/json-schema.md) and is
checked against the Go struct by `make docs-check`.

Two flags narrow the detail without changing the account:

| flag | effect |
|---|---|
| `-want <path>` | answer whether this path fits: `fits` (0) / `blocked` (1) / `unknown` (3). Matching is on device **and** inode, because inode numbers repeat across mounts. The detail filter does not reach this answer. |
| `-paths` | resolve every watch to the pathnames of its inode, each labelled `direct` or `via symlink`, and print the surface that was searched. A search that stops at a budget or is refused somewhere exits 3; a finished search that finds no name exits 0, because a watch outlives its name. |
| `-paths-all` | list every name found instead of the first one per inode (hard links). Requires `-paths`. |
| `-paths-budget N`, `-paths-root DIR[,DIR]` | bound the name search by directory entries, or search these roots instead of every mount of the inode's device. Require `-paths`. |
| `-by-path` | with `-paths`: group every watch by watched inode — `watches` (rows), `instances` (distinct `(pid, fd)`), `processes` (distinct pids), the name with its evidence, and each holder's `pid fd wd command`. Groups are built from the whole scan (not from the `-min-watches` view), keep the same exit codes as `-paths`, and say `zero watches` on a complete scan with none. Requires `-paths`. |
| `-probe` | with `-want`: make one real `inotify_add_watch` on the path and remove it again, reporting `granted`, `refused` (with the errno) or no evidence. Runs only as your own UID, never changes the ledger, and a grant can only make the answer more conservative. Refused (exit 2) when `-uids` names more than one UID. |
| `-uids LIST` | answer for several UIDs in one run: comma-separated decimal UIDs, deduplicated, ascending; text prints one titled section per UID and `-json` prints NDJSON (one complete document per line). Per-UID options answer for each UID; the exit code is the most severe per-UID code (3 > 1 > 0). |
| `-min-watches N` | list only processes holding at least N watches; totals, headroom and the "other process(es)" count still cover everyone, and the hidden rows are counted in a line of their own |
| `-json` | print the same measurements as JSON on stdout: one object for one UID, one object per line (NDJSON) for several; exit codes are unchanged; `null` = not measured, `0` and `[]` = measured empty. Field table: [`docs/json-schema.md`](docs/json-schema.md) |
| `-budget-procs N`, `-budget-fds N` | bound the walk (defaults in `-h`); a budget that stops the scan makes every total a **lower bound** and the exit code 3 |


## Exit codes

| code | meaning |
|---|---|
| 0 | the answer is whole: every limit read, every process of the UID read in full, and — with `-want` — the path fits; `-paths` found a name or finished without one |
| 1 | `-want` only: the path does not fit — either a measured holder, a spent limit, or a real `add_watch` refused with `ENOSPC`. This is a definite answer, so it is not 2 |
| 2 | the command itself was wrong |
| 3 | part of the answer is missing (a limit unreadable, a process we could not read, a budget that stopped the scan, a path we could not resolve, or a name search that stopped at its budget or was refused) |

`3` is not a warning about the machine; it is a statement about this report. A
total with gaps is a lower bound, and a lower bound reads as headroom if you print
it without saying so. With `-uids`, each UID earns its own code by the same
rules, and the command exits with the most severe of them (`3` > `1` > `0`).

`1` is deliberately not `2`. If "does not fit" shared a code with "mistyped
flag", a script could not tell "pick another path" from "fix the command".
`blocked` can arrive with an `incomplete` section underneath it when a gap was
found: the hit was measured, and the gap means there may be more holders, so
both sentences are printed rather than one being picked. A `-probe` that was
refused for permission, or that could not run, changes no exit code at all — it
is not part of the answer, and the report says so next to it.

The `environment` section is context, not part of the ledger: an unreadable
environment file is rendered as `unknown` and does not by itself change the exit
code. An unreadable limit file still exits 3 through the ledger's `incomplete`
section — and its writability line also says `unknown`, because that same file
could not be opened.

## Install

```
go install github.com/atop0914/watchwhy/cmd/watchwhy@v1.0.0
```

`@latest` follows the newest tag; `@v1.0.0` pins this release, and the examples
in this README are v1.0.0's output. The binary can say what it is:

```
$ watchwhy version
watchwhy v1.0.0
```

The version comes from the Makefile's linker injection when the release was
built here, and otherwise from the module version the Go toolchain records in
the binary (`go install` never runs this repository's Makefile); both spell one
release the same way, and a build that can say neither reports `watchwhy dev`.
Zero third-party dependencies: the build needs nothing but a Go toolchain.

## What it does not do

- **It does not raise any limit.** No `sysctl` suggestions, no writes. A tool that
  changes the machine while explaining it cannot be trusted about the explanation.
  The writability probe opens the limit file `O_WRONLY` once and closes it without
  writing anything; when the file refuses writes the report says `read-only — this
  tool will not change it either, and it cannot be changed here`.
- **`-paths` does not promise the list is complete.** It searches the mounts of
  the inode's device (or the roots you name) and prints that surface. A hard link
  on a mount it did not walk, a bind mount added after the search, or an inode
  reachable only through a directory it was not allowed to read are all outside
  the claim — and the report says which of those applied rather than rounding the
  list up to "the paths".
- **`-want` does not prove the watch will be accepted.** `fits` is a statement
  about the budget and about the watches that exist now. It does not call
  `inotify_add_watch`; `-probe` does that once and undoes it, but a grant is still
  a statement about one moment and one process — the next caller can lose the
  race, and a grant says nothing about who already holds the inode.
- **It cannot see a process the kernel will not open.** A watcher whose real UID
  differs from its effective one needs `CAP_SYS_PTRACE` to read — root in a default
  container does not have it. That process becomes a gap named by PID, not a zero.
- **It does not explain `IN_Q_OVERFLOW`.** `max_queued_events` is reported because
  it is one of the three limits, but a queue overflow is a different symptom with a
  different cause, and this tool has no measurement for it yet.
- **It says nothing on non-Linux platforms.** There is no inotify there, so there
  is no answer; the command refuses instead of printing zeroes.

## Tests

`make test` runs the unit and real-`/proc` tests with zero skips, and `make
race` runs them under the race detector. `make fuzz` runs every `Fuzz*` target
for `FUZZTIME` (default 20s). The seed corpora under `testdata/fuzz/` are
committed, so `make test` also replays every seed without `-fuzz`. Property
tests cover the device-encoding round trip, mountinfo octal escapes, group
counts and the UID list; [`docs/design.md`](docs/design.md) §2.15 records what
they cover and what they do not claim.

`make bench` runs every `Benchmark*` target (fdinfo parsing, the `/proc` walk,
mountinfo parsing and JSON building) with `BENCHTIME` (default 200ms) and
`-count=1`. Each benchmark asserts its fixture parses to the expected shape
before the timer starts, so a rejected input cannot be timed as a fast path;
benchmarks are a development measurement, not a CI gate, and the numbers are
recorded in [`docs/design.md`](docs/design.md) §2.16.

`bash scripts/readme-rehearsal.sh` runs the commands from this README against a
fixture process table and limit directory (plus one no-argument run against the
real `/proc`, where it accepts the documented whole exit 0 or disclosed
incomplete exit 3 and requires the body to agree with the code) and asserts each
documented exit code, the sentences of the answer, and the lines that must not
appear. It needs bash, python3 (JSON is parsed, not grepped) and a Go toolchain,
uses no network, and is run by CI in the test job.

`sh scripts/release-check.sh` (or `make release-check`) is the release-day
gate, not part of CI: it asserts the worktree is clean, HEAD is an annotated
`v1.0.0` tag, the CHANGELOG's first section is that version, the binary
`make build` produces reports the tag (and an unstamped build does not), the
tag carries `CHANGELOG.md` and `README.md`, and `dev`, `main` and the tag point
at the same commit. It is expected to fail before a tag exists.

## Documentation

- [`docs/design.md`](docs/design.md) — the decisions, the measurements they came
  from, and the boundaries this tool refuses to cross.
- [`docs/json-schema.md`](docs/json-schema.md) — every field of the `-json`
  document, its type and when it is `null`.
