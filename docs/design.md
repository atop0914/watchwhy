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
not get its own budget; it draws from the same one as everything else of that UID
— as long as `uid_map` is the host's trivial full-range mapping, which is what
this container has (§2.11). A non-trivial user namespace has its own account and
the environment section retracts this claim there.

This is why `watchwhy` defaults to `-uid $(id -u)` and prints the UID in the
report: "root is out of instances" and "my account is out of instances" are
different sentences, and a container's root is the host's root while the mapping
is trivial.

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

### 2.8 A name for an inode can only exist on that inode's own filesystem

inotify records `sdev` and `ino` per watch and nothing else. There is no "which
path" field anywhere in the interface, because a watch outlives its name: the
directory entry can be deleted while the watch stays valid. So `-paths` has to
search, and the only question worth answering before searching is *where*.

A directory entry lives in exactly one filesystem, so a name for an inode whose
`sdev` is `8:64` cannot be under a mount of any other device — walking those is
pure cost. Measured in the container, with a real helper process watching two
real files:

```
$ watchwhy -uid 0 -paths
paths
  searched  /etc/hostname /etc/hosts /etc/resolv.conf
  entries   2 read (budget 200000)

  8:64 ino 552438  1 name(s)
    /etc/hosts     direct

  8:64 ino 552444  1 name(s)
    /etc/hostname  direct
```

Two watched files, two directory entries read. The watched inodes sit on device
`8:64` — the host's disk, bind-mounted into the container as three single-file
mounts — and not on the container's overlay (`0:79`). A search rooted at `/`
would have walked the entire overlay, for two names it could not possibly have
contained. That measurement is why the search is mount-scoped rather than
`chdir("/")`-scoped.

The mount table is read by position: after the mount ID, parent ID, major:minor
and the root inside the filesystem comes the mount point as field five, followed
by optional tags and a `-` separator. Space, tab, newline and backslash in that
field are escaped as octal (`/media/My\040Disk`), so reading it raw would stat a
path that does not exist and drop the mount — the same class of error as reading
the table by searching for a marker.

Two consequences of the scoping, both printed rather than hidden:

1. **The roots are named in the report.** "Not found" is a claim about exactly
   those paths; a report that does not name its surface cannot be argued with.
2. **A mount point that cannot be `stat`ed is a blind spot, not a dropped row.**
   A mount we could not identify is a mount we might not search, and a silently
   shortened root list turns into "this inode has no name" for every inode on it.

The budget counts directory entries read, not seconds. A wall-clock budget makes
a report nobody can reproduce and a test nobody can write; an entry budget makes
"stopped after 200000 entries" a statement about the search rather than about the
machine's load.

### 2.9 The same inode can have many names, and the link is not one of them

Measured on one directory: a file `target.txt`, a hard link `linked.txt` to it,
and a symlink `alias.txt` pointing at it.

```
want... -paths-all
  ino <target>  2 name(s)
    .../target.txt  direct
    .../alias.txt   via symlink
  ino <linked>  ... (same inode number as target, not printed separately)
```

The hard link has the *same* inode, so both entries are `direct`: the name is the
object. The symlink has a different inode of its own, and
`inotify_add_watch` follows it, so `alias.txt` is a name that *leads to* the
object and is reported as such. This is not a cosmetic label: deleting the alias
leaves the watch alone, deleting the direct name leaves the watch pointing at an
unlinked inode.

### 2.10 What one real `add_watch` can and cannot prove

The trial is four calls and no read: `inotify_init1(IN_CLOEXEC)`,
`inotify_add_watch(path, IN_ALL_EVENTS)`, `inotify_rm_watch`, `close`. The mask
changes neither the cost nor the permission of the call, so the probe asks for
everything — what the code being debugged would ask for.

Three measurements on this machine, each of which changed the design:

**A second instance watches an inode somebody already watches.**

```
add /tmp/p/data/f        wd=1  ok
add /tmp/p/data/f again  wd=1  ok      <- same watch descriptor
```

This is why a grant may never be read as `fits`. `fits` claims two things — there
is room, and nobody watches this inode — and a grant only shows the first, from
the one angle of a brand new instance. The kernel has no opinion about who else
holds a watch, and hands back the same descriptor for the same pair.

**The refusals are distinguishable.**

```
add /tmp/p/nope       ENOENT   no such file or directory
add /tmp/p/data/f/x   ENOTDIR  not a directory
```

Two different sentences for the reader: one says the path is gone, the other
says a component is not a directory. Neither is a statement about the budget.

**The instance limit is reachable, and it is not the watch limit.**

```
init1 failed at #8173: too many open files     (max_user_instances = 8192)
```

Half a second to spend a whole UID's instance budget, and the nineteen missing
slots are the host root's processes — the same "containers share the UID's
budget" fact as §2.1, now visible from the other side. `EMFILE` here is the
instance limit; `ENFILE` would be the machine's file table, which is a different
file and a different fix.

**What could not be produced here, and therefore is not claimed:** a real
`ENOSPC` from `add_watch`. `max_user_watches` is 1048576 on this machine;
`/proc/sys/fs/inotify` is a read-only mount in the container; `docker run
--sysctl fs.inotify.max_user_watches=1` is rejected (`sysctl '...' is not
allowed`); and `unshare -U` is blocked by the container's seccomp profile. The
`ENOSPC` branch is therefore covered by classification tests over a fake kernel
that fails on demand, and this document says so instead of implying the refusal
was observed.

### 2.11 What the environment readings say, and where each was observed

The `environment` section reports three facts the ledger's meaning depends on.
Each has three answers, and each had a real "unknown" path too on this machine:

| surroundings | measurement | observed |
|---|---|---|
| mount namespace | `stat(2)` follows `/proc/self/ns/mnt` and `/proc/1/ns/mnt` to the namespace object; compare `st_ino` | default container: both `4026532221` → `same as pid 1` |
| | same run with `--network host` | still both `4026532221` — a different network namespace is not a different mount namespace |
| | same run with `--pid=host` | `stat /proc/1/ns/mnt: permission denied` → `unknown` |
| | `--privileged --pid=host` | self `4026532221`, pid 1 `4026532324` → `different from pid 1` |
| limit writability | `open(O_WRONLY)` on `<sys>/max_user_watches`, close without writing | default container: the limit file refuses writes (`read-only`); `--privileged` container: the open succeeded (`writable`) |
| user namespace | read `/proc/self/uid_map` | `         0          0 4294967295` → `trivial` |

**The link text is not the identity.** `/proc/self/ns/mnt` is a symlink to
`mnt:[4026532221]`. Comparing that printed string would look right and would not
be an inode comparison; `stat(2)` follows it to the namespace object and returns
`st_ino`, which is what the report compares. A zero inode is refused as an error
instead of being compared equal to another zero.

**`--network host` did not change the mount namespace.** It is a common shortcut
to say a container is "on the host"; the mount namespace stayed the same inode,
so the report correctly said `same as pid 1` for that run. Seeing a different
mount namespace needed `--pid=host` *and* `--privileged` to let root stat pid 1's
namespace entry; without the capability the read was `permission denied`, and
the report said `unknown`.

**A non-trivial `uid_map` was not produced here.** `unshare -U` and `unshare -m`
both fail with `Operation not permitted` in this container. The non-trivial
state is covered by fixtures (`0 1000 1`), and this document does not claim it
was observed on a real user namespace; what *was* observed is the trivial
mapping on every real run above.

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

### 3.9 `-paths`: a name is a measurement, and every list says what it is worth

Four outcomes, and the first is not "the list is complete":

| outcome | meaning |
|---|---|
| named | at least one directory entry was seen |
| not-found | the search covered what it was scoped to and finished |
| budget | the search stopped at `-paths-budget` |
| denied | part of the tree could not be read |

The ordering is §3.8's ordering, applied to names instead of watches: a found
name outranks every hole, because truncation and refusal can hide *another*
name but cannot unsee this one. With no name, a budget stop outranks a refusal —
the budget is why the search ended — but the refusal count is still carried
alongside, because "raise the budget" is bad advice for a directory you are not
allowed to read.

