# watchwhy JSON schema

`watchwhy -json` prints one JSON object on stdout. It is the same measurement as
the text report — built from the same limits, walk, verdict, path search and
grouping — encoded for a machine instead of a terminal.

## The one rule: null is not zero

| value | meaning |
|---|---|
| `null` | not measured, or not asked. The question did not get an answer. |
| `0` | measured, and the measurement is zero. |
| `[]` | measured, and the list is empty. |
| field absent | never happens for report fields: every field in the table below is always present. |

Consequences a consumer can rely on:

- A limit that could not be read has `"value": null` and a non-null `"error"`;
  a limit that was read as `0` has `"value": 0` and `"error": null`. The two
  never share an encoding.
- List fields are always JSON arrays. An empty measurement is `[]`, never
  `null`: `holders`, `gaps`, `truncations`, `identity`, `want.hits`,
  `want.unreadable_limits`, `paths.answers`, `by_path.groups`,
  `paths.walk.roots` and the per-row `names` lists.
- Sections that were not requested are explicit `null`, not fabricated empty
  objects: `want` is null without `-want`, `paths` is null without `-paths`,
  `by_path` is null without `-by-path`. (Those fields are pointers in the Go
  struct, which is exactly why their rows say `Nullable: yes`.)
- `paths.walk` is null when `-paths` was requested but the UID holds no watch:
  there was nothing to resolve, so no search ran. `paths.answers` is `[]` in
  that case — that is a measured "no inodes to resolve", not an unmeasured
  one.
- `want.probe` is null unless `-probe` ran. Inside a present probe, `call`,
  `errno` and `reason` are null where the outcome has none (a grant has no
  failing call, no errno and no reason).
- `want.reason` is null when the state is `fits` (there is no refusal to name).
- `want.watch_limit`, `want.watch_left`, `want.instance_limit` and
  `want.instance_left` are null when that limit was unreadable;
  `headroom.instances_left` / `headroom.watches_left` follow the same rule.
- `by_path.groups[].name` is null only if a group was built without a path
  search at all; through the command it is always present when `-by-path` is
  present, because `-by-path` requires `-paths`.

## Exit code and view flags

- `-json` never changes the exit code. `0` / `1` / `2` / `3` mean the same as
  in the text report: a blocked `-want` still exits `1`, an incomplete scan or
  unreadable limit still exits `3`, a usage error still exits `2` — and a usage
  error writes nothing to stdout (no half a JSON document).
- If writing the JSON document fails, the command exits `3` rather than `0`.
- `-min-watches` is a view of the detail list only. `ledger.instances_in_use`
  and `ledger.watches_in_use` are always whole-scan totals; `ledger.holders` is
  the filtered list the text table shows, and `ledger.holders_hidden` is how
  many rows that filter left out. `ledger.other_processes` counts processes
  holding no inotify descriptor at all. `by_path` is built from the whole scan
  and is never filtered.
- Array order is deterministic: `holders` and `identity` by pid, `gaps` by
  pid then reason, `truncations` by pid then kind, `want.hits` by pid/fd/wd,
  `paths.answers` by device then inode with names ordered direct-before-link
  then path, `by_path.groups` by watches desc, processes desc, device, inode,
  and each group's holders by pid, fd, wd. Two runs over the same measurement
  produce byte-identical JSON.
- When `ledger.complete` is `false`, the counts in `ledger` are lower bounds
  (see `gaps` and `truncations` for why). `headroom.*_left` is still computed
  from those observed counts; it is not an exact remaining budget.
- `ledger.processes_read` is how many processes of the UID were scanned in
  full (or partially); `ledger.other_processes` is how many of those hold no
  inotify descriptor.
- `-want` exit codes are unchanged: `fits` `0`, `blocked` `1`, `unknown` `3`;
  a blocked verdict may coexist with `incomplete` caveats in the text report,
  represented here by `ledger.complete=false` / `gaps` / `truncations` next to
  `want.state`.

## Several UIDs: NDJSON

With `-uids` naming more than one UID, `-json` prints **NDJSON**: one complete
JSON document per line, no enclosing array, no blank lines, each line ending in
`\n`. Each line is the same document the single-UID form would print for that
UID — the same nine top-level keys (`schema_version`, `uid`, `limits`,
`environment`, `headroom`, `ledger`, `want`, `paths`, `by_path`), with no
indentation — so a consumer can decode any line alone and never needs state from
an earlier line. Lines appear in ascending `uid` order regardless of the order
the list was typed, duplicates are collapsed, and the fields inside each
document keep every rule above.

- `limits` and `environment` are read once for the run and repeated identically
  on every line, so two lines of one batch cannot describe two different
  moments. Each `ledger` is that UID's own measurement: a gap or truncation in
  one line never appears in another.
