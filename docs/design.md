# watchwhy — design

This file records the decisions and the measurements behind them. Every claim
here was run on this machine; the ones that were not are marked.

## 1. The problem, stated precisely

A process asks to watch a path and the kernel returns `ENOSPC`. The operator's
usual next move is to raise `fs.inotify.max_user_watches` — but the same errno is
produced by two different limits, and the accounting is per UID, so the number
they raise may not be the number that ran out.

The three limits, and what each one actually breaks:

| limit | broken call | errno | symptom |
|---|---|---|---|
| `max_user_watches` | `inotify_add_watch` | `ENOSPC` | "no space left on device" from a watcher |
| `max_user_instances` | `inotify_init` / `inotify_init1` | `EMFILE` | "too many open files" with a low fd count |
| `max_queued_events` | nothing | — | events silently dropped, one `IN_Q_OVERFLOW` delivered |

`watchwhy` reports all three, because a reader looking at the wrong one is exactly
the failure this tool exists to prevent.

## 2. Measurements

Taken in `golang:1.25` on this machine (host kernel shared with the container).

### 2.1 The limits are per UID, shared with the host

`max_user_instances` was 8192. Opening inotify instances as UID 0 inside a
container succeeded **8173** times before failing with `EMFILE` — not 8192,
because host processes running as root already held instances. A container does
not get its own budget; it draws from the same one as everything else of that UID.

This is why `watchwhy` defaults to `-uid $(id -u)` and prints the UID in the
report: "root is out of instances" and "my account is out of instances" are
different sentences, and a container's root is the host's root.

### 2.2 A descriptor's identity comes from `readlink`, not `fdinfo`

An inotify instance that has not been asked to watch anything yet has an fdinfo
file with **no inotify line at all**:

```
--- fd 4 (readlink: anon_inode:inotify) --- 3 inotify lines
--- fd 5 (readlink: anon_inode:inotify) --- 0 inotify lines
```

Byte-for-byte, fd 5's fdinfo is what a plain file's fdinfo looks like. So:

- **`fdinfo` answers "which paths does this instance watch".**
- **`readlink` answers "is this an inotify descriptor at all".**

Counting instances from fdinfo alone would miss every empty instance — and empty
instances consume the limit that runs out first on machines with many small
watchers. In the run above the tool reported `instances in use 2, watches in use 3`
for a process whose fdinfo contained only three lines in total.

### 2.3 What fdinfo gives per watch

```
inotify wd:1 ino:87460 sdev:4f mask:fff ignored_mask:0 fhandle-bytes:8 ...
```

- `wd` — the watch descriptor the program knows.
- `ino` — the watched inode, hexadecimal.
- `sdev` — the device the inode lives on, hexadecimal, in the same 32-bit form
  `stat(2)` returns in `st_dev`. Matching a watch to a path must compare `sdev`
  against `Stat_t.Dev`, not against a decoded major:minor.
- `mask` / `ignored_mask` — the event mask, and the part the program has already
  removed.

### 2.4 Same UID is not the same permission

The first CI run of this project failed on its own output, and the output was
right. As a non-root user on GitHub's runner (UID 1001), `open
/proc/<pid>/fdinfo` was **denied for three processes of that same UID**:

```
incomplete
  pid 1226 unreadable -> cannot read /proc/1226/fdinfo: permission denied
```

`/proc/<pid>/fdinfo` is gated by `PTRACE_MODE_READ`, which a same-UID reader does
not automatically pass: a program that dropped dumpability, or one in a different
user namespace, is unreadable even to its own account. So "I am the same user" is
not a permission argument — and the tool must not print a total as if it were.

### 2.5 Root is not a permission either

A process whose real UID differs from its effective one — the shape a setuid
watcher has — is charged to the **real** UID. Reading its `fdinfo` is a separate
question, and inside a default container the answer is no. Same fixture, same
reader (root), one flag apart:

```
$ docker run --cap-add=SYS_PTRACE ...   instances in use 2, watches in use 3
$ docker run ...                        pid 859 unreadable -> permission denied
```

`PTRACE_MODE_READ` compares credentials with the target's **real** UID, so root
reading a process whose real UID is 1000 matches nothing. The way in is
`CAP_SYS_PTRACE`, which the default Docker capability set does not include;
`PR_SET_DUMPABLE` does not substitute for it — dumpability is a second gate, not a
replacement. (The fixture sets dumpable back to 1 after `setresuid`, which is what
a real setuid program usually does; it still needed the capability.)

Two consequences. The identity note of §3.3 can only be printed for a process we
could read — an unreadable setuid watcher becomes a gap, and a gap still names the
PID and its reason. And "I am root" is not an argument that a scan is complete.

## 3. Decisions

### 3.1 Unknown is not zero, and neither is a guess

A limit we cannot read is rendered as `unknown (<path>: <reason>)`, never as `0`
and never as a default. Zero is a headroom, and a plausible headroom is the single
number nobody re-checks.

An unreadable limit does not hide the others: each of the three is independent.

### 3.2 A half-read watch line makes the read fail

`fdinfo` parsing returns an error when an inotify line is missing a required field
or has a non-hexadecimal value. The alternative — skip the line, keep the rest —
understates what a process holds, and understating usage is the direction that
makes a tool over-report headroom. The caller turns the error into a gap, which
makes the report incomplete, which makes the exit code 3.

### 3.3 Processes that cost nothing are counted, not listed

The table lists processes that hold at least one descriptor, including descriptors
with zero watches (they spend the instance limit). The remaining processes of the
UID are summarised in one line: `/` a reader who counts rows would otherwise think
the table is the whole account.

`-min-watches N` filters **the table only**. Totals, headroom and the count of
processes holding nothing come from the unfiltered list, and every row the filter
hides is named:

```
1 holder(s) with fewer than 4 watch(es) are not listed; the totals above include them
```

A filter that reached the totals would turn the account into an opinion about which
rows are interesting, and the dangerous direction is the empty table: with holders
present, "no process of this UID holds an instance" must not be printed no matter
what the view shows.

A process whose effective UID differs from its real one gets one line of its own:

```
identity
  pid 859  runs as uid 0 (effective), charged to uid 1000 (real)