Evidence is two-valued, and the difference is the difference between editing the
right name and the wrong one:

| label | what it means |
|---|---|
| `direct` | a directory entry whose own inode is the watched one: this name **is** the object. Several of them is what a hard link is. |
| `via symlink` | a link that resolves to the watched inode: `inotify_add_watch` follows links, so this name **leads to** the object. |

Deleting the alias leaves the watch alone; deleting the direct name leaves the
watch pointing at an unlinked inode. A report that labelled both `direct` would
be right about the inode and wrong about the thing the reader is about to edit.

Three bounds are stated rather than assumed:

1. **The default stops at one name per inode and says so.** The second name of a
   hard link costs the rest of the filesystem, so paying for it is opt-in
   (`-paths-all`), and the note explaining the shortcut is printed next to the
   names it applies to — not under `incomplete`, because nothing is missing from
   the measurement, only from the list.
2. **`not-found` is an answer, not a hole, and the exit code agrees.** Exit 0 when
   the search finished with no name; exit 3 when it stopped at a budget or was
   refused somewhere. A watch outlives its name, so "this inode has no entry any
   more" is a normal state of a working machine, and the sentence says exactly
   that instead of implying a failure.
3. **`-want` and `-paths` are reverse directions of one identity, and they do not
   share a judgment.** `-want` answers "does this path fit"; `-paths` answers
   "which names do these inodes have". When both are asked the report prints both
   sections; `-want`'s definite answer owns the exit code, because a measured hit
   is a measurement about the budget, not about the names.

### 3.10 `-probe`: a measurement may only make the answer more conservative

The ledger is an account of a moment. `-probe` replaces one guess — "the numbers
say there is room" — with one call, and the rule for folding it in is a single
direction:

| trial | may it move the verdict? |
|---|---|
| granted | confirms `fits`; can retire the instance caveat it just falsified; **never** turns `blocked` into `fits` |
| refused with `ENOSPC` | yes: `fits` becomes `blocked`, because the kernel refused the exact call |
| refused with anything else | no: a permission error, a vanished path and a bad path shape are about the call, not about the budget |
| no evidence | no, by definition: an instance we could not open asked nothing |

The first row's prohibition is measured, not stylistic (§2.10): a second instance
gets a watch on an inode somebody else is holding, with the same watch
descriptor. Reading that as `fits` would invert the tool's headline answer — so a
grant under a `blocked` verdict prints a note saying what it cannot answer, and
the verdict does not move.

The second row is the only place a refusal is allowed to overturn an account, and
only because `ENOSPC` has exactly one meaning in this interface. Every other
errno gets a sentence that says so, and the verdict stays the ledger's: a reader
who sees `fits` above "refused (EACCES)" must not conclude that the budget is
spent, because the call never reached the budget.

**When the two measurements disagree, both are printed.** A spent ledger and a
granted trial are two true statements about two moments: watches were released
between the scan and the call. The verdict stays `blocked` (the direction rule),
and a note says the totals above are a snapshot. Preferring either statement
alone would produce a report that is internally consistent and wrong.

**`-probe` refuses to answer for another UID.** The trial runs under this
process's credentials, and inotify is charged to a real UID (§2.1), so
`-uid 1000 -probe` would measure root's ability and label it 1000's. That is the
mistake the whole tool exists to prevent, arriving through a flag; it is a usage
error (exit 2), not a caveat to print. The report also prints the UID the trial
ran as, so the refusal is checkable from the output.

**`-probe` needs `-want`.** A flag that shapes another flag's output and does
nothing alone is a lie about what it does (the same rule as `-paths-all`).

**The trial does not enter the ledger.** It runs after the scan, and its
descriptor is therefore not counted — the printed line says so, because a reader
who wondered whether "instances in use" already includes the probe would be
right to wonder. A test asserts the whole ledger section is byte-identical with
and without `-probe`.

### 3.11 `environment`: three surroundings, three values each, no claim the read cannot support

The section is printed unconditionally right after the limits and has exactly
three lines. All paths derive from `-proc` and `-sys` (`<proc>/self/ns/mnt`,
`<proc>/1/ns/mnt`, `<proc>/self/uid_map`, `<sys>/max_user_watches`), so tests
produce same/different/unknown with fixture files instead of asking the real
`/proc` for a state it may not be in.

| reading | states | rule |
|---|---|---|
| mount namespace | `same as pid 1` / `different from pid 1` / `unknown (<reason>)` | compare stat inodes; any stat error → unknown; never prints "initial" |
| limit writability | `writable` / `read-only` / `unknown (<reason>)` | one `O_WRONLY` open, immediately closed, never written; `EROFS`/`EACCES`/`EPERM` → read-only; missing file or I/O error → unknown |
| user namespace | `trivial` / `non-trivial` / `unknown (<reason>)` | only a single line `0 0 4294967295` is trivial; any other valid mapping is non-trivial; empty, malformed or read error → unknown |

**No "initial namespace" claim.** Inside a container pid 1 is the container's
init, so equality with it proves only equality with that process, not the
host's first mount namespace. The sentence says "same as pid 1" or "different
from pid 1", never "initial".

**Read-only says what the tool will not do, and gives no advice.** The sentence
is `read-only — this tool will not change it either, and it cannot be changed
here`. It is asserted to contain no wording suggesting the value can be raised
or set. When the file is writable the sentence is still `this tool will not
write it`: the probe's open is closed without a write, and a test compares the
file bytes before and after.

**The host-budget claim is conditional on `uid_map`.** `trivial` prints `this
uid shares the host's budget across containers`; `non-trivial` retracts it — the
account is scoped to that namespace, not the host's; `unknown` makes no claim in
either direction. The same rule reaches the `headroom` line for an unreadable
limit: its former "shared by uid, across containers" wording now follows the
same three states (`shared by uid, across containers` / `charged inside this
user namespace` / `shared by uid; whether containers share it is unknown`).

**Unknown is printed, not rounded.** An unreadable environment file is
`unknown (<path>: <reason>)`. A test asserts the output for an unreadable
namespace contains no `same`, and the output for an unreadable `uid_map`
contains neither `shares the host's budget` nor `trivial`.

**Environment is context, not part of the ledger.** Its unknowns do not change
the exit code by themselves. An unreadable *limit* still exits 3 through the
ledger's `incomplete` section; its writability line then says `unknown` too,
because the same file could not be opened.

### 2.12 One inode watched many times: what a group actually counts

Two real processes watched one real file in a container: process A opened two
inotify instances (`fd 4 wd 1`, `fd 5 wd 1`), process B opened one (`fd 4 wd 1`).
All three `add_watch` calls succeeded on the same inode.

- The ledger said `instances in use 3` / `watches in use 3` with rows for both
  pids. The by-path section said
  `0:79 ino 560558  watches 3, instances 3, processes 2` and listed three holder
  rows (`293 4 1`, `293 5 1`, `294 4 1`) with the file named `direct`.
- **Every instance got `wd 1` for its first watch.** A watch descriptor is
  per-instance, not global, so the same `wd` on three rows is normal and must not
  be used to collapse them.
- One instance adding the same inode twice returns the existing `wd` (§2.10), so
  the kernel never prints two rows for the same `(instance, inode)`; three rows
  here really are three instances.
- The two processes both named their descriptor `4` (descriptor numbers are also
  per-process): counting distinct fd numbers would say one instance. The pair
  `(pid, fd)` is the instance identity.
- A fixture with the same inode number on two devices (`dev` and `dev+0x100000`)
  produced two separate one-watch groups; the unmounted device's group printed
  `not-found`, while the real device's group named the file.

### 3.12 `-by-path`: a group is a sum of measured rows, never a count of watchers

`internal/repeat` is a pure package: it takes a scan and the path answers for
that scan and returns groups; it reads no OS state.

