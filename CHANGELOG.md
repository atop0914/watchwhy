# Changelog

## v1.0.0 — 2026-12-21

First release. One question, answered from the only three places the kernel
keeps the answer in:

```
go install github.com/atop0914/watchwhy/cmd/watchwhy@v1.0.0
```

Why an inotify watch does not fit — which of the three limits it draws from,
whose UID the budget belongs to, which process holds the watches already, and
how many are left. Every section below ends with what it does **not**
establish, because a tool that overstates its evidence is worse than no tool:
the reader stops looking.

### The three limits, told apart

`max_user_watches` makes `inotify_add_watch` fail with `ENOSPC`;
`max_user_instances` makes `inotify_init` fail with `EMFILE`;
`max_queued_events` fails nothing at all — it drops events and leaves one
`IN_Q_OVERFLOW`. The report prints all three, each three-valued: a number, or
`unknown (<path>: <reason>)` when the file cannot be read. An unreadable limit
is never a zero and never a guess.

**Boundary.** `max_queued_events` is reported, not diagnosed: a queue overflow
is a different question and this tool has no measurement for it yet.

### Whose budget it is

The limit is charged to a UID, not to a process and not to a container. The
ledger names the UID, counts instances by `readlink` (`anon_inode:inotify`,
because an empty instance has no fdinfo line at all) and watches from fdinfo,
and notes any holder whose effective UID differs from the real UID the kernel
charges.

The `environment` section follows the limits with three lines, each
three-valued: `mount namespace` (`same as pid 1` / `different from pid 1` /
`unknown`, compared by inode and never claiming to be the host's initial
namespace), `limit writability` (`writable` / `read-only` / `unknown`, probed
by opening `O_WRONLY` once and closing without writing), and `user namespace`
(`trivial` / `non-trivial` / `unknown`). Only the trivial `0 0 4294967295`
mapping says the UID shares the host's budget across containers.

**Boundary.** A process whose real UID differs from the reader's needs
`CAP_SYS_PTRACE`; without it that process is a gap named by PID, not a zero.
Same-UID processes can also be unreadable (non-dumpable), so "none of the
processes we could read" and "no process holds one" are separate sentences.

### The ledger, budgets and gaps

Every limit unreadable, every process unreadable and every scan budget is
reported where it changes the answer: gaps and truncations exit 3, and any
total that came from a partial scan is said to be a lower bound. A process
that exits during the scan is churn, not a gap.

**Boundary.** The scan is one instant. A watch added after it is not in it.

### `-want`: fits, blocked, unknown

```
$ watchwhy -want /etc/passwd; echo $?
...
  verdict       blocked — 1 watch(es) of uid 0 already point at this inode
1
```

Three answers, never four: `fits` (exit 0), `blocked` (exit 1), `unknown`
(exit 3). `blocked` has three distinct sentences — someone already watches the
inode, the watch limit is spent, or the UID holds no instance and the instance
limit is spent. A path is matched by `st_dev` + `st_ino` (inode numbers repeat
across filesystems), with `procscan.KernelDev` the one place that converts
between the two device encodings.

**Boundary.** `fits` is about the budget and the watches that exist now. It
does not call `add_watch`; that is `-probe`.

### `-probe`: one real `add_watch`

`-probe -want <path>` makes one real `inotify_add_watch` as this process and
removes it again: `granted`, `refused` (with the call and errno), or no
evidence. Only `refused` + `ENOSPC` can turn `fits` into `blocked`; a grant can
never turn `blocked` into `fits`, and the trial's own descriptor is never in the
ledger. `-probe` for another UID or for several UIDs is a usage error (exit 2).

**Boundary.** A failing call is classified by where it failed (`inotify_init`
vs `add_watch`) and by errno; `ENFILE` is the machine file table, not an
inotify limit. A real `ENOSPC` could not be produced on this machine (limits
are read-only, Docker refuses `fs.inotify.*` sysctls), so that branch is
covered by a fake-kernel classifier test and sentence-level assertions, and
the report says so.

### `-paths` and `-by-path`: inode back to names

`-paths` searches the mounts of the inode's own device (or `-paths-root`),
bounded by directory entries, and labels each name `direct` or `via symlink`.
`not-found` is an answer (a watch outlives its name, exit 0); a budget stop or a
denied directory is a gap (exit 3). `-by-path` groups watches by
`(device, inode)`: row count, distinct `(pid, fd)` instances and distinct
processes, plus each holder's `pid fd wd command`, sorted deterministically.

**Boundary.** The search only walks the mounts it names; a hard link on
another mount, a bind mount added later or a directory it could not read is
outside the claim and is said so.

### Several UIDs and machine-readable output

`-uids 1000,0,1000` deduplicates, sorts, measures every UID and prints a titled
section per UID (with `-json`: NDJSON, one complete nine-key document per line).
The exit code is the most severe per-UID code (`3 > 1 > 0`); a failure to scan
any UID leaves stdout empty and exits 3.

`-json` encodes the same measurement as the text table without changing any
exit code: `null` means not measured or not asked, `0` and `[]` mean measured
and empty; a failed write exits 3. `docs/json-schema.md` is checked against the
Go struct by a fail-closed gate (`make docs-check`).

**Boundary.** `-min-watches` is a view: it filters ledger rows and reports the
hidden count, never the totals, headroom, verdicts or `by_path` groups.

### Verification

- `make test`: **415 PASS / 0 SKIP / 0 FAIL** (208 top-level test functions),
  `-race` clean, `-count=5` clean, `golangci-lint` 0 issues, zero third-party
  modules (`make deps-check`), `make build-check` compiles 5 platforms.
- `scripts/readme-rehearsal.sh`: **134 checks** as root in the container, every
  README command asserted by exit code, required phrases, forbidden optimistic
  phrases, byte comparisons and JSON parsing; the CI runner additionally takes
  the documented incomplete (exit 3) branch when its `/proc` hides same-UID
  processes, which the script accepts only with matching disclosure.
- Fuzzing (`make fuzz`, not in CI) and property tests: three fuzz targets
  (`FuzzParse`, `FuzzParseDocument`, `FuzzParseUIDList`) over committed seed
  corpora; the device encoding round-trip and mountinfo escape round-trip
  caught and fixed `KernelDev` reading legacy high bits on Day 10.
- Benchmarks (`make bench`, not a CI gate, one machine one run): `fdinfo.Parse`
  447 ns/op for 1 watch and 24.5 µs for 64; `procscan.Scan` 2.35 ms for 64
  processes / 128 instances / 256 descriptors; `mountPoints` 17.2 µs for 64
  lines; `jsonreport.Build` 860 ns for a full document.
- Mutation runs on earlier days killed every single-line mutant at a targeted
  assertion (including the "optimistic answer" direction).

### The release itself

`watchwhy version` prints `watchwhy v1.0.0`, taking the version from the
Makefile's linker injection first and from the module build info the toolchain
records second (`go install` runs no Makefile). Bare `1.0.0` is normalised to
`v1.0.0`; a build told nothing by either source says `watchwhy dev`, never a
release number. The subcommand is accepted only as the whole argument list, so
`watchwhy version extra` and `watchwhy -json version` remain usage errors (exit
2, empty stdout).

`sh scripts/release-check.sh` (`make release-check`) is the release-day gate:
clean worktree, annotated tag on HEAD, CHANGELOG's first section is that tag,
`make build` produces a binary that reports that tag (and an unstamped
`-buildvcs=false` build does not), the tag carries `CHANGELOG.md` and
`README.md`, and `dev`, `main` and the tag point at one commit. It is not in
CI; before the tag exists it fails by design.
