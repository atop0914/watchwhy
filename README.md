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

Two flags narrow the detail without changing the account:

| flag | effect |
|---|---|
| `-want <path>` | answer whether this path fits: `fits` (0) / `blocked` (1) / `unknown` (3). Matching is on device **and** inode, because inode numbers repeat across mounts. The detail filter does not reach this answer. |
| `-min-watches N` | list only processes holding at least N watches; totals, headroom and the "other process(es)" count still cover everyone, and the hidden rows are counted in a line of their own |
| `-budget-procs N`, `-budget-fds N` | bound the walk (defaults in `-h`); a budget that stops the scan makes every total a **lower bound** and the exit code 3 |


## Exit codes

| code | meaning |
|---|---|
| 0 | the answer is whole: every limit read, every process of the UID read in full, and — with `-want` — the path fits |
| 1 | `-want` only: the path does not fit. This is a definite answer, so it is not 2 |
| 2 | the command itself was wrong |
| 3 | part of the answer is missing (a limit unreadable, a process we could not read, a budget that stopped the scan, or a path we could not resolve) |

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
- **It does not resolve watches to paths yet.** It reports the inode and device the
  kernel prints; turning an inode into a path needs a walk with a budget, and a
  walk that quietly gives up is how tools start lying.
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