| field | rule |
|---|---|
| group key | `(device, inode)`; an inode number alone is not an identity, so same number on two devices is two groups |
| `watches` | number of watch rows on the inode (one holder per row); never "one watcher" |
| `instances` | distinct `(pid, fd)` pairs; two processes may both use fd 4 |
| `processes` | distinct pids |
| holders | ordered by `(pid, fd, wd)`; each row carries `pid fd wd mask command` |
| groups | ordered by `watches desc`, `processes desc`, `device`, `inode` — a total order, so repeated runs diff cleanly |

**The whole scan is used, never the `-min-watches` view.** Filtering the ledger
table to empty must not shrink, hide or deny a group; the ledger's own hidden-row
disclosure stays in place. A complete scan with no watches prints `zero watches`
as the answer. An incomplete scan never prints `zero watches`: with no groups
seen it says no watch was observed and the scan is incomplete, and with groups it
prints a `lower bound` line on the section.

**Names come from the same `-paths` search and keep its evidence.** A found name
is marked `direct` or `via symlink`; an inode with no name prints its reason
verbatim — `not-found` is an answer, `budget-reached` and `look-denied` are not —
and the exit codes stay those of `-paths` plus the scan: 0 for a finished search
with no name, 3 for a budget stop or a refusal, 3 for a truncated scan with the
counts called a lower bound. A name-search budget leaves the watch counts
unchanged; it only replaces the name with the reason.

**`-by-path` without `-paths` is a usage error (exit 2, no stdout).** It shapes
the same search output and has nothing to attach to on its own, the same rule as
`-paths-all` and `-paths-root`. A group built without search answers (possible
only when the library is called directly) prints `not searched` rather than
looking like a nameless inode.

### 2.13 The JSON document keeps the same null-versus-zero line

The built binary was run inside the default container (`watchwhy -json -uid 0`,
exit 0) and its output checked as one JSON object. Limits were `1048576 / 8192 /
16384`, matching the text run of the same container; the ledger was
`instances_in_use 0`, `watches_in_use 0`, `holders: []`, `gaps: []`,
`truncations: []`, `identity: []`; the three unrequested sections were explicit
`null`; `headroom` was `instances_left 8192`, `watches_left 1048576` with the
same scope sentence as the text report; the environment states were `same`,
`read-only`, `trivial` with their inodes and mapping present.

On fixtures the states that cannot be produced on this machine's real `/proc`:

- **Unreadable limit** (instance limit file removed): JSON has
  `"max_user_instances": {"value": null, "error": "<path>: ..."}`, the readable
  sibling still has its number, `headroom.instances_left` is `null`, and the
  exit code is 3.
- **Readable zero limit** (`max_queued_events` = `0`): `"value": 0,
  "error": null` — the number 0, not null. The two encodings never swap.
- **Complete scan with no watches** and `-paths -by-path`: counts are 0,
  `holders`/`gaps`/`truncations`/`identity`/`answers`/`groups` are `[]`, and
  `paths.walk` is `null` (no search ran because there was nothing to resolve).
- **`-min-watches 2` over 3 watches / 3 instances / 2 processes**: totals stay
  3 and 3, `holders` lists only the pid 100 row, `holders_hidden` is 1, and the
  `by_path` group is still `watches 3, instances 3, processes 2`. With
  `-min-watches 4` the list is `[]` and `holders_hidden` is 2 — the group stays.
- **`-want`**: a blocked path carries `reason: "already-watched"`, one hit row
  and numeric limits; a fits verdict has `reason: null` and `hits: []`; with
  `-probe` granted the probe object has `call`/`errno`/`reason` null; an
  unreadable watch limit makes `state: "unknown"`, `reason:
  "limits-unreadable"`, `watch_limit`/`watch_left: null` and lists the limit in
  `unreadable_limits`.

### 3.13 `-json`: one measurement, two encodings

`internal/jsonreport` builds the document from the same `limits.Limits`,
`procscan.Result`, `want.Verdict`, path answers and `repeat.Report` the text
renderer receives. The command computes the holder view once (`allHolders`,
`shown`, `hidden`) and hands the same slices to both encoders, so `-min-watches`
cannot filter one output differently from the other. The package touches no OS.

| shape | rule |
|---|---|
| scalar that can be missing | pointer (`*int`, `*string`, `*uint64`) so `nil` encodes as `null` while a measured zero is a pointer to 0 |
| unreadable limit | `value: null` and non-null `error`; readable limit has a number and `error: null` |
| list field | always initialised non-nil (`make([]T, 0, n)`), because a nil slice encodes as `null` and would erase the difference between "not measured" and "measured empty" |
| unrequested section | pointer field (`want`, `paths`, `by_path`) left nil, encoding as explicit `null`; no `omitempty` anywhere in the report structs |
| `-min-watches` | totals are whole-scan; `holders` is the filtered view and `holders_hidden` discloses the rows left out; `by_path` is never filtered |
| ordering | no maps in the document; every slice is in the order established by the scan, verdict or repeat package, so two runs are byte-identical |
| exit code | `-json` only replaces the render call; the verdict/complete/limit/path exit logic below it is unchanged, and usage errors return before any output is written |
| write failure | `json.Encoder.Encode` returns an error, reported on stderr and turned into exit 3, never 0 |

**The schema document is a gate, not a description.** `docs/json-schema.md` holds
one table between HTML comment markers. `internal/jsonschema` reflects over
`jsonreport.Report` (nested structs, pointers, slices) into JSON paths and
compares the two sets in both directions: a field with no row, a row with no
field, a type mismatch and a nullability mismatch are all errors. The parser
enforces a deliberately narrow syntax — exactly four cells per row, no `|`
inside a cell (a pipe in a code span splits the row and is rejected), lowercase
dotted paths, known type names, `yes`/`no` nullable, non-empty semantics,
markers present, table non-empty. The document is read through
`//go:embed`, and `CheckFS` turns a missing, unreadable or blank file into an
error instead of an empty comparison. `make docs-check` runs the named test and
requires its `--- PASS` line, because a renamed test would make `go test -run`
exit 0 with "no tests to run". The reflection also rejects missing json tags,
`omitempty`, `json:"-"`, duplicate paths and unsupported kinds (maps, pointer
to slice), so a field cannot silently become optional.

### 2.14 A batch is N single-UID measurements printed one after another

The built binary was run inside the `golang:1.25` container against the real
`/proc`, with a real holder process (`real uid 0`, two inotify instances, three
watches) and a second real account (`65534`, holding nothing):

- `watchwhy -json -uids 65534,0` exited 0 and printed 2 lines (1620 bytes).
  Each line was checked by a container-side Go validator of our own
  (`.cache/evidence/ndjsoncheck.go`, not in the repository): every line parses
  as one JSON object with data after it rejected, carries exactly the nine
  top-level keys, `schema_version` 1, no blank lines, a final newline, and the
  `uid` values ascend `0, 65534` even though the list was typed in reverse.
  Line 1 (uid 0) reported `watches_in_use 3`, `instances_in_use 2`, one holder
  and the limits `1048576 / 8192 / 16384`; line 2 (uid 65534) reported zeroes
  and no holder; `limits` were byte-identical across the two lines.
- `watchwhy -uids 65534,0` printed two sections headed `===== uid 0 =====` and
  `===== uid 65534 =====`, with the holder table and `pid` row only in uid 0's
  section and `no process of uid 65534 holds an inotify instance (0 processes
  read)` in the other.
- `watchwhy -want /etc/hostname -uids 0,65534` exited 1: uid 0's verdict was
  `blocked — 1 watch(es) of uid 0 already point at this inode` (the holder's
  watch), uid 65534's was `fits`, and the batch took the worst of 1 and 0.
- `watchwhy -probe -want /etc/hostname -uids 0,65534` exited 2 with 0 bytes on
  stdout and `-probe makes one real inotify_add_watch under this process's own
  credentials (real uid 0), so it can only answer for one uid; ask about one
  uid at a time` on stderr.