- `-want`, `-paths` and `-by-path` answer per UID: a requested section is an
  object on every line (null on none), an unrequested one is `null` on every
  line.
- Each line's exit code is computed by the same per-UID rule; the command exits
  with the most severe one (`3` incomplete > `1` blocked > `0` whole). A usage
  error still exits `2` before any line is printed.
- A write failure on any line exits `3` and names the failing UID on stderr.
  Lines already written stay written — a consumer reading a stream must rely on
  the exit code, not on the line count, to know the batch is complete.
- With a single UID (via `-uids` with one entry, or repeated to one), the output
  is byte-identical to `-uid`: one indented document, not one NDJSON line.

## Field table

The table between the markers is machine-checked by `internal/jsonschema`
(`make docs-check`). It is parsed with a deliberately narrow syntax: every row
has exactly four cells, cells must not contain a `|` character (a pipe inside a
code span splits the row and is rejected), `JSON path` must be a lowercase
dotted path with optional `[]` on slice fields, `Type` is one of the types in
the table, `Nullable` is `yes` or `no`, and `Semantics` must be non-empty. The
checker fails closed: missing document, missing markers, malformed or empty
table, a field with no row, a row with no field, a type or nullability
mismatch are all errors.

<!-- schema-table:start -->
| JSON path | Type | Nullable | Semantics |
|---|---|---|---|
| `schema_version` | `integer` | no | Always 1 for this shape. |
| `uid` | `integer` | no | The subject UID the ledger was measured for. |
| `limits` | `object` | no | The three kernel limits and the directory they were read from. |
| `limits.dir` | `string` | no | Directory the limits were read from (`-sys`). |
| `limits.max_user_watches` | `object` | no | Reading of max_user_watches (add_watch ENOSPC). |
| `limits.max_user_watches.value` | `integer` | yes | Number read; null when unreadable; 0 is a real measured value. |
| `limits.max_user_watches.error` | `string` | yes | Why it was unreadable; null when value is a number. |
| `limits.max_user_instances` | `object` | no | Reading of max_user_instances (inotify_init EMFILE). |
| `limits.max_user_instances.value` | `integer` | yes | Number read; null when unreadable; 0 is a real measured value. |
| `limits.max_user_instances.error` | `string` | yes | Why it was unreadable; null when value is a number. |
| `limits.max_queued_events` | `object` | no | Reading of max_queued_events (overflow drops events). |
| `limits.max_queued_events.value` | `integer` | yes | Number read; null when unreadable; 0 is a real measured value. |
| `limits.max_queued_events.error` | `string` | yes | Why it was unreadable; null when value is a number. |
| `environment` | `object` | no | Context the ledger was measured in; unknown here is not a ledger number. |
| `environment.mount_namespace` | `object` | no | Mount namespace comparison with pid 1. |
| `environment.mount_namespace.state` | `string` | no | `same`, `different` or `unknown`; never claims the host's initial namespace. |
| `environment.mount_namespace.self_inode` | `integer` | yes | This process's mount namespace inode; null when unknown. |
| `environment.mount_namespace.pid1_inode` | `integer` | yes | pid 1's mount namespace inode; null when unknown. |
| `environment.mount_namespace.error` | `string` | yes | Why the comparison is unknown; null when state is same or different. |
| `environment.limit_writability` | `object` | no | Whether the watch-limit file would accept a write. |
| `environment.limit_writability.state` | `string` | no | `writable`, `read-only` or `unknown`. |
| `environment.limit_writability.error` | `string` | yes | Why writability is unknown; null for writable and read-only. |
| `environment.user_namespace` | `object` | no | Kind of uid_map the subject has. |
| `environment.user_namespace.state` | `string` | no | `trivial`, `non-trivial` or `unknown`. |
| `environment.user_namespace.mapping` | `string` | yes | Normalised uid_map ranges; null when unknown. |
| `environment.user_namespace.error` | `string` | yes | Why the mapping is unknown; null when state is trivial or non-trivial. |
| `headroom` | `object` | no | Remaining room derived from the limits and the observed totals. |
| `headroom.instances_left` | `integer` | yes | Instance limit minus instances in use (may be negative); null when that limit is unreadable. |
| `headroom.watches_left` | `integer` | yes | Watch limit minus watches in use (may be negative); null when that limit is unreadable. |
| `headroom.scope` | `string` | no | Whose budget the headroom belongs to (host, this user namespace, or unknown). |
| `ledger` | `object` | no | The account for the subject UID; totals cover the whole scan. |
| `ledger.complete` | `boolean` | no | True only when there are no gaps and no truncations; false means totals are lower bounds. |
| `ledger.processes_read` | `integer` | no | Number of processes of this UID in the scan. |
| `ledger.instances_in_use` | `integer` | no | Inotify descriptors held by this UID (whole scan, never filtered). |
| `ledger.watches_in_use` | `integer` | no | Watch rows held by this UID (whole scan, never filtered). |
| `ledger.holders` | `array<object>` | no | Processes holding at least one inotify descriptor, after the -min-watches view; [] when none listed. |
| `ledger.holders[].pid` | `integer` | no | Process ID. |
| `ledger.holders[].watches` | `integer` | no | Watch rows held by this process. |
| `ledger.holders[].instances` | `integer` | no | Inotify descriptors held by this process. |
| `ledger.holders[].command` | `string` | no | `/proc/<pid>/comm` display name. |
| `ledger.holders_hidden` | `integer` | no | Holder rows the -min-watches filter left out; 0 without a filter. |
| `ledger.other_processes` | `integer` | no | Processes of the UID holding no inotify descriptor; 0 is measured. |
| `ledger.gaps` | `array<object>` | no | Processes of the UID that could not be read; [] when none. |
| `ledger.gaps[].pid` | `integer` | no | Unreadable process ID. |
| `ledger.gaps[].reason` | `string` | no | Why that process could not be read. |
| `ledger.truncations` | `array<object>` | no | Budgets that stopped the scan early; [] when the walk was not cut short. |
| `ledger.truncations[].pid` | `integer` | no | Process the truncation applies to; 0 for the process-count budget. |
| `ledger.truncations[].kind` | `string` | no | `processes` or `descriptors`. |
| `ledger.truncations[].limit` | `integer` | no | The budget value that was hit. |
| `ledger.identity` | `array<object>` | no | Holders whose effective UID differs from the real UID the kernel charges; [] when none. |
| `ledger.identity[].pid` | `integer` | no | Process ID. |
| `ledger.identity[].effective_uid` | `integer` | no | Effective UID of the process. |
| `ledger.identity[].real_uid` | `integer` | no | Real UID, the account the kernel charges. |
| `want` | `object` | yes | The -want verdict; null when -want was not asked. |
| `want.path` | `string` | no | The path the question is about. |
| `want.dev` | `integer` | no | Raw device number of the target inode. |
| `want.ino` | `integer` | no | Inode number of the target. |
| `want.state` | `string` | no | `fits`, `blocked` or `unknown`. |
| `want.reason` | `string` | yes | Machine-readable cause when blocked or unknown; null when state is fits. |
| `want.hits` | `array<object>` | no | Existing watches on this inode; [] when none were observed. |
| `want.hits[].pid` | `integer` | no | Process holding the watch. |
| `want.hits[].fd` | `integer` | no | Inotify descriptor the watch lives in. |
| `want.hits[].wd` | `integer` | no | Watch descriptor the kernel handed out. |
| `want.hits[].mask` | `integer` | no | Watch event mask as an integer bitmask. |
| `want.hits[].command` | `string` | no | `/proc/<pid>/comm` display name. |
| `want.watch_limit` | `integer` | yes | Watch limit used for the verdict; null when unreadable. |
| `want.watch_left` | `integer` | yes | Watch room left when the verdict was made (may be negative); null when the limit was unreadable. |
| `want.instance_limit` | `integer` | yes | Instance limit used for the verdict; null when unreadable. |
| `want.instance_left` | `integer` | yes | Instance room left when the verdict was made (may be negative); null when the limit was unreadable. |
| `want.gaps` | `integer` | no | Number of unreadable processes behind the verdict; 0 is measured. |
| `want.truncations` | `integer` | no | Number of budget truncations behind the verdict; 0 is measured. |
| `want.unreadable_limits` | `array<string>` | no | Limits that could not be read; [] when all were readable. |
| `want.caveat` | `string` | yes | Caveat attached to a fits verdict; null when there is none. |
| `want.probe` | `object` | yes | The real trial add_watch; null when -probe did not run. |
| `want.probe.outcome` | `string` | no | `granted`, `refused` or `no-evidence`. |
| `want.probe.call` | `string` | yes | Syscall that failed; null on a grant. |
| `want.probe.errno` | `string` | yes | Errno name such as `ENOSPC`; null on a grant or when no errno was involved. |
| `want.probe.reason` | `string` | yes | Classified reason for the outcome; null on a grant. |
| `want.probe.note` | `string` | yes | What the trial did not settle; null when there is nothing extra to say. |
| `paths` | `object` | yes | The -paths answer; null when -paths was not asked. |
| `paths.answers` | `array<object>` | no | One answer per watched inode; [] when the UID holds no watch. |
| `paths.answers[].dev` | `integer` | no | Raw device number of the watched inode. |
| `paths.answers[].ino` | `integer` | no | Watched inode number. |
| `paths.answers[].names` | `array<object>` | no | Names found for this inode; [] when none was found. |
| `paths.answers[].names[].path` | `string` | no | Path of the directory entry or symlink. |
| `paths.answers[].names[].evidence` | `string` | no | `direct` or `resolved` (a symlink that leads to the inode). |
| `paths.answers[].missing` | `string` | yes | Why no name was found (`not-found`, `budget-reached`, `look-denied`); null when names exist. |
| `paths.answers[].denied` | `integer` | no | Places the walk was refused, even when names were found; 0 is measured. |
| `paths.answers[].more` | `boolean` | no | True when the name list may be short (budget stop or stopped after the first name per inode). |
| `paths.walk` | `object` | yes | Surface the search covered; null when there was no watch to resolve so no search ran. |
| `paths.walk.roots` | `array<string>` | no | Roots searched; [] when no root was supplied (every mount of the device was covered). |
| `paths.walk.entries_read` | `integer` | no | Directory entries read before the search finished or stopped. |
| `paths.walk.entries_limit` | `integer` | no | Entry budget the search was given. |
| `paths.walk.truncated` | `boolean` | no | True when the search hit its entry budget. |
| `paths.walk.stopped_all` | `boolean` | no | True when the search stopped because every inode already had a name. |
| `paths.walk.denied` | `integer` | no | Places the walk was refused; 0 is measured. |
| `paths.walk.vanished` | `integer` | no | Places that disappeared while the walk was running; 0 is measured. |
| `by_path` | `object` | yes | The -by-path grouping; null when -by-path was not asked. |
| `by_path.watches` | `integer` | no | Total watch rows behind the groups; 0 is measured. |
| `by_path.groups` | `array<object>` | no | One group per watched inode, built from the whole scan; [] when there are no watches. |
| `by_path.groups[].dev` | `integer` | no | Raw device number of the group key. |
| `by_path.groups[].ino` | `integer` | no | Inode number of the group key. |
| `by_path.groups[].watches` | `integer` | no | Watch rows in the group. |
| `by_path.groups[].instances` | `integer` | no | Distinct (pid, fd) pairs in the group. |
| `by_path.groups[].processes` | `integer` | no | Distinct pids in the group. |
| `by_path.groups[].holders` | `array<object>` | no | Watch rows of the group; [] is never produced because empty groups are not emitted. |
| `by_path.groups[].holders[].pid` | `integer` | no | Process holding the watch. |
| `by_path.groups[].holders[].fd` | `integer` | no | Inotify descriptor. |
| `by_path.groups[].holders[].wd` | `integer` | no | Watch descriptor. |
| `by_path.groups[].holders[].mask` | `integer` | no | Watch event mask as an integer bitmask. |
| `by_path.groups[].holders[].command` | `string` | no | `/proc/<pid>/comm` display name. |
| `by_path.groups[].name` | `object` | yes | Path answer for the group; null only when no path search was attached. |
| `by_path.groups[].name.names` | `array<object>` | no | Names found for the group inode; [] when none was found. |
| `by_path.groups[].name.names[].path` | `string` | no | Path of the directory entry or symlink. |
| `by_path.groups[].name.names[].evidence` | `string` | no | `direct` or `resolved`. |
| `by_path.groups[].name.missing` | `string` | yes | Why no name was found; null when names exist. |
| `by_path.groups[].name.denied` | `integer` | no | Places the walk was refused; 0 is measured. |
| `by_path.groups[].name.more` | `boolean` | no | True when the name list may be short. |
<!-- schema-table:end -->

## Example

Real output from `watchwhy -json -uid 0` in the default container (exit 0):

```json
{
  "schema_version": 1,
  "uid": 0,
  "limits": {
    "dir": "/proc/sys/fs/inotify",
    "max_user_watches": {
      "value": 1048576,
      "error": null
    },
    "max_user_instances": {
      "value": 8192,
      "error": null
    },
    "max_queued_events": {
      "value": 16384,
      "error": null
    }
  },
  "environment": {
    "mount_namespace": {
      "state": "same",
      "self_inode": 4026532221,
      "pid1_inode": 4026532221,
      "error": null
    },
    "limit_writability": {
      "state": "read-only",
      "error": null
    },
    "user_namespace": {
      "state": "trivial",
      "mapping": "0 0 4294967295",
      "error": null
    }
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

The output is indented with two spaces and ends with a newline. This example is
a complete document with all three optional sections unrequested (`null`) and
every measured-empty list written as `[]`.
