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
- `sdev` — the device the inode lives on, hexadecimal, in the **kernel's**
  32-bit `MKDEV(major, minor)` form (12 major bits, 20 minor bits). Matching a
  watch to a path must compare it against `st_dev` **after** converting, not
  raw: `stat(2)` reports a different, wider encoding. §2.7 is the measurement.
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

### 2.6 A path is two numbers, and only the pair identifies it

`inotify_add_watch` decides "this path is already watched" by comparing the
inode, but an inode number is only unique **inside one filesystem**. The
identity of a file is `st_dev` + `st_ino`, and that is what `-want` compares.

This machine has two tmpfs mounts, `/dev` and `/dev/shm`:

```
$ stat -f -c "%n type=%t" /dev /dev/shm
/dev    type=1021994
/dev/shm type=1021994      ... but st_dev is 146 and 149
```

Same filesystem type, same magic, two independent mounts, and each numbers its
own inodes from its own counter. Comparing the inode alone would therefore
report a watch on another mount as a watch on this path — a false `blocked`,
which costs the user a path that is actually free. The opposite error (missing
a watch) is impossible in that direction: a real watch always matches both
keys. So the failing direction of an inode-only comparison is the expensive
one, and `internal/want` compares both.

`sdev` in fdinfo and `st_dev` in `stat(2)` describe the same device, but in two
different encodings — §2.7 is the measurement, and `procscan.KernelDev` is the
one conversion between them.

### 2.7 `st_dev` and `sdev` are the same device in two encodings

The first CI run of `-want` failed on GitHub's runner, and it was right:

```
verdict  unknown — 3 process(es) of uid 1001 could not be read
  pid 6098 watches 1  instances 1  watchwhy.test      <- the holder is right there
```

The single real watch was in the scan and did not match the path it was made on.
`stat(2)` reports `st_dev` in the wide `gnu_dev` layout (minor above 8 bits
pushed past bit 12, major above 12 bits pushed past bit 32); fdinfo prints the
in-kernel `MKDEV(major, minor)`. For a device with major 0 and minor under 256 —
overlayfs `0:79` and tmpfs `0:149`, which is everything the test container has —
the two numbers are *identical*, so comparing them raw looks correct. On the
runner `/tmp` is on `258:193`:

```
stat    st_dev = 0x102c1
fdinfo  sdev   = 0x102000c1
```

Same device, different numbers, no match. The failing direction is the expensive
one: a watch that exists is reported as absent, so a path somebody is watching
looks free. `procscan.KernelDev` converts once, in `Stat`, and every comparison
downstream uses the kernel's encoding. The pure test pins `0x102c1 →
0x102000c1`, because on this machine nothing else can.

This also retires an earlier belief of this project ("`sdev` and `st_dev` are the
same 32-bit number"): true for the filesystems in the container, false in
general. A fact that holds only on the machine it was measured on is the kind of
fact that has to be written down with its domain.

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

### 3.8 `-want`: three answers, and "no hit" is not "fits"

A path question has exactly three answers, and the exit codes are the same
words as everywhere else in the tool: **0** it fits, **1** it does not, **3** we
do not know.

`blocked` is exit **1**, not 2. Two would have been the obvious choice — "the
question has a definite answer" — but 2 already means "the command was wrong",
and a script cannot act on a number that means both "pick another path" and
"fix your flags". The cost of the extra code is one row in the exit table; the
cost of the ambiguity is a build script that treats a mistyped flag as a busy
inode and waits.

Three situations produce `blocked`, and they are not merged into one sentence
because only one of them can be fixed by choosing a different path:

| reason | what the reader should do |
|---|---|
| `already-watched` | the inode is under a watch already; name the pid and the descriptor |
| `no-watch-room` | the limit is spent; the path is free, the budget is not |
| `no-instance-room` | the UID holds no instance and cannot open one, so there is nothing to attach a watch to |

Three situations produce `unknown`, and they are not merged either:

| reason | what is missing |
|---|---|
| `gaps-in-walk` | a process of the UID could not be read, and it is the candidate holder |
| `walk-stopped` | a budget ended the walk, so the holder set is a lower bound |
| `limits-unreadable` | part of the budget the answer is a claim about |

Two orderings carry the meaning:

1. **A hit outranks a gap.** A hit is a measurement; a gap is a missing
   measurement. The gap can hide *another* holder, it cannot unsee this one, so
   `blocked` survives an incomplete walk — and the report still prints the
   `incomplete` section underneath it. Exit 1 with a caveat is the honest
   rendering; suppressing either half would be a cleaner-looking lie.
2. **A gap outranks the fit.** With a process unread, "nobody watches this
   inode" is unsayable, so the answer is `unknown`.

`fits` is the only state that may be printed with exit 0, and it is only
reachable when every limit was read and the walk was complete. That invariant is
tested directly rather than left to the reader of the code.

**A watch lives in an instance.** Instances belong to one process, so watch
headroom alone does not make a path watchable: if the UID holds no instance and
the instance limit is full, no process of that UID can add the watch, whatever
the watch limit says. With an instance already held, the same numbers are a
fit — for somebody — and that difference is a caveat line, not a verdict change.

**`-min-watches` is a view.** It filters the detail table and nothing else. A
filter that reached the verdict could hide the very holder that makes the answer
`blocked`, which is the one direction a filter must never be able to push.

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
  `Stat` does the same, so `-want` cannot compare a zero target against an empty
  table and call it a fit.
- **Promise that a watch would succeed.** `fits` is a statement about the budget
  and about the watches that exist *now*. It is not a trial `add_watch`: between
  the answer and the call, another process can take the last slot — and only a
  real `inotify_add_watch` would know. That is `-probe`, and it is not built yet.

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
- `-want` is verified against a real watch held by a real child process: the
  helper opens an inotify instance, adds a watch on a directory it was given, and
  the report must name that PID. Every fixture that claims a watch on a path
  takes the device and inode from `stat(2)` of a file that exists — a hand-written
  device number would make the fixture agree with a bug in the comparison.
- The reverse assertions for `-want` are the ones that matter: the same inode on
  another device is not a hit; a hit plus a gap is still `blocked`; a gap without
  a hit is never `fits`; `-min-watches` cannot hide the holder that makes the
  answer blocked; a path that does not exist and a path with a non-directory
  parent produce two different sentences.