- Writing to `/dev/full` made both encodings exit 3: JSON printed
  `write JSON report for uid 0: write /dev/stdout: no space left on device`,
  text printed `write report for uid 0: write /dev/stdout: no space left on
  device`.

Fixture states the real machine cannot produce are pinned by tests on the
`-proc`/`-sys` fixtures: a malformed `fdinfo` on pid 201 (owned by uid 7777)
makes only 7777's ledger incomplete, while 4242's row stays whole and
`blocked`; `-min-watches 2` hides 4242's single-watch holder and keeps 7777's
three-watch holder, with each row's totals unchanged; `-paths -by-path` gives
4242 one answer/group, 7777 three, 8888 zero with `paths.walk: null`; the
same fixture with `-uids 4242,7777` has two NDJSON lines whose `want.hits`
are one (pid 100) and an empty array rather than the other row's hit.

### 3.14 Several UIDs: one measurement per UID, one worst exit code

`-uids` is a loop around the same `measureUID` the single-UID path uses, not a
second counting code path. The rules:

| concern | rule |
|---|---|
| parsing | comma-separated decimal UIDs only; an empty entry, sign, hex prefix, underscore, non-ASCII digit or value above `2^32-1` is a usage error — never skipped, because dropping one item would answer about a different list. Empty/whitespace list is a usage error. `-uid` and `-uids` together are a usage error; so is `-probe` with two or more UIDs. |
| order | deduplicated and sorted ascending before measuring; the same set typed in any order or with repetitions is the same report byte for byte |
| one UID | `-uids 4242` and `-uid 4242` are byte-identical: same text, same indented JSON, no heading |
| measuring | each UID runs the full scan, holder view, `-want` verdict, `-probe` (when allowed), path search and `-by-path` on its own `procscan.Result`; the limit read and the environment read happen once for the run, and the environment only after every scan succeeded |
| failure before output | every UID is measured before anything is written: a scan that fails for any UID prints the diagnostic on stderr and returns 3 with stdout empty — half a batch would read as the whole answer to a pipeline |
| text layout | a section per UID headed `===== uid N =====`, separated by one blank line; the body is exactly what the single-UID run prints for that view |
| JSON layout | NDJSON: one complete document per line via `json.Encoder`, no enclosing array, no indentation; each line carries `schema_version`, `uid` and all nine top-level keys, so it is self-contained |
| per-UID views | `-min-watches`, `-paths`, `-by-path`, `-want` are computed per row from that row's scan and view; nothing is shared except limits and environment |
| exit code | each row gets the single-UID rule (`rowExit`: `-want` owns it; otherwise incomplete limit/scan/path search → 3; whole → 0); the batch returns the most severe (`combineExit`: 3 > 1 > 0). Usage error 2 is decided before measuring. |
| write failure | a failed encode/write on any line or section returns 3 and names the UID on stderr; already-written bytes stay written and the exit code is the only completeness signal |
| `-probe` | a single trial runs under this process's own credentials, so a list cannot be answered by it: two or more UIDs with `-probe` is a usage error (2, empty stdout) with a sentence saying it can only answer for one uid |

Why the worst code and not the first: a batch is a question about several
accounts, and a consumer that sees only the exit code must not be told "whole"
because the last UID happened to be healthy. `3` outranking `1` keeps "part of
the answer is missing" distinct from "the answer is a definite no": a blocked
row and an incomplete row in one batch exit 3, while the blocked row still
prints its blocked verdict.

### 2.15 Fuzzing and property tests: what they cover, and what they do not

Day 10 added no user-visible feature. It turned invariants that hand-written
fixtures only sampled into properties checked over generated input, and
committed the seed corpora so a plain `go test ./...` runs every seed without
`-fuzz`. Measured in `golang:1.25` on 2026-12-19:

| fuzz target | seed corpus (`testdata/fuzz/`) | assertions |
|---|---|---|
| `FuzzParse` (`internal/fdinfo`) | 26 inputs | no panic; an error never returns a partial instance; a successful parse returns exactly one watch per `inotify ` line; `wd`/`sdev` fit their 32-bit fields; `SplitDev(sdev)` re-encodes to the same number |
| `FuzzParseDocument` (`internal/jsonschema`) | 22 inputs | no panic; an error carries no rows; success returns at least one row; path grammar, known type, non-empty trimmed semantics, unique paths, deterministic parse |
| `FuzzParseUIDList` (`cmd/watchwhy`) | 28 inputs | no panic; an error carries no list; success is non-empty, strictly ascending and inside `0..2^32-1`; formatting and reordering the accepted list are idempotent |

Seeds include a real 6.x fdinfo capture, CRLF, NUL and invalid UTF-8 bytes,
truncated lines, missing and duplicate fields, extra cells, missing/reversed or
duplicated schema markers, header-only tables, signs, hex prefixes,
underscores, embedded whitespace, non-ASCII digits and values above `2^32-1`.
`make fuzz` discovers every `Fuzz*` target and runs it with
`-fuzztime=$(FUZZTIME)` (default 20s); all three pass in the container. It is
outside CI for the same reason benchmarks are: a bounded fuzz run is a
development check, not a gate with a stable duration. CI still gets every
committed seed through `go test`.

Property tests cover the pure functions on generated input:

- **`KernelDev`**: for every valid 12:20 `(major, minor)` — 12 edge pairs and
  2000 random pairs — `SplitDev(KernelDev(newEncodeDev(major, minor)))`
  returns the pair, and `KernelDev(newEncodeDev(major, minor)) == mkDev(...)`.
  2000 random 64-bit stat words plus edges (`0`, `0xffffffff`, `1<<32`,
  `1<<44`, `^uint64(0)`) assert the result stays at or below `2^32-1` and
  depends only on the low 32 bits; the fdinfo hex for 258:193 parses back to
  `KernelDev` (the runner case).
- **`unescapeOctal`**: `unescapeOctal(escape(s)) == s` over 1500 random names
  from an alphabet holding space, tab, newline, backslash, octal digits, NUL
  and `0xff`; one pass never grows the string, a literal backslash is not
  decoded twice, and fewer-than-three-digit or out-of-range sequences stay
  literal.
- **`repeat.Build`**: 300 generated scans with inode numbers colliding across
  devices, one inode watched by several processes and by two instances of one
  process, and the same fd number used by different processes. Every input row
  appears in exactly one group with the same pid/fd/wd/mask; group count equals
  distinct `(device, inode)`; `Watches == len(Holders)`; `Instances` equals
  distinct `(pid, fd)`; `Processes` equals distinct pid; `1 <= Processes <=
  Instances <= Watches`; holders sort by pid/fd/wd and groups by watchers desc,
  processes desc, device asc, inode asc; `Report.Watches` equals both the input
  row count and the sum of group counts.

**What the property found.** `KernelDev` folded
`((statDev >> 32) &^ 0xfff)` — the legacy gnu_dev high-major bits — into the
major number and then shifted major left 20. An input such as
`newEncodeDev(0x1000, 0x123)` produced `0x100000123`, above `2^32`, which an
fdinfo `sdev` parsed as a 32-bit hexadecimal word can never equal. Linux's
dev_t is 32 bits in the 12:20 layout and stat's low word carries it; the
conversion now reads only that low word. No real `st_dev` on a Linux machine
sets those high bits, so this was a contract violation found by asserting over
arbitrary 64-bit input, not a fault observed on a machine — §2.7 still holds
for every real device.

**What these tests do not claim.** A bounded fuzz run is not proof of absence:
it explores random input for a fixed time and does not establish that a future
kernel keeps the fdinfo or mountinfo grammar, nor does it cover races between
reading `/proc` files. The generators model formats from documented or
measured rules (`new_encode_dev` layout, kernel octal escaping, 12:20 MKDEV);
they do not prove the kernel follows them — the real `/proc` tests in §5 tie
the models to the kernel. Fuzz assertions are invariants (no panic, no partial
result, field width, round trip, idempotence), not verdict-level behaviour:
the decision tests remain the fixtures and the real-process helpers.

