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
- **Whose limit it is.** The budget belongs to a UID, not to a process, not to a
  container, not to a user namespace. Every process of that UID on the machine —
  including the ones in containers, including the ones a `sudo` started — draws
  from the same two counters.
- **Who is holding them.** One line per process that actually holds a descriptor,
  with its watch count and instance count, read from `/proc/<pid>/fdinfo/<fd>`.
  Processes that hold nothing are counted but not listed.
- **Whose budget a setuid watcher spends.** The kernel charges inotify to the
  *real* UID, so a `sudo`-started watcher is billed to your account, not to root's.
  When a process's effective UID differs, the report says so on one line.
- **How much is left**, or that it is unknown — never a guessed zero.
- **Whether one particular path fits**, with `-want <path>`: already watched
  (and by which process and descriptor), no room left in the limit, or unknown.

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

Two flags narrow the detail without changing the account:

| flag | effect |
|---|---|
| `-want <path>` | answer whether this path fits: `fits` (0) / `blocked` (1) / `unknown` (3). Matching is on device **and** inode, because inode numbers repeat across mounts. The detail filter does not reach this answer. |
| `-paths` | resolve every watch to the pathnames of its inode, each labelled `direct` or `via symlink`, and print the surface that was searched. A search that stops at a budget or is refused somewhere exits 3; a finished search that finds no name exits 0, because a watch outlives its name. |
| `-paths-all` | list every name found instead of the first one per inode (hard links). Requires `-paths`. |
| `-paths-budget N`, `-paths-root DIR[,DIR]` | bound the name search by directory entries, or search these roots instead of every mount of the inode's device. Require `-paths`. |
| `-min-watches N` | list only processes holding at least N watches; totals, headroom and the "other process(es)" count still cover everyone, and the hidden rows are counted in a line of their own |
| `-budget-procs N`, `-budget-fds N` | bound the walk (defaults in `-h`); a budget that stops the scan makes every total a **lower bound** and the exit code 3 |


## Exit codes

| code | meaning |
|---|---|
| 0 | the answer is whole: every limit read, every process of the UID read in full, and — with `-want` — the path fits; `-paths` found a name or finished without one |
| 1 | `-want` only: the path does not fit. This is a definite answer, so it is not 2 |
| 2 | the command itself was wrong |
| 3 | part of the answer is missing (a limit unreadable, a process we could not read, a budget that stopped the scan, a path we could not resolve, or a name search that stopped at its budget or was refused) |

`3` is not a warning about the machine; it is a statement about this report. A
total with gaps is a lower bound, and a lower bound reads as headroom if you print
it without saying so.

`1` is deliberately not `2`. If "does not fit" shared a code with "mistyped
flag", a script could not tell "pick another path" from "fix the command".
`blocked` can arrive with an `incomplete` section underneath it when a gap was
found: the hit was measured, and the gap means there may be more holders, so
both sentences are printed rather than one being picked.

## Install

```
go install github.com/atop0914/watchwhy/cmd/watchwhy@latest
```

Zero third-party dependencies: the build needs nothing but a Go toolchain.

## What it does not do

- **It does not raise any limit.** No `sysctl` suggestions, no writes. A tool that
  changes the machine while explaining it cannot be trusted about the explanation.
- **`-paths` does not promise the list is complete.** It searches the mounts of
  the inode's device (or the roots you name) and prints that surface. A hard link
  on a mount it did not walk, a bind mount added after the search, or an inode
  reachable only through a directory it was not allowed to read are all outside
  the claim — and the report says which of those applied rather than rounding the
  list up to "the paths".
- **`-want` does not prove the watch will be accepted.** `fits` is a statement
  about the budget and about the watches that exist now. It does not call
  `inotify_add_watch`: another process can take the last slot between the answer
  and your call, and only a real call would know. That is a separate, opt-in
  probe, and it is not built yet.
- **It cannot see a process the kernel will not open.** A watcher whose real UID
  differs from its effective one needs `CAP_SYS_PTRACE` to read — root in a default
  container does not have it. That process becomes a gap named by PID, not a zero.
- **It does not explain `IN_Q_OVERFLOW`.** `max_queued_events` is reported because
  it is one of the three limits, but a queue overflow is a different symptom with a
  different cause, and this tool has no measurement for it yet.
- **It says nothing on non-Linux platforms.** There is no inotify there, so there
  is no answer; the command refuses instead of printing zeroes.

## Documentation

- [`docs/design.md`](docs/design.md) — the decisions, the measurements they came
  from, and the boundaries this tool refuses to cross.