```

The note appears only when the two UIDs differ — on every row it would be noise
nobody reads, and it would make the setuid case harder to spot.

### 3.4 Unreadable is a gap; vanished is not

`/proc` changes while it is being read. Two cases that look alike are not:

- A process whose directory exists but whose `status` cannot be read → **gap**.
  We do not know its UID, so it might be ours, and leaving it out lowers the total.
- A process that disappeared between `readdir` and `read` (`ENOENT`) → **not a
  gap**. Counting it would make every scan on a busy machine incomplete, and an
  always-incomplete report is the same as no report.

### 3.5 Budgets, and saying so when they bite

Two budgets: process entries examined, and descriptors examined per process. Both
are flags (`-budget-procs`, `-budget-fds`) whose defaults are printed by `-h`; a
budget of zero is a usage error, because a scan that reads nothing would answer
"nothing is held".

A budget that bites records a **truncation**, not a gap. That difference is the
sentence: a gap says something refused us, a truncation says we stopped and the
number is a lower bound. Merging them let the report blame permission for a limit
it set itself — "pid 859 unreadable" for a process it never tried to read. Either
one makes the report incomplete and the exit code 3; there is no path through this
program where a partial scan exits 0.

The two counters that survive truncation are still printed, because they are true
as far as they go — but only with the sentence that makes them a lower bound.

### 3.6 The rendering layer reports its own write failures

Every write goes through one `printer` that remembers the first error, and the
`tabwriter` flush is checked. `watchwhy | head -1` must not print a truncated
table and exit 0: CI would take half a table for the whole answer.

### 3.7 A sentence may not outrun the evidence

"No process of this UID holds an inotify descriptor" is only sayable when every
process was read. With gaps the report says "none of the N processes we could
read holds one; M could not be read", and the gaps are listed by PID and reason.
The unreadable process is precisely the candidate holder, so the confident
sentence is the one that lies.

## 4. What this tool refuses to do

- **Raise limits.** No sysctl advice, no writes to `/proc/sys`. The tool explains;
  changing the machine is a separate decision with separate consequences.
- **Resolve inodes to paths (yet).** It needs a budgeted walk and an explicit
  "unresolved" tier. Until that exists, printing a guessed path would be worse
  than printing the inode the kernel gave us.
- **Interpret `IN_Q_OVERFLOW`.** Reported as a limit; not explained as a cause.
  A queue overflow means the reader was too slow, which is a different question.
- **Answer on non-Linux.** `procscan` compiles everywhere (it is only file reads),
  so the refusal is explicit: on other platforms `Scan` returns `ErrUnsupported`
  instead of an empty result that would read as "nothing is watching anything".

## 5. Verification

- Real side effects, not mocks: a helper process opens real inotify descriptors,
  adds real watches on real files, and the test asserts the scan finds that PID,
  the right count, and the actual inodes of those files. A second descriptor is
  opened and left empty to prove empty instances are counted.
- Reverse assertions: another UID's scan must not contain that PID; a `setuid`
  process must be charged to its real UID and absent from root's budget; a process
  whose two UIDs are equal must not get the setuid note; a display filter must
  leave the totals and the "other process(es)" count unchanged, and must not turn
  an empty table into "no process holds an instance"; a complete scan must never
  call itself a lower bound.
- The setuid attribution was also run for real (§2.5), with a helper that calls
  `setresuid(1000, 0, 0)`: the report said `2 instances, 3 watches` with a note
  charged to uid 1000, while `-min-watches 4` hid the row and left `2` and `3` in
  place. Both budgets were made to bite on the real table (`-budget-procs 1` →
  `stopped at the 1-entry process budget`, exit 3).
- `fdinfo` fixtures are byte-for-byte captures from a 6.x kernel.
- The `SKIP` count is gated at 0 in CI: a test that skips did not ask its question.