### 3.15 Rules the property tests enforce

| subject | rule |
|---|---|
| `fdinfo.Parse` | A failed parse returns the zero `Instance` (no partial watch list): understating watches is the one direction that makes headroom look bigger. A line is a watch row only when the trimmed line starts with `inotify `; `inotify` alone, `inotify-ish`, `INOTIFY` and pos/flags lines are ignored without an error and without inventing a watch. |
| field widths | `wd`, `sdev`, `mask` and `ignored_mask` are 32-bit hexadecimal. `sdev` decodes to 12 major + 20 minor bits and re-encodes to itself; an `sdev` above 32 bits is a parse error, never truncated into another device. |
| `procscan.KernelDev` | The result always fits the 32-bit sdev field and depends only on the low 32 bits of the stat word. The round trip holds for every valid 12:20 pair; legacy high-major bits are dropped rather than folded past bit 32. |
| `unescapeOctal` | One pass, the inverse of the kernel's escaping of `\`, space, tab and newline; never grows the string; malformed sequences (`\04`, `\400`, `\777`, `\8`) stay literal. |
| `repeat.Build` | The multiset of rows is preserved exactly across grouping; groups are keyed by `(device, inode)`; the three counts are rows, distinct `(pid, fd)` and distinct pid, never derived from one another; both orderings are total and deterministic; `Answer` is nil when no answers were supplied. |
| `jsonschema.ParseDocument` | Fail closed: an error carries no rows; success has at least one row; every row has a valid path, known type and non-empty trimmed semantics; duplicate paths are an error; parsing is deterministic. |
| `parseUIDList` | Fail closed: an error carries no list; success is non-empty, strictly ascending and within `0..2^32-1`; formatting and reordering/repeating the accepted list yields the same list. |

Why `1 <= Processes <= Instances <= Watches`: every watch row lives in an
instance and every instance belongs to one process, so the three counts can
never invert. Letting any of them be computed from another number turns a
grouping bug silently into a plausible-looking count.

### 2.16 CI read back through the API, the README replayed, and five benchmarks

Day 11 added no user-visible feature. It added three kinds of evidence that the
things already shipped are what the README says they are: CI read back from
GitHub rather than inferred from the workflow file, the README commands run as
commands, and the hot paths measured with fixed inputs.

**CI, per commit.** Read on 2026-12-20 with
`gh api repos/atop0914/watchwhy/commits/<sha>/check-runs` and the run's jobs
endpoint (`actions/runs/<id>/jobs`). All five Day 10 commits have one check-run
`test`, `completed/success`:

| commit | duration |
|---|---|
| `fafbd06` | 52 s |
| `fc6e333` | 70 s |
| `fc1a6c0` | 71 s |
| `6f84758` | 65 s |
| `f591c2b` | 77 s |

Steps of `f591c2b` (run `50489242511`, job 12:47:56Z → 12:49:13Z): checkout 1 s,
setup-go 3 s, formatting <1 s, golangci-lint-action 20 s, `go vet` + `go test
-v` 6 s, the SKIP=0 gate <1 s, `-race` 16 s, `deps-check` <1 s, `docs-check`
<1 s, five-platform cross-compile 26 s, post steps ~3 s. Every gate is listed
in the job's steps, not only in the YAML — a green check-run by itself says
"success", not which commands ran.

One querying trap, recorded because it looks like a permissions problem and is
not: `actions/runs?head_sha=<short-sha>` returns an empty list (the filter
matches the full 40-character SHA), and an empty run id turns the jobs URL into
`/actions/runs//jobs`, which answers 404. The token could read both endpoints;
the SHA was the bug.

**README rehearsal.** `scripts/readme-rehearsal.sh` builds the binary from the
tree and creates a fixture under `mktemp -d`: a process table with three
processes of the caller's real UID (pid 100 holds two instances, both watching
one real file; pid 101 holds one instance watching the same file; pid 102 holds
one plain descriptor), a process of another UID watching a second real file, a
limit directory `65536 / 128 / 16384`, and a second limit directory with
`max_user_watches` missing. The watched device number is computed from
`stat(2)` with the same 12:20 conversion `procscan.KernelDev` performs, so the
fixture stays correct on the runner's `/tmp` (258:193) and not only on this
machine's overlay (0:141) whose two encodings happen to coincide. The script
needs bash, coreutils, grep, python3 (JSON is parsed) and Go; no network.

It runs 12 groups of checks — 125 assertions on a whole machine (root in the
`golang:1.25` container), 128 when the ambient `/proc` has an unreadable
same-UID process (GitHub's runner; also replayed locally under `nobody` with a
`PR_SET_DUMPABLE=0` helper) — and passes in both shapes. Each case asserts the
exact exit code, at least one required line, and — where an optimistic wrong
answer is the danger — the line that must not appear:

| group | what is asserted |
|---|---|
| no arguments | real `/proc`: exit 0 with no `incomplete` section, or exit 3 with an `incomplete` section naming an unreadable pid and saying only the readable processes were accounted; never `no process … holds` on a gapped table; headings and all three limits printed in both; no `want`/`paths` section |
| `-uid` fixture | exit 0; headroom 125 of 128 and 65533 of 65536; rows for pid 100 (2/2) and 101 (1/1); pid 102 counted as other, not listed |
| `-json` | parsed, not grepped: schema_version 1, uid, each limit `{value, error:null}`, ledger counts and holder order, empty lists `[]`, unrequested sections `null` |
| unreadable limit | exit 3; JSON `value:null` with a non-empty error, readable limits stay numbers, headroom null; text says `unknown (` and `limit unreadable` |
| `-uids` | unordered duplicates collapse to two ascending `===== uid N =====` sections with their own numbers; one distinct UID is byte-identical to `-uid` and to `-json` (cmp) |
| `-json -uids` | exactly two lines, each a complete nine-key document ascending by uid, equal to the single-UID object; not a JSON array |
| `-want` | fits (exit 0, no blocked/unknown sentence); blocked (exit 1, 3 hits, no fits); blocked stays blocked under `-min-watches 5` with hidden rows disclosed and totals still 3; truncated walk unknown (exit 3, budget sentence, no fits); unreadable limit unknown (exit 3, no fits) |
| `-probe` | granted on a real file; ledger section byte-identical with and without the trial; on a watched path stays blocked (exit 1) even though the kernel granted; three misuses (two uids, another uid, no `-want`) exit 2 with empty stdout |
| `-paths` | searched root named, 3 entries read (the root directory itself is an entry), one `direct` name, no `symlink`, not incomplete; `-paths-budget 1` exits 3 with the budget sentence and no direct name |
| `-by-path` | `watches 3, instances 3, processes 2`, `name … (direct)`, three holder rows; `-min-watches 5` leaves the group counts alone; alone exits 2 with empty stdout |
| usage errors | `-uid` + `-uids` and a malformed `-uids` both exit 2 with empty stdout and a reason |
| `/dev/full`, `-min-watches` | JSON write failure exits 3 with `write JSON report`, text write failure exits 3 with `watchwhy: write`; `-min-watches 2` hides pid 101, discloses 1 hidden row, totals and headroom unchanged |

No README sentence was contradicted by the actual output. One script bug was
found by its own mutation run: on a failing `/dev/full` check the evidence dump
ran `cat "$OUT"` where `OUT` was the character device, which reads zeroes
forever (the mutation run sat at it for five minutes). `dump` now prints only a
regular file, and `OUT` is `/dev/null` for the redirect cases, so a failing
check can never hang.

**What the first CI run found.** The GitHub runner's same-UID table is not
whole: three processes (observed pids 1130, 1167, 1899 at 12:51Z) answer
`permission denied` for `fdinfo`, so the no-argument command there correctly
exits 3 with `incomplete`. The first rehearsal asserted exit 0 unconditionally,
so `d8bf74c`, `8c06323` and `9865321` all failed CI at that single check.
`979d4cb` changed the no-argument case from "expect 0" to "code and body must
agree": exit 0 forbids `incomplete`; exit 3 requires `incomplete`, an
`unreadable ->` line and the `none of the N processes we could read … could not
be read` sentence, and forbids the whole-table sentence; any other code fails.
`979d4cb` is green on CI, and the 3-branch was replayed locally under `nobody`
with a `PR_SET_DUMPABLE=0` helper (128 checks). This is §2.4 ("same UID is not
the same permission") happening to the rehearsal itself; the fix does not
assert that any particular machine's table is whole.

Boundaries of this gate: the fdinfo process table is written by the script (only
the `-probe` case calls the kernel with a real `inotify_init1`/`add_watch`/
`rm_watch`/`close`), so it is a command-level contract check, not a substitute
for the real-`/proc` unit tests. The no-argument case reads the ambient `/proc`
and cannot be fixture-controlled: it takes the 0 branch in the container and the
3 branch on the runner, and fails on any other code or on a body that
contradicts its code. Python3 is required so that JSON is parsed as JSON.

**Benchmarks.** `make bench` discovers every file with a `Benchmark*` function
and runs `go test -run '^$' -bench . -benchmem -benchtime=200ms -count=1` over
them. Measured in the `golang:1.25` container on 2026-12-20 (container-reported
CPU: 11th Gen Intel Core i7-11700 @ 2.50GHz, linux/amd64, one run):

| benchmark | fixture | ns/op | B/op | allocs/op |
|---|---|---|---|---|
| `BenchmarkParse/1-watch` | one fdinfo watch line | 447.1 | 160 | 3 |
| `BenchmarkParse/64-watch` | 64 watch lines | 24,521 | 11,360 | 72 |
| `BenchmarkScan` | 64 processes, 2 inotify + 2 plain fds each, 128 watches | 2,353,335 | 405,518 | 4,565 |
| `BenchmarkMountInfo` | 64 mountinfo lines with `\040` escapes | 17,192 | 16,112 | 200 |
| `BenchmarkBuild` | one full `-json` document with every section requested | 860.0 | 1,096 | 27 |

Each benchmark asserts its fixture's shape before `ResetTimer` (parsed watch
count and field values, complete scan with exact process/instance/watch counts
and a non-`?` comm, 64 unescaped mount points, non-nil JSON sections with
expected counts) and re-checks a cheap invariant on every iteration, so an
implementation that rejects the input cannot score as the fastest row. That
precondition is load-bearing: mutant M10 made `fdinfo.Parse` return an empty
instance with no error — the fastest possible "successful" parse — and
`BenchmarkParse/1-watch` failed with `--- FAIL` before the timer.

What these numbers do not claim: they are one machine, one run, no CPU or heap
profiles; there are no earlier same-method numbers, so no comparison over time
is made. `BenchmarkParse/64-watch` costing ~55× the one-watch case for 64× the
lines is consistent with allocating a map and splitting fields per line, not a
claimed regression. No benchmark is a CI gate: a shared runner cannot separate
a regression from a noisy neighbour, and a wall-clock threshold tends to be
raised until it measures the runner.

### 3.16 Rules the CI review, rehearsal and benchmarks enforce

| subject | rule |
|---|---|
| CI review | Read check-runs and the job's steps for each commit by **full SHA** through the API; a YAML reading is not evidence that a step ran. `actions/runs?head_sha=` takes the 40-character SHA. A commit that has no check-run is unverified, not green; green on a later commit does not cover an unpushed local commit. |
| rehearsal exit codes | Every case asserts the exact documented code (0/1/2/3). Exit 0 alone is never enough: a required sentence must also be present, and where an optimistic claim is the failure mode the forbidden sentence is rejected. |
| rehearsal bytes | Where the README promises bytes — one distinct UID under `-uids`, and the ledger around `-probe` — compare bytes (`cmp`), not a field. |
| rehearsal JSON | Parse the output as JSON (python3) and check fields; never grep a JSON document. NDJSON is checked line by line; `null` versus `0`/`[]` is checked directly. |
| rehearsal fixture | Use the caller's real UID so `-probe` runs the same-credential path; take device/inode from `stat(2)` and convert with the `KernelDev` 12:20 rule, never stat's raw number; real files under a temp dir; no network. |
| rehearsal failure path | An evidence dump prints regular files only. `OUT` for the `/dev/full` cases is `/dev/null`, because reading a character device can block or never end; the script must fail, not hang. |
| rehearsal boundary | The fixture process table is synthetic; only `-probe` makes real kernel calls. The no-argument case is the only one that reads the ambient `/proc`: it must accept a whole exit 0 or a disclosed incomplete exit 3 and require the body to agree with the code, never a third code and never a `no process … holds` sentence on a gapped table. |
| benchmarks | Assert the fixture before `ResetTimer` and re-check a cheap invariant per iteration; a rejection path must never look fast. Fixed input, fixed `BENCHTIME`/`-count=1`, no CI threshold, no comparison against numbers measured another way. |
| benchmark discovery | `make bench` runs only benchmarks (`-run '^$'`) and discovers targets from `^func Benchmark`; it prints `no benchmarks found` as an error rather than an empty success. |

### 2.17 What a version line can be built from

Two sources, observed, not assumed:

- `go install github.com/atop0914/watchwhy/cmd/watchwhy@v1.0.0` builds through
  the Go toolchain, which never runs this repository's Makefile. Its
  `debug.ReadBuildInfo` records `Main.Version = v1.0.0` because the module was
  fetched at that tag.
- A plain `go build` in a checkout at a tagged commit is stamped by Go 1.24+
  with the VCS tag too; the same build on an untagged or dirty tree is recorded
  as a pseudo-version (`v0.0.0-<time>-<rev>`, `+dirty` appended). In the
  container, `make build` at `82b8864` with a dirty tree and the Makefile's
  default injection `dev` printed `watchwhy v0.0.0-20261220125625-82b8864a4929+dirty`:
  the recorded value is what answers when the injection is the sentinel.
- `make build` on a clean tag passes `VERSION=$(git describe --tags --exact-match)`
  (`v1.0.0`) through `-ldflags -X .../internal/version.Version=...`, and that
  injected value is used before the recorded one.

`watchwhy version` prints exactly `watchwhy <version>`. Commit and date are not
part of that line, so there is no second place that decides how many
characters of a commit hash a user sees; a decision that only exists in two
places is one that will disagree with itself at the worst moment.

### 3.17 Rules the version command and the release-day gate enforce

| subject | rule |
|---|---|
| version sources | Injected `Version` first, unless it is `""` or the sentinel `dev`; otherwise the recorded `debug.ReadBuildInfo().Main.Version` when it is neither empty nor `(devel)`; otherwise `dev`. A build that can say neither never invents a number. |
| `dev` injection | Deliberately falls through to the recorded value: at a tag Go 1.24+ stamps the tag into the main module version, so injecting `dev` over a release still reports the tag. A mutation test of the injection must therefore inject a *different* version number, never `dev`. |
| one spelling | A bare numeric version `1.0.0` is normalised once to `v1.0.0`; a `v`-prefixed tag, a pseudo-version and a non-numeric word (`9p`) are left alone. The tag, CHANGELOG and `watchwhy version` compare equal strings. |
| subcommand shape | `version` is accepted only as the entire argument list. `watchwhy version extra`, `watchwhy -json version` and `watchwhy -version` are usage errors (exit 2, empty stdout); every other positional argument is still a usage error. |
| write failure | A failed write of the version line exits 3 with the error on stderr, never 0 with a truncated line. |
| release gate | `scripts/release-check.sh` (7 assertions): clean worktree; HEAD is an annotated tag; CHANGELOG's first `##` section starts with that tag; `make build` with no `VERSION` reports `watchwhy <tag>`; an unstamped `go build -buildvcs=false` does not; the tag tree contains `CHANGELOG.md` and `README.md`; `dev`, `main` and the tag's commit are one commit. Each failure prints the value it saw and exits non-zero. |
| gate testing | Not in CI: before a tag exists the gate is supposed to fail. Mutation cases clone the tree, commit the fault, move `main`, force-retag annotated `v1.0.0` with an identity set, and are killed only when the *named* assertion's `FAIL` line appears (a failure by another assertion does not count). |
| release verification | The release-day claim is the user's command, not the build: `go install ...@v1.0.0` followed by running the installed binary's `version` (and one README command); tag/Release/main/dev alignment read back with `git ls-remote`. |

## 4. What this tool refuses to do

- **Raise limits.** No sysctl advice, no writes to `/proc/sys`. The tool explains;
  changing the machine is a separate decision with separate consequences. The
  writability probe opens the limit file `O_WRONLY` once and closes it without
  writing a byte — even when that open succeeds, the report says this tool will
  not write it.
- **Claim an initial namespace or assume a host budget.** The mount-namespace
  line only compares inodes and reports same/different from pid 1, never
  "initial"; the shared-host-budget statement is made only for the trivial
  `0 0 4294967295` uid mapping, and is retracted for a non-trivial or unreadable
  one.
- **Promise that a name list is complete.** `-paths` searches the mounts of the
  inode's device, or the roots you name, and prints that surface. It does not
  promise there is no other name: a hard link on a mount it did not walk, a bind
  mount added after the search, an inode reached only through a directory it was
  not allowed to read — each of those is outside the claim, and the report says
  which of them applied instead of rounding the list up to "the paths".
- **Interpret `IN_Q_OVERFLOW`.** Reported as a limit; not explained as a cause.
  A queue overflow means the reader was too slow, which is a different question.
- **Answer on non-Linux.** `procscan` compiles everywhere (it is only file reads),
  so the refusal is explicit: on other platforms `Scan` returns `ErrUnsupported`
  instead of an empty result that would read as "nothing is watching anything".
  `Stat` does the same, so `-want` cannot compare a zero target against an empty
  table and call it a fit.
- **Promise that a watch would succeed.** `fits` is a statement about the budget
  and about the watches that exist *now*. `-probe` makes one real
  `inotify_add_watch`, and even its grant is a statement about one moment and one
  process: the next caller can still lose the race, and a grant says nothing
  about who else holds the inode. What the trial adds is one fewer guess, not a
  reservation.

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
- `-probe` is verified two ways, because either one alone is a lie. The
  classification (which errno means which sentence) is driven by a fake kernel
  that fails on demand, including the branches this machine cannot produce
  (§2.10: a real `ENOSPC` is one of them). The calls themselves are verified
  against the real kernel: a real file gives `granted`, a missing path gives
  `ENOENT`, a file used as a directory gives `ENOTDIR`, and the descriptor count
  of the test process is *equal* before and after each of the three — a probe
  that leaked a descriptor would be spending the budget it was asked about.
- The probe's direction rule has its own reverse assertions: a grant must not
  turn `blocked` into `fits` (the fixture holds the watch with a real kernel
  grant underneath it), must not turn `unknown` into `fits`, and must not move a
  verdict at all when the trial never happened. At the command level, the ledger
  section is compared byte-for-byte between a run with and without `-probe`.
- The reverse assertions for `-want` are the ones that matter: the same inode on
  another device is not a hit; a hit plus a gap is still `blocked`; a gap without
  a hit is never `fits`; `-min-watches` cannot hide the holder that makes the
  answer blocked; a path that does not exist and a path with a non-directory
  parent produce two different sentences.
- `-paths` is verified on real trees: a hard link must come back as two `direct`
  names, a symlink as one `direct` plus one `via symlink`, a missing root as a
  blind spot that does not stop the other roots, and a one-entry budget as a
  truncated search whose entry count is exactly the budget. The inode-only
  comparison was killed by a mutation that had to drop the device on *both*
  sides — a single-sided edit only makes the two sides disagree, which is a
  different bug already covered.
- One assertion was decorative until a mutation said so: the test for "the
  searched roots are disclosed" looked for the root's text anywhere in the
  section, and the watched path contains the root as a prefix, so deleting the
  disclosure line left it green. It now reads that one line.
- The environment section is verified through fixtures whose states come from
  the filesystem: a hard link makes `proc/self/ns/mnt` and `proc/1/ns/mnt` share
  an inode (`same`), two files differ (`different`), a missing file is `unknown`;
  `uid_map` covers trivial, non-trivial and malformed/unreadable; the `sys`
  fixture covers writable and a missing limit file covers unknown.
- The environment reverse assertions are the ones that matter: an unreadable
  namespace prints no `same`; an unreadable `uid_map` prints neither `shares the
  host's budget` nor `trivial`; a non-trivial mapping retracts the host-budget
  claim and switches the unreadable-limit headroom scope; a read-only sentence
  contains no wording suggesting the limit can be raised; a complete ledger with
  unreadable environment files still exits 0; the probe writes nothing (the file
  bytes are compared before and after).
- Real-machine evidence for the three surroundings is in §2.11: default
  container `same`/`read-only`/`trivial`; `--network host` still `same`;
  `--pid=host` `unknown`; `--privileged --pid=host` `different`/`writable`.
- `-json` is verified on the same fixtures in every exit state: complete (0),
  fits (0), blocked (1), budget-truncated (3) and unreadable-limit (3) produce
  the same exit code with and without `-json`, and the text output still starts
  as text. Usage errors with `-json` exit 2 and leave stdout empty. The
  reverse assertions are the ones that matter: an unreadable limit is `null`
  with an error while a readable zero is `0` (never the other way round);
  a complete zero-watch scan encodes every list as `[]` and only `paths.walk`
  as `null`, while unrequested `want`/`paths`/`by_path` are `null` rather than
  zero-valued objects; `-min-watches` changes `holders` and `holders_hidden`
  and nothing in the totals or the by-path group; a write failure exits
  non-zero; two runs over the same fixture are byte-identical.
- The JSON schema gate is verified in both directions: the real embedded
  document matches `jsonreport.Report`, and breaking the document in one place
  (missing row, invented row, wrong type, wrong nullability, a pipe inside a
  cell, missing marker, empty semantics cell, invalid path) is an error. An
  empty table, a filesystem with no document, a directory in place of the file,
  a blank document and a nil filesystem all fail closed; untagged fields,
  `omitempty`, ignored fields, duplicate paths, pointer-to-slice and maps are
  rejected by reflection. The built binary was also run against the real
  `/proc` of the container and its JSON validated by a container-side Go
  checker against the text run (§2.13).
- `-by-path` is verified against real side effects: two child test processes
  open three real inotify instances on one real file, and the report from the real
  `/proc` must aggregate them to `watches 3, instances 3, processes 2` and list
  each child's pid/fd/wd. The reverse assertions are the ones that matter: the
  same inode number on two devices must stay two groups; two processes sharing fd
  number 4 are two instances; `-min-watches` cannot change or hide a group; a
  complete empty scan says `zero watches`; a budget-truncated scan says lower
  bound and exits 3; a budget-truncated name search prints `budget-reached`, not
  `not-found`; `-by-path` alone exits 2 with empty stdout.
- `-uids` batch behaviour is verified on fixtures and on the real `/proc`
  (§2.14): `parseUIDList` accepts whitespace/leading-zero forms and rejects
  empty entries, signs, `+5`, `0x10`, `1_000`, fullwidth digits and `2^32`;
  `-uids` with one UID is byte-identical to `-uid` in text and in the indented
  JSON shape (and `-uids 4242,4242` collapses to it); three UIDs print three
  titled sections in ascending order with each body carrying only its own
  numbers and holder rows. Reverse assertions: a malformed list or `-uid` plus
  `-uids` or `-probe` with two UIDs exits 2 with empty stdout; a gap in 7777's
  scan leaves 4242's ledger complete and exits 0 on its own; `-min-watches`
  filters each row's holders without changing its totals; a blocked row plus
  a fitting row exits 1, and a blocked row plus a gapped row exits 3; the
  batch exit is the worst row code, not the first or the last (`combineExit`
  is also unit-tested directly on combinations the fixture cannot produce);
  NDJSON with `-json` has one complete nine-key document per line, ascends by
  uid, repeats identical `limits`/`environment`, and is deterministic under
  reordering and repetition of the input list. Write failures are exercised
  with a writer that accepts exactly the first line and then fails: exit is 3
  and stderr names uid 7777; a scan that cannot list the table leaves stdout
  empty in both encodings.
- The Day 9 mutation run (`day9_mutants.sh`, 11 mutants) killed all eleven with
  `--- FAIL` in the targeted test: multi-UID `-probe` guard removed; UID list
  sorting disabled; deduplication disabled; empty list entry skipped instead of
  rejected; `combineExit` returning the last code; NDJSON encode error
  swallowed; the batch loop measuring only the first UID; the `-min-watches`
  filtered holder list assigned to the view that feeds totals; batch threshold
  changed so two UIDs print one report; `rowExit` ignoring an incomplete path
  search; the batch return using the last row's code instead of the worst.
- Day 10 checked invariants over generated input (§2.15): three fuzz targets
  with committed seed corpora (26 / 22 / 28 inputs) run under plain `go test`,
  `make fuzz` with the default 20s per target passes for all three in the
  container, and property tests exercise `KernelDev` (12 edges + 2000 random
  pairs, 2000 random 64-bit words), `unescapeOctal` (1500 random names) and
  `repeat.Build` (300 generated scans). Reverse assertions: a parse error never
  carries a partial instance or rows; an empty schema table is never clean; an
  over-32-bit `sdev` is rejected; high bits of the stat word do not change
  `KernelDev` and its result never exceeds `2^32-1`; invalid octal escapes stay
  literal; `Build` never drops, invents or moves a row and its counts never
  invert. The property caught `KernelDev` returning values above 32 bits for
  legacy high-major stat words (fixed the same day, §2.15) — a contract
  violation not observable on this machine's real devices.
- The Day 10 mutation run (`day10_mutants.sh`, 18 mutants) killed all eighteen
  with `--- FAIL` in the targeted test: missing-field error dropped, duplicate
  check disabled, partial instance returned with an error, prefix relaxed to
  `inotify`, `sdev` parsed as 64-bit, major mask dropped, minor high bits
  dropped, legacy high-major term restored, octal read as decimal, instances
  counted as rows, processes counted as rows, group key without the device,
  `ParseDocument` error returning rows, empty table accepted, unknown type
  accepted, UID dedup disabled, 64-bit UID range, UID sort disabled.
- Day 11 read CI back through the API rather than the YAML: all five Day 10
  commits (`fafbd06`…`f591c2b`) have a `test` check-run `completed/success`
  (52 s, 70 s, 71 s, 65 s, 77 s). Steps of `f591c2b` (run `50489242511`): lint
  20 s, vet+test 6 s, race 16 s, cross-compile 26 s, the remaining gates under
  1 s each — the SKIP=0, deps and docs gates all ran and passed. The short-SHA
  `actions/runs` 404 was a query bug (the filter wants the full SHA), not a
  permission failure. The workflow now also runs the README rehearsal
  (`d8bf74c`); `d8bf74c`, `8c06323` and `9865321` then failed CI at the
  no-argument rehearsal assertion because the runner's `/proc` is not whole for
  its user (§2.16); `979d4cb` fixed that check and is CI-success, as are
  `9504c71` and `444d7ac`.
- The README was rehearsed as commands (`scripts/readme-rehearsal.sh`): 125
  checks as root in the container, 128 when the ambient `/proc` has an
  unreadable same-UID process (GitHub's runner; replayed locally under `nobody`
  with a `PR_SET_DUMPABLE=0` helper), all passing. The first CI run failed the
  no-argument check (exit 0 expected, the runner correctly answered exit 3 with
  `incomplete` for three same-UID pids); `979d4cb` requires code and body to
  agree instead — 0 forbids `incomplete`, 3 requires it with an unreadable pid
  line and forbids `no process … holds`. Every other documented exit code
  (0/1/2/3) and section sentence is matched, and reverse assertions reject the
  wrong optimistic answer — `-want fits` must not print `blocked`/`unknown`,
  blocked must not print `fits`, a grant must not turn blocked into fits, a
  truncated walk must not print `fits`, a truncated `-paths` search must not
  print `direct`, usage errors must leave stdout empty, `-json` write failure on
  `/dev/full` must exit 3. Byte-level promises are compared with `cmp`: the
  ledger section with and without `-probe`, and one-distinct-UID `-uids` against
  `-uid` and against `-json`. JSON and NDJSON are parsed and checked field by
  field (`null` versus `0`/`[]`, nine keys per line, batch line equal to the
  single-UID document). No README claim was contradicted. The script found one
  of its own bugs under mutation: its failure dump ran `cat /dev/full`, which
  never ends; `dump` now prints only regular files and `OUT` is `/dev/null` for
  those cases.
- Benchmarks (container Go 1.25, host CPU reported as i7-11700, 200 ms,
  `-count=1`): `fdinfo.Parse` 447 ns/op for 1 watch and 24.5 µs/op for 64
  watches (3 and 72 allocs); `procscan.Scan` 2.35 ms for 64 processes / 128
  instances / 256 descriptors (4565 allocs); `mountPoints` 17.2 µs for 64
  escaped lines; `jsonreport.Build` 860 ns for a full document with every
  section. Preconditions pin the fixture shape before the timer and re-check an
  invariant each iteration; mutant M10 (`Parse` returning an empty instance
  with no error) failed `BenchmarkParse/1-watch` with `--- FAIL`, proving the
  precondition catches the fastest "successful" wrong answer. Benchmarks are
  not a CI gate and make no over-time comparison.
- Day 11 mutation run (`day11_mutants.sh`, 10 mutants) killed all ten with
  `--- FAIL` in the targeted check: M1 ignored JSON write failure
  (`TestJSONWriteFailureDoesNotExitZero`), M2 accepted `-probe` with several
  UIDs, M3 accepted `-probe` for another UID, M4 dropped used counts from
  headroom, M5 hid a holder exactly on the `-min-watches` threshold, M6 removed
  multi-UID headings, M7 encoded an unreadable limit as value 0 instead of
  `null`, M8 removed the real-UID filter from the scan, M9 stopped treating a
  truncated walk as `unknown` for `-want`, M10 broke the `fdinfo.Parse`
  benchmark precondition. For M1–M9 the README rehearsal was also run on the
  same mutated tree; it exited 1 at the corresponding check every time, so the
  command-level gate is load-bearing alongside the unit tests. The first M1 run
  hung for five minutes on the script bug above — fixed the same day and
  re-run.
- Day 12 (release identity): `internal/version` plus `cmd/watchwhy/version.go`
  and 26 new PASS lines (415 PASS / 0 SKIP / 0 FAIL, 208 top-level test
  functions); `-race` clean, `-count=5`, lint 0 issues, deps=0, build-check 5
  platforms, `make docs-check` PASS line; rehearse command `watchwhy version`
  added 9 checks (134 total as root in the container). The version package
  table covers both sources, the `dev` sentinel, normalisation, pseudo-version
  and `(devel)`; the CLI tests cover extra arguments, `-json version`,
  `-version` and a failing writer.
- `scripts/release-check.sh` was exercised on a fresh clone of this tree with
  an annotated local `v1.0.0` and `main == dev`: baseline printed
  `release-check: 7 assertion(s) passed`. Six release-day mutants
  (`day12_mutants.sh`) each exited 1 at the named assertion: M1 no tag (`HEAD
  is a tag`), M2 dirty worktree, M3 CHANGELOG top changed to `v1.0.1` with the
  commit moved and the tag forced, M4 Makefile injecting `v9.9.9` instead of
  the tag, M5 lightweight tag, M6 `main` one commit behind `dev`. M4 injects a
  different version number, not `dev`, for the reason in §3.17.
