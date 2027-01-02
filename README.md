rt: Ripta's collection of tools

Expectations:

- tools read from STDIN, write to STDOUT, and hopefully print errors to STDERR;
- tools are meant to be combined with others, e.g., `hs` might be less useful
  to you, because it prints file hashes in binary output instead of hex (but
  `enc hex` converts it to hex strings).

You can install the all-in-one hyperbinary, which excludes any tools with CGO dependencies:

```
go install github.com/ripta/rt/hypercmd/rt@latest
```

or install all tools as individual binaries:

```
go install github.com/ripta/rt/cmd/...@latest
```

or pick-and-choose each tool to individually install:

* [calc](#calc) for arbitrary-precision arithmetic
* [cg](#cg) to run a command and annotate its output with timestamps
* [enc](#enc) to encode and decode STDIN
* [grpcto](#grpcto) to frame and unframe gRPC messages
* [hs](#hs) to hash STDIN
* [lipsum](#lipsum) to generate placeholder text
* [place](#place) for macOS Location Services (requires macOS and CGO)
* [streamdiff](#streamdiff) to help you pick out field changes off a stream of JSON
* [structfiles](#structfiles-sf) to examine and compare a pile of structured files
* [toto](#toto) to inspect some protobuf messages
* [uni](#uni) for unicode utils
* [yfmt](#yfmt) to reindent YAML while preserving comments

or, last but not least, install a lighter version of the hyperbinary, which excludes
tools with CGO, terminal, or filesystem requirements, but compiles to WASM:

```
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -o rt_lite.wasm -v ./hypercmd/rt_lite
```

Pull requests welcome, though you should probably check first before sinking any time.



`calc`
------

Arbitrary-precision calculator. Expressions can be passed as arguments, piped
via stdin, or entered in an interactive REPL.

```
❯ calc '355/113'
3.14159
```

In REPL mode, results are stored as `$N` variables for reuse:

```
❯ calc
calc: type an expression to calculate, ".help" for help, or ^D to exit
calc:000> 2**128
340282366920938463463374607431768211456
calc:001> $0 + 1
340282366920938463463374607431768211457
```

Use `-d` to control decimal places (default 30), and `-v` for verbose output
showing the internal construction:

```
❯ calc -d 50 '√2'
1.41421356237309504880168872420969807856967187537695

❯ calc -v '22/7'
calc:000/ Construction: Multiply(Inverse(Named("1", Int(1))), Multiply(Int(22), Inverse(Int(7))))
3.142857142857142857142857142857
```

Sessions can be saved and loaded with `.save` and `.load`. Run `.examples` in
the REPL for a tour of the expression syntax.

Functions are called with C-style syntax, e.g. `sin(0)`, `log(8, 2)`, or
`atan2(1, 1)`. The library, also listed in the REPL with `.show functions`:

| Group | Functions |
|-------|-----------|
| Basic | `abs(x)` |
| Trigonometric | `sin(x)`, `cos(x)`, `tan(x)`, `asin(x)`, `acos(x)`, `atan(x)`, `atan2(y, x)` |
| Exponential and logarithmic | `exp(x)`, `ln(x)`, `log10(x)`, `log2(x)`, `log(x, base)` |
| Roots | `sqrt(x)`, `cbrt(x)` |
| Rounding | `floor(x)`, `ceil(x)`, `round(x)` |
| Comparison | `min(x, ...)`, `max(x, ...)` |
| Hyperbolic | `sinh(x)`, `cosh(x)`, `tanh(x)` |
| Combinatorial | `factorial(n)`, `gamma(x)` |

Trig functions take and return radians; work in degrees by converting
explicitly, e.g. `sin(45 * PI / 180)`.


`cg`
----

Run a command with `cg run` and annotate each output line with a stream
indicator: `O` for stdout, `E` for stderr, `I` for cg's own lifecycle messages.
At the end of the run, a one-line summary reports the exit code, wall duration,
and per-stream line counts. Bare `cg` is dispatch-only: it owns the `run`,
resolution, and `mcp` subcommands and no longer execs programs itself.

```
go install github.com/ripta/rt/cmd/cg@latest
```

```
❯ cg run -- echo hello
O: hello
I: Finished exitcode=0 in 2ms (out=1 err=0)

❯ cg run -- sh -c 'echo out; echo err >&2'
O: out
E: err
I: Finished exitcode=0 in 3ms (out=1 err=1)
```

The child's exit code propagates to the shell. If the child is killed by a
signal, the summary reports the signal number instead. SIGINT and SIGTERM are
forwarded to the child.

`-c` / `--capture` writes the child's stdout and stderr to `$TMPDIR/cg/<ID>/`
and appends a short run ID to the summary line. Resolution subcommands thread
the ID through follow-up calls:

```
❯ cg run -c -- sh -c 'echo out; echo err >&2'
I: Finished exitcode=0 in 3ms (out=1 err=1) id=Q3F9K2

❯ cg out Q3F9K2
/tmp/cg/Q3F9K2/stdout

❯ cg paths Q3F9K2
/tmp/cg/Q3F9K2/stdout
/tmp/cg/Q3F9K2/stderr

❯ rg -i FOO $(cg out Q3F9K2)
```

`cg ls` lists recent runs, most-recent-first; `cg ls -n N` overrides the
default cap of 20, and `-n 0` (or any negative value) lists everything.
`--state`, `--exit-code`, `--since`/`--before`, `--cwd`, and `--session-id`
narrow the listing further; all are optional and compose with each other and
with `--pool` (see below for the full grammar). `--cwd DIR` matches a run's
recorded working directory, resolving relative paths and symlinks before
comparing. `--session-id` matches a run's or pool's recorded session (see
below). A signaled
run shows its negated signal number in EXIT (`-15` for SIGTERM) rather than an
encoded exit code. Capture never deletes anything; `cg prune` is the explicit
cleanup hook:

```
❯ cg ls
CG ID    EXIT   RUNTIME   COMMAND
Q3F9K2      0       3ms   sh -c 'echo out; echo err >&2'
M7P4QX     42       2ms   sh -c 'exit 42'

❯ cg prune                  # keep the 50 most recent by mtime
❯ cg prune --keep 10
❯ cg prune --older-than 7d
❯ cg prune --dry-run
```

EXIT and RUNTIME are right-justified to a shared width across the listing; CG
ID and COMMAND stay left-aligned. EXIT is always a bare number (or `?` when a
run has none), so a wide STATE word like `pool:abandoned` never drags EXIT's
column wide the way a combined column would.

`--output`/`-o` picks the rendering: `table` (default, shown above) is
ID/exit/runtime/command; `wide` inserts a SESSION column after CG ID (a run's
session ID, or `-` for a standalone run that has none), inserts STATE after
RUNTIME, and adds SYSTEM and USER cpu-time columns before command; `json` prints
a `{"runs": [...]}` envelope, one object per run in the same shape `cg meta`
returns (including `cwd` and `session_id`), with `manifest` set instead of the
usual finished-run fields on a collapsed pool row. STATE is the same
running/finished/failed/abandoned/unknown vocabulary as `--state`, with a
`pool:` prefix on a collapsed pool row's own state:

```
❯ cg ls -o wide
CG ID    SESSION   EXIT   RUNTIME   STATE      SYSTEM   USER   COMMAND
Q3F9K2   -            0       3ms   finished      2ms    1ms   sh -c 'echo out; echo err >&2'
M7P4QX   -           42       2ms   finished      2ms    1ms   sh -c 'exit 42'

❯ cg ls -o json
{
  "runs": [
    {"id": "Q3F9K2", "state": "finished", "command": ["sh", "-c", "echo out; echo err >&2"], "cwd": "/home/rt", ...},
    {"id": "M7P4QX", "state": "finished", "command": ["sh", "-c", "exit 42"], "cwd": "/home/rt", ...}
  ]
}
```

`cg run` takes the execution flags. `-v` / `--verbose` prefixes every line with a
timestamp and adds a started/finished preamble; `--format` controls the layout
using Go's `time.Format` syntax. `--buffered` defers child output until the
command finishes, grouping by stream. `--log-parse json|logfmt` reformats
structured log lines inline. cg flags must precede the command; everything after
the first positional or `--` is passed through to the child untouched.

`cg stats` reports how long earlier runs of a command took. It takes the same
shape as `cg run`, so swap `run` for `stats`. cg flags must precede the
command.

```
cg stats [flags] -- COMMAND [ARGS...]
```

| Flag | Default | Meaning |
|------|---------|---------|
| `--cwd DIR` | the current directory | The directory the runs started in. Symlinks are resolved before comparing. |
| `--since TIME` | none | Only count runs started at or after TIME. Same grammar as `cg ls --since`. |
| `--exit-code EXPR` | `0` | Only count runs with this exit code. Same grammar as `cg ls --exit-code`. |
| `--samples N` | `20` | Count at most the N most recent runs per entry. The maximum is 1000. |
| `--pool MODE` | `any` | `any` counts every run, `none` only standalone runs, and `only` only pooled runs. |
| `-o`, `--output` | `table` | `table` or `json`. |

The first entry is the exact match. It equals the command's argv and nothing
else. It is always present, with a count of 0 when there are no samples. A
prefix entry follows for stored runs that start with the whole argv and have
more arguments. It appears only when it has samples. Each shorter prefix of the
argv that has samples comes after that, longest first.

Every stored run counts once, at the longest prefix of the query that it
matches. The levels never overlap. For `make test`, take stored runs of
`make test` ×3, `make test JOBS=10` ×5, and `make lint` ×2. The exact entry
counts 3, the `make test` prefix entry counts 5, and the `make` prefix entry
counts 2.

The table marks a prefix row with a trailing `…`, so `make test …` reads as
"`make test` and more". Prefix entries in JSON have `match_type` `prefix`. A
prefix entry whose `command_prefix` equals the whole command holds runs that
start with it and have more arguments. An
argv of more than 32 tokens has no entry for longer runs, because cg cannot
prove that such a run starts with the whole query. That run counts at the
deepest prefix level that it matches, and prefix levels between 32 tokens and
the full argv are not reported.

cg cannot know which arguments change a duration. It reports every level. The
caller applies its own judgment.

Pooled and standalone runs never share an entry. Pool members with
`parallelism` above 1 compete for CPU. Under `--pool any`, a level with both
kinds of samples yields one standalone entry and one entry per distinct
`parallelism`. Standalone comes first, then pooled by ascending `parallelism`.

By default, `cg stats` counts runs that exited with code 0. Signaled runs never
count, including cancelled ones. A run that failed in 2 seconds says nothing
about how long a passing run takes.

```
❯ cg stats -- make test
cwd: /home/rt/projects/rt

MATCH   POOL     COUNT  MIN   P50    P90    MAX    AVG    LAST   LAST AT               COMMAND
exact   -        10     4m0s  11m30s 12m0s  12m15s 10m55s 11m41s 2026-10-09T18:22:04Z  make test
exact   pool x4  3      6m2s  7m10s  8m5s   8m5s   7m20s  7m10s  2026-10-08T09:41:10Z  make test
prefix  -        5      3m1s  4m20s  5m10s  5m10s  4m15s  4m50s  2026-10-09T10:03:44Z  make test …
prefix  -        2      2s    1m1s   2m0s   2m0s   1m1s   2m0s   2026-10-09T17:30:12Z  make …

❯ cg stats -o json -- make test
{"cwd": "/home/rt/projects/rt", "matches": [
  {"match_type": "exact", "command": ["make", "test"], "pool": false,
   "stats": {"count": 10, "min_ms": 240000, "max_ms": 735000, "avg_ms": 655000,
             "p50_ms": 690000, "p90_ms": 720000, "last_ms": 701000,
             "last_at": "2026-10-09T18:22:04Z"}},
  ...
]}
```

Durations in JSON are integer milliseconds. `p50_ms` and `p90_ms` resist a
single cold-cache run that skews `avg_ms`. `last_ms` and `last_at` show drift
after a dependency bump. `count` says how far to trust the rest. A pooled entry
carries `parallelism` when it is known. The exact entry that `--pool only`
returns with a count of 0 omits it.

A run appends one line to a history log once its `meta.json` is written. The log
lives outside the capture root, so `cg prune` and `$TMPDIR` cleanup do not touch
it. Its directory is `$XDG_STATE_HOME/cg`, or `~/.local/state/cg` when
`XDG_STATE_HOME` is unset. The directory is mode 0700 and its files are mode
0600. cg tightens a directory or file it finds with looser modes.

| File | Purpose |
|------|---------|
| `history.jsonl` | The log. One JSON record per line. |
| `history.1.jsonl` | The previous generation. |
| `history.key` | The 32-byte key for the argv and cwd MACs. |
| `history.lock` | The lock that serializes appends and rotation. The first-query import holds it exclusively. Scans hold it shared. |
| `history.imported` | The marker that the first-query import has run. |

Appends take `history.lock` exclusively, so concurrent finishes never interleave
partial lines. The same lock serializes rotation. When `history.jsonl` passes
8 MB, it is renamed to `history.1.jsonl` and replaces any older generation. The
first-query import also holds the lock exclusively. Queries read both files
while holding the lock shared, so a rotation cannot land between the two reads.
Two generations hold far more runs than `--samples` needs. The log needs no
compaction.

A run record holds its version in `v`, the kind (`run`), the run ID, the start
time, `duration_ms`, the exit code, the signal, whether the run was pooled, its
`parallelism`, a MAC of the cwd, and a MAC for each argv prefix. Prefixes are
hashed up to 32 tokens. A longer argv also gets a MAC of its full argv, so an
exact match still works. Prefix levels between 32 tokens and the full length are
not reported. Readers skip records whose version or kind they do not know.

The log never holds your command line. It holds keyed MACs of argv prefixes and
of the cwd. Each MAC is HMAC-SHA256 under the key in `history.key`, truncated to
16 bytes. Argv can carry secrets, such as tokens passed as flags. A
permanent plaintext copy would outlive the short-lived `meta.json`. A plain hash
of `make test` can be reversed by hashing common commands. A keyed MAC cannot be
reversed without the key. A query can report only what its own input names,
because it recomputes the MACs from the argv and cwd it was given.

The key sits next to the log at mode 0600. Someone who can read both can test
guesses offline. That takes the same access as reading `~/.zsh_history`. Losing
the key makes existing history unmatchable. cg generates a new key, and the old
records age out through rotation.

A history write is best-effort. A failure never changes the run's exit code,
`meta.json`, or tool output. `cg run` reports it on stderr. The supervisors drop
it.

The first query imports the finished runs and pools still in the capture root,
so history does not start empty. It runs when `history.imported` is missing, and
it skips run IDs already in the log. A pooled member takes its `parallelism`
from its pool manifest. A member whose pool directory is gone is skipped, since
its `parallelism` is unknown. Deleting `history.jsonl` alone does not re-import,
because the marker stays. Delete `history.imported` to force a re-import.

The log also holds a record for each finished pool, with the pool's wall time.
These pool records are internal. `cg stats` and `cg_stats` do not show them.
They feed two things. One is the `cg_run_many` auto timeout. The other is the
`history` object, with `source: "pool"`, on a timed-out response.

`cg search` finds the runs and notes that hold a string. One call searches every
run's captured stdout and stderr, every run's command line, and every note's
message and tags. It answers "which run printed this", which `cg grep` cannot,
since `cg grep` takes one run ID.

```
cg search (--text STRING | --pattern REGEX) [flags]
```

| Flag | Default | Meaning |
|------|---------|---------|
| `--text STRING` | none | A fixed string to find. Use exactly one of `--text` and `--pattern`. |
| `--pattern REGEX` | none | An RE2 regular expression to find. |
| `-i`, `--ignore-case` | off | Fold case, as `cg grep` does. |
| `--since TIME`, `--before TIME` | none | Bound runs by start time and notes by creation time. Same grammar as `cg ls`. |
| `--session-id`, `--state`, `--exit-code`, `--cwd`, `--pool` | none | The `cg ls` filters. They test each pool member's own fields. An unset `--pool` means `any`. |
| `-n`, `--limit N` | `20` | Return at most N records. `0` or a negative number means unlimited. |
| `-o`, `--output` | `table` | `table` or `json`. |

The result holds one record for each place that matched, never the matching
lines. A record names the run or note, the place, a count, and a preview. The
preview is the first match on one line, cut to 100 characters with `…`. A run
yields up to three records, in the order `command`, `stdout`, `stderr`. A note
yields up to two, in the order `message`, `tags`. Use `cg grep ID` on a run to
see every match in it.

| Place | The count is |
|-------|--------------|
| `stdout`, `stderr` | The matching lines, as `cg grep` counts them. |
| `command` | The non-overlapping matches in the form that matched. |
| `message` | The matching lines of the note, and at least 1. |
| `tags` | The matching tags. A tag that matches in both forms counts once. |

A command line matches in two forms. The first is the text `cg ls` shows, with
each argument shell-quoted, so a command pasted from `cg ls` finds its run. The
second is the arguments joined by single spaces, so `go test` finds `go test
./...`. When both match, the `cg ls` form gives the count and the preview. A
run that failed to start matches on its command line only. A note's message
matches when `cg note grep` would match it. A tag matches as its value alone,
which keeps `^b96db30` working, or as the `key=value` text that `cg note ls`
prints.

Records are ordered newest first, merged across runs and notes. A run orders by
its start time, or by its directory's modification time when it recorded none.
A note orders by its creation time. Search has no default time bound. A search
with no `--since` reads every run and note, and a string that nothing printed
reads them all.

`--limit` counts records, not runs. One run can take three slots and one note
two. Search stops once it has that many. `truncated` means the scan stopped at
`--limit` with something left unscanned, so more records may or may not exist.
The last run can be partial. The table form says so on stderr and names
`--limit`. The JSON form carries `truncated` beside the records.

A note has no session, state, exit code, working directory, or pool. A search
that narrows by `--session-id`, `--state`, `--exit-code`, `--cwd`, or `--pool`,
including `--pool none`, returns no notes. `--state all` and `--pool any` narrow
nothing. A search for notes alone is `cg note grep`.

Search skips a stream that is gone, since its run can be pruned mid-scan, and a
stream that is not a regular file, such as a symlink. Any other failure to open
or read a stream ends the search with an error, so it never reads as no match.

The table escapes every control character and every byte that is not valid
UTF-8 in text drawn from a run or a note, so captured output cannot write
escape sequences to the terminal. `cg ls`, `cg stats`, and `cg note ls` escape
the same way. In JSON, a preview with invalid UTF-8 shows U+FFFD.

```
❯ cg search --text 'connection refused' --since 1d
KIND   ID       PLACE     COUNT   DETAIL          PREVIEW
run    7QXM2K   stderr    3       -               dial tcp 127.0.0.1:5432: connection refused
note   D2BHTQ   message   1       branch=cg5      db was down: connection refused until 14:02

❯ cg search --pattern '^b96db30' -o json
{
  "records": [
    {
      "kind": "note",
      "id": "7M3XQA",
      "place": "tags",
      "count": 1,
      "preview": "git_commit=b96db30c4a1f0e7d2b3c4d5e6f708192a3b4c5d6",
      "keys": {
        "git_commit": "b96db30c4a1f0e7d2b3c4d5e6f708192a3b4c5d6"
      }
    }
  ],
  "truncated": false
}
```

`cg note` records free-form memos that outlive a single run. A note carries an
ID, a required message, an optional set of `key=value` tags, and a creation
timestamp. Notes persist under `$TMPDIR/cg/notes/` and are shared with the
`cg_note_*` MCP tools. A note written from the shell is visible to an agent, and
a note written by an agent is visible here.

`cg note add` takes the message as an argument or on stdin. Repeat `-k` to
attach tags. `cg note ls` lists notes newest-first; `-n` overrides the default
cap of 20, and `-k key` or `-k key=value` filters by tag. `cg note grep`
searches message bodies with `--text` (a fixed string) or `--pattern` (an RE2
regex). `cg note rm` deletes notes by ID.

Any key works, and a filter matches a key name exactly. Two writers that name
one fact differently, such as `commit` and `git_commit`, never find each
other's notes by key. Three things keep that from hiding a note.

The first is a short list of recommended keys. Use them when the fact is known:

| Key | Value |
|-----|-------|
| `run` | A cg run ID. |
| `commit` | The full 40-character SHA. |
| `branch` | The branch name. |
| `repo` | The absolute path of the checkout root. |
| `pr` | The pull request number. |

The second is `cg note keys`. It lists every key in use with its note count,
most used first. `cg note add` also says on stderr when a note carries a key
that no other note carries, and names the keys in use.

The third is a filter by value alone. `cg note ls -k =value` keeps the notes
that hold that exact value under any key. `--value-prefix` matches the start of
a value instead, so a short SHA finds a note tagged with the full one. It tests
the `-k key` when one is given, and every key otherwise. It cannot be combined
with `-k key=value`.

```
❯ cg note add 'baseline suite green at HEAD' -k run=Q3F9K2 -k branch=cg5
D2BHTQ

❯ cg note add 'migration still running; hold re-runs'
68NBND

❯ cg note ls
68NBND  2026-07-13T02:18:15Z
  migration still running; hold re-runs

D2BHTQ  2026-07-13T02:18:15Z  branch=cg5 run=Q3F9K2
  baseline suite green at HEAD

❯ cg note ls -k run=Q3F9K2
D2BHTQ  2026-07-13T02:18:15Z  branch=cg5 run=Q3F9K2
  baseline suite green at HEAD

❯ cg note grep --text baseline
D2BHTQ  2026-07-13T02:18:15Z  branch=cg5 run=Q3F9K2
  baseline suite green at HEAD

❯ cg note keys
NOTES  KEY
    1  branch
    1  run

❯ cg note add 'bisect points here' -k git_commit=b96db30c4a1f0e7d2b3c4d5e6f708192a3b4c5d6
note 7M3XQA: no other note carries the key "git_commit". Keys in use: branch (1), run (1). Run `cg note keys` for the full list.
7M3XQA

❯ cg note ls --value-prefix b96db30
7M3XQA  2026-07-13T02:19:40Z  git_commit=b96db30c4a1f0e7d2b3c4d5e6f708192a3b4c5d6
  bisect points here

❯ cg note rm D2BHTQ
D2BHTQ
```

`cg mcp` starts a stdio MCP server that exposes the capture-run model as native
tools, using the same on-disk storage the shell subcommands use — a run started
with `cg run -c` is visible to `cg_list`, and a run started by `cg_run` is
visible to `cg ls`. Register with Claude Code:

```
claude mcp add cg cg mcp
```

Or by hand in the MCP host config:

```json
{
  "mcpServers": {
    "cg": { "command": "cg", "args": ["mcp"] }
  }
}
```

The server registers twenty tools. It also registers two diagnostic probes
that the table leaves out, `cg_elicit_test` and `cg_task_test`.
`cg_elicit_test` sends elicitation forms, to show how a client renders them and
what it returns. `cg_task_test` answers a call with a task that asks forms, to
show how a client follows the task. Neither runs a command.

| Tool | Purpose |
|------|---------|
| `cg_info` | Report server diagnostics: start time, uptime, cwd, `session_id`, `capture_root`, build info, rule warnings, the rules files with their state, and the session layer with its rules. |
| `cg_check` | Check what `cg_run` decides for commands without running them: the live verdict, and the verdict a restarted server would give, for the files on disk or for candidate rules text. |
| `cg_run` | Run a command with capture; returns metadata and head/tail excerpts. |
| `cg_run_many` | Run a flat pool of commands with a parallelism knob and a fail policy; returns a pool ID and a per-run summary. |
| `cg_list` | List recent runs, most-recent-first. |
| `cg_meta` | Return run state and metadata. |
| `cg_wait` | Block until a run finishes or a timeout elapses. |
| `cg_cancel` | Signal a run's process group, with optional escalation. |
| `cg_paths` | Return absolute paths for a run's stdout, stderr, and meta.json. |
| `cg_stdout` | Fetch captured stdout with byte limits and head/tail windowing. |
| `cg_stderr` | Fetch captured stderr with byte limits and head/tail windowing. |
| `cg_grep` | Search captured output and return matching lines. |
| `cg_search` | Find the runs and notes that hold a string, across every run's output, command line, and every note, as `cg search -o json` does. |
| `cg_prune` | Evict runs by count or age. |
| `cg_stats` | Report how long earlier runs of a command took, as `cg stats -o json` does. |
| `cg_note_add` | Record a free-form note with an optional set of `key=value` tags. Reports a key that no other note carries, with the keys in use. |
| `cg_note_list` | List notes newest-first, with an optional limit and a filter by key, by exact value, or by value prefix. |
| `cg_note_keys` | List the keys in use, with a note count for each. |
| `cg_note_delete` | Delete a note by ID. |
| `cg_note_grep` | Search note bodies and return whole matching notes. |

The server instructions and the tool descriptions tell agents when to choose
these tools. `cg_run` and `cg_run_many` suit builds, tests, and other slow or
noisy commands. A shell tool suits quick lookups, pipelines, and loops over
quick commands. `cg_run` starts no shell, so `|` and `>` reach the command as
literal arguments. The full output is saved, so there is no need to pipe to
`tail` or redirect to a file.

Sharing depends on both sides resolving the same `TMPDIR`. A sandboxed shell,
such as Claude Code's Bash tool, usually gets its own `TMPDIR` while the MCP
server keeps the user's. `cg_info` reports the server's `capture_root`. Setting
`TMPDIR` to its parent lets the CLI read the server's runs, so an agent can
script `cg meta`, `cg grep`, `cg search -o json`, and `cg wait` over many runs
and keep their output out of its context. The sandbox usually blocks writes
there, so start runs with `cg_run` or `cg_run_many`.

The notes store is shared the same way capture runs are. A note written with
`cg note add` is visible to `cg_note_list`, and a note written by `cg_note_add`
is visible to `cg note ls`.

A non-zero child exit code is data, not an MCP error: `cg_run` returns
successfully with `exit_code: N` and the caller decides how to react.

Runs survive `cg mcp` restarts. Each `cg_run` hands the child to a small
detached supervisor process whose lifetime matches the run's. Restarting the
server does not kill or lose in-flight runs; a fresh server picks them up from
the run directory. Two caveats. First, `cg_wait` keeps an in-process fast path
only for runs the current server started. After a restart, waits on pre-existing
runs fall back to filesystem polling. Same result, slightly coarser latency.

Second, `cg_cancel` signals only runs and pools the current server started. It
takes the pid from the supervisor's status pipe, never from a file under the
capture root, because anything running as the same user can write there. After
a restart, cancelling a pre-existing in-flight run is an error that prints the
`cg cancel` command to run from a shell instead. `cg cancel` does read the pid from the run's `pid` file,
so it first confirms the pid's parent is `cg supervise-run` for that run's
directory, or for a pool that the pid itself is `cg supervise-pool` for the
pool's directory. A pid that fails the check is refused and never signalled.
This check needs a platform where cg can read another process's parent and
arguments, which today means macOS and Linux. A run started by `cg --capture`
in a shell has no supervisor, so `cg cancel` refuses it. Stop it with ctrl-C in
its shell.

A run that an approval task started records what a restarted server needs to
answer for the task. The record carries `task_id`, `task_tool`, `wait_until`,
`wait_timeout_ms`, `excerpt_bytes`, and `excerpt_from`. A pool carries them in
its manifest, and its member runs carry none. `cg_meta` and `cg meta` show them.
A single run records the cap it applied. A pool records its own, and 0 means the
call asked for no excerpts. A record written before the field existed has none,
and a restarted server then uses the default. See "Approvals that return as a task" in `cg help rules`.

Each run also starts a supervisor from the cg executable on disk. The server
records that executable's path, its symlink target, and a SHA-256 of the file at
start. Before every spawn, including each pool member and each repeat, it
resolves and hashes the file again. When the target or the hash differs, for
example after installing a new cg, the run is refused with a message to restart
cg. Hashing the file adds a small delay to each spawn.

If a supervisor dies before recording the run's exit — a SIGKILL, say — the
run never gets its `meta.json`. Such a run lists as `abandoned` in `cg ls` and
in `cg_list`, which also accepts `state: abandoned` as a filter. `cg prune`
treats abandoned runs as evictable alongside finished ones. A run whose
supervisor still holds the run lock is live and is never pruned.

A run directory with no lock file, no pid file, and no `start.json` at all
carries no liveness signal whatsoever, which happens when a supervisor dies
before it can even acquire the lock. Such a run lists as `unknown` rather than
`running` in `cg ls` and in `cg_list`, which also accepts `state: unknown` as a
filter. When `start.json` is missing, both `cg ls` and `cg_list` fall back to
the run directory's mtime for an approximate elapsed time: `cg ls` marks it
with a `~` prefix, and `cg_list` sets `started_at_approx: true` alongside the
mtime-derived `started_at`.

`cg ls --state` and `cg_list`'s `state` input both take the same enum:
`all|finished|running|failed|abandoned|unknown`. `cg ls` defaults to `all`,
listing every state, and `cg_list` does too. **This is a change from
`cg_list`'s earlier default of `finished`** — a caller that didn't pass
`state` explicitly now sees running, failed, abandoned, and unknown rows it
didn't before; pass `state: "finished"` to keep the old behavior.

`--exit-code` on `cg ls` and `exit_code` on `cg_list` filter finished runs by
exit code: a bare `N` means equals, or prefix with `!=`, `>=`, `>`, `<`, or
`<=` for the other five comparisons. Runs with no exit code (running,
abandoned, unknown, start-failed) never match. A collapsed pool summary row
has no single exit code to compare — it always passes through untouched,
regardless of the filter; expand with `--pool any` (or a pool ID) to filter
individual member rows instead.

`--since`/`--before` on `cg ls` and `since`/`before` on `cg_list` filter by
start time. `since` is inclusive ("at or after"); `before` is exclusive
("strictly before"). TIME accepts a relative duration meaning ago (`4h`,
`7d`, the same grammar `cg prune --older-than` uses), a full RFC3339
timestamp, or a bare `YYYY-MM-DD` date interpreted as local-timezone
midnight. Unlike `--exit-code`, these bounds do apply to pool rows, using the
pool's own precise `started_at` — the exemption is specific to exit codes,
which pools genuinely don't have one of.

A `cg mcp` server mints a `session_id` when it starts and stamps it on every
run and pool it spawns. `cg_info` reports the running server's own session, and
`cg_meta` reports the session recorded against a run. `--session-id` on `cg ls`
and `session_id` on `cg_list` filter by it, spanning standalone runs and pool
rows alike, so an agent can list every run and pool its conversation produced
with one filter. A standalone `cg run` has no server behind it and carries no
session. An unmatched session lists nothing rather than erroring. The ID is
minted fresh per server process, so a `cg mcp` restart begins a new session.

A cg session follows the server process, not the client's conversation. The
two drift apart. Under Claude Code 2.1.325, observed on 2026-11-21:

| Event | `cg mcp` process | `CLAUDE_CODE_SESSION_ID` seen by `cg mcp` |
|---|---|---|
| New session | new | the new session's ID |
| `/clear` | same | stale: the ID from before the clear |
| `--resume` | new | the resumed session's ID |

Claude Code passes `CLAUDE_CODE_SESSION_ID` to the server's environment, and
every command `cg_run` spawns inherits it. The value is fixed when the server spawns.
A `/clear` starts a new Claude Code session and transcript, but it neither
restarts `cg mcp` nor updates its environment. So one cg session can span a
`/clear`, and a resume splits one conversation across two cg sessions.

The `SessionStart` hook sees what the server cannot. Claude Code 2.1.337,
observed on 2026-12-08, with a probe server and a probe hook in a scratch
project.

Recheck the table after upgrading Claude Code. Run `claude --version` and
compare it with the version above. Use a scratch project, and pass scratch files
with `--settings` and `--mcp-config`. In the scratch settings, add a second
`SessionStart` hook that appends its input to a file. `cat >> /tmp/cg-hook.log`
is enough. Trigger each event in the table. Read `source` and `session_id` from
the log. Call `cg_info` before and after each event. A changed `started_at`
means a new server. `session_layer` shows whether the session choice is
offered. When every row matches, update the version and date above. A row that
differs can let session rules outlive a `/clear`. Stop using the session choice
until the change is understood.

| Event | `cg mcp` process | `SessionStart` hook | `source`, `session_id` |
|---|---|---|---|
| New session | new | runs | `startup`, the new ID |
| `/clear` | same | runs | `clear`, a new ID |
| `/compact` | same | runs | `compact`, the same ID |
| in-app `/resume` | same | runs | `resume`, the resumed session's ID |
| in-app `/branch` | same | runs | `fork`, a new ID |
| `claude --resume` | new | runs | `resume`, the resumed session's ID |
| `claude --resume --fork-session` | new | runs | `fork`, a new ID |
| `/mcp` reconnect of the server | new, under the same Claude Code process | does not run | none |
| A subagent started by the Agent tool | same, shared with its parent | does not run | none |
| A separate `claude -p` started from a command | its own, under the child | runs for the child, with the child's own Claude Code process as parent | `startup`, the child's ID |
| A child Claude Code started from a sandboxed command | its own | fails: `mkdir` under `~/.claude/session-env` is denied | none |

The hook's parent is the Claude Code process, and the `cg mcp` server descends
from that same process. A server started through a wrapper script sits one
level lower, so the match is by ancestry. Claude Code sets `CLAUDE_PID` in a
hook's environment but not in a server's. A server inherits whatever value its
launcher had, so in a nested session it names the outer process. cg never
reads `CLAUDE_PID`.

Other observations, all under 2.1.337:

- A server can start before its hook has run, or after. The two start within
  about 300 ms of each other in either order.
- A `PreToolUse` hook's `updatedInput` reaches an MCP tool call.
- A tool call's `_meta` carries only `claudecode/toolUseId` and
  `progressToken`. No session ID reaches a stdio server.
- A terminal resize sends the server `SIGWINCH`. A suspend and resume of
  Claude Code sends it `SIGTSTP` and `SIGCONT`. Nothing sent it `SIGUSR1` or
  `SIGUSR2`. A Go process with no handler for either keeps running.

Two more checks ran under Claude Code 2.1.353, observed on 2026-12-21. Each
ran twice.

- An interactive session with the hook installed started an unsandboxed child
  Claude Code from a `!` command. The child's `cg session start` wrote a
  marker named for the child's pid. The parent's marker kept the same bytes.
  The parent's server received no `SIGUSR1`.
- A real shell suspend and `fg` of Claude Code stopped the server and resumed
  it with Claude Code. The server logged `SIGCONT` and no `SIGUSR1`.

Each run ended with a `/clear` in the parent. That sent `SIGUSR1` to the
parent's server, so the probe could have seen it.

`cg session start` is the command that Claude Code's `SessionStart` hook runs.
It writes a marker for the Claude Code process, under `$XDG_STATE_HOME/cg/sessions`
or `~/.local/state/cg/sessions`, as `<pid>.json` in a mode 0700 directory.
On a `/clear` it also sends `SIGUSR1` to every `cg mcp` server beneath that
process. The marker holds the Claude Code process's start time, so a later
process that reuses the pid never reads it.

Protect the marker directory from gated commands. A command that can write it
can make the server offer the session choice with no hook installed. It can
also drop the session's rules. It cannot add a rule, since every rule comes from
a form you accepted. A command under a cg sandbox profile can be kept out. Deny
writes under the state directory. When `XDG_STATE_HOME` is unset, the line is:

    (deny file-write* (subpath (string-append (param "HOME") "/.local/state/cg")))

When `XDG_STATE_HOME` is set to an absolute path, point the subpath at
`$XDG_STATE_HOME/cg` instead. That also covers the history key in the same
directory. A command that runs with no sandbox runs as you and can write it
anyway.

To install the hook, run `cg session hook` with the binary your MCP config
names. If the config runs `rt cg mcp`, run `rt cg session hook`. The entry it
prints then runs `rt cg session start`. Paste the entry, then start a new Claude
Code session. `cg_info` then reports `session_layer` as `available`. The hook
finds cg through Claude Code's `PATH`. When that `PATH` lacks it, the hook
fails, and the session choice is not offered. Do not replace the name with a
versioned install path. An upgrade can remove that path.

<!-- cg-session-hook:begin -->
Add this entry to the `hooks.SessionStart` array of a Claude Code settings file,
such as `~/.claude/settings.json`. Add it once. It runs cg by its name on
`PATH`, not by a path. An upgrade of the binary keeps it working.

```json
{
  "hooks": [
    { "type": "command", "command": "cg session start" }
  ]
}
```

The entry has no `matcher`, so it runs on every start, clear, resume, and
compaction.

The hook and the server find the marker through `XDG_STATE_HOME`, else `HOME`.
The hook runs with Claude Code's environment, and the server runs with the
environment the MCP config passes. When the two differ in either variable, the
server finds no marker and offers no session choice.
<!-- cg-session-hook:end -->

Remove the hook before you install a cg without `cg session`. Check the build
you are moving to with `cg session hook`. An unknown-command error means it
lacks the hook. Delete the entry from `hooks.SessionStart` first. Otherwise the
hook fails on every Claude Code start, clear, resume, and compaction. Old
markers under `cg/sessions` in the state directory are safe to delete. Every
later cg keeps serving the entry, so an upgrade needs no change.

`cg_run_many` runs a flat pool of commands. Each argv in `commands` runs
`repeat` times, through at most `parallelism` workers. Parallelism defaults to
1, which executes runs in listed order with repeats consecutive. `on_error`
decides what a failure does to the rest of the pool: `continue` (default) runs
everything, `stop` schedules nothing new, and `kill` additionally cancels
in-flight runs. `cwd` and `env` are shared across the pool. `wait` and
`wait_timeout_ms` work as in `cg_run`; a timeout returns the partial summary
while the pool keeps running.

`cg_run_many` is not a workflow engine. There are no dependencies between runs,
no conditionals, and no per-run fallback; the calling agent is the control-flow
engine. There is also no `cg run-many` shell counterpart, since the shell
already has `xargs -P` and `make -j`.

The result is a summary: counts, the commands array echoed once, and one flat
record per run referencing its command by index. Failed runs carry tail
excerpts of both streams, sized by `excerpt_bytes` with `0` disabling them,
under a 16 KB pool-wide budget; failures past the budget carry
`excerpt_omitted: true` instead. Successful runs carry no excerpts. Skipped and
pending runs are visible in the summary; a pending run has no run ID yet.

A pool is one more ID in the run namespace: a directory under the capture root
holding `pool.json` and no stream files. Members are ordinary sibling run
directories, so `cg_meta`, `cg_stdout`, `cg_stderr`, and `cg_grep` work on any
member run ID from the summary. Scheduling lives in a small detached pool
supervisor, following the same pattern as single runs. A server restart
therefore loses nothing: in-flight runs finish, pending jobs still get
scheduled, and a fresh server's `cg_wait` on the pool ID aggregates via
polling. A SIGKILLed pool supervisor leaves an abandoned pool, listed and
evictable like an abandoned run.

The other tools understand pools. `cg_wait` on a pool ID blocks until the pool
finishes and returns the same summary as the sync call. `cg_list` and `cg ls`
collapse members behind one row per pool with state and counts; the `pool`
filter expands them: a pool ID lists that pool's members, `none` lists only
standalone runs, and `any` lists everything uncollapsed. `cg_meta` on a pool ID
returns the pool state and the manifest. `cg_prune` evicts a pool and its
members as one unit, and never a member from under a live pool. `cg_cancel`
accepts pool IDs: the default SIGTERM stops scheduling and lets in-flight runs
finish, while SIGINT additionally cancels them.

Every distinct command in a pool passes the approval gate below before anything
spawns. A denial fails the whole call with nothing started, and `repeat` does
not multiply prompts. A command behind a `wrapper` rule is judged layer by layer.
Each form pre-fills a whole command, so only commands that pre-fill the same rule
share one. That means one command spelled through different paths to the same
program, or a wrapped command and the bare command it wraps.

A blocking `cg_run`, `cg_run_many`, or `cg_wait` call sends MCP progress
notifications while it waits. `cg_wait` sends them for a run and for a pool.
The interval is fixed at 60 seconds. The server sends them only when the client
attached a progress token to the call. Each notification carries two fields.
`progress` is the number of seconds elapsed. `message` is a status line. For a
run, it gives the elapsed time and the stdout and stderr sizes. For a pool, it
gives the elapsed time and the done and running counts. The server stops
sending before it returns, so no notification follows the result.

Keep-alives matter because MCP clients abort a tool call that stays silent for
too long. Claude Code aborts a stdio call that is idle for 30 minutes.
`CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` sets that limit. The limit is 5 minutes for
network servers. Each progress notification resets the clock, so a long
`wait_timeout_ms` no longer trips it. Other clients differ. When the client
sends no progress token, raise `CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` or the
client's equivalent for long runs.

An agent has to pick `wait_timeout_ms` before a run starts. The duration history
removes the guess. `cg_stats` takes `command`, `cwd`, `since`, `exit_code`,
`samples`, and `pool`. It returns the same JSON as `cg stats -o json`. `cwd`
defaults to the server's working directory, as it does for `cg_run`. The
defaults match the CLI.

`cg_run` and `cg_run_many` take a boolean `wait_timeout_auto`. It is off by
default, so existing callers keep the 60000 ms default. An explicit
`wait_timeout_ms` always wins. Otherwise the timeout is
`max(1.5 x the longest expected duration, 60000)` ms. The response reports the
value it used as `wait_timeout_ms_used`. With no history, the timeout is 60000.

The expected duration for `cg_run` comes from the exact, standalone match for
the command and cwd, with the default filters. Prefix matches never count, since
`make` says little about `make test`. For `cg_run_many`, the first source with
samples wins:

1. The wall time of earlier pools with the same cwd, commands in the same order,
   `repeat`, and `parallelism`, in which every member succeeded.
2. An estimate from each distinct command's exact match among pooled runs at the
   same `parallelism`. The estimate is
   `ceil(commands x repeat / parallelism) x the longest max_ms`. One command
   without samples voids it.
3. The 60000 ms default.

Every timed-out response carries `elapsed_ms`, measured from the recorded start
of the run or pool. This covers `timed_out: true` from `cg_run` and
`cg_run_many`, and `finished: false` from `cg_wait` on a run or a pool. The
response also carries a `history` object when samples exist. It is omitted
otherwise. Finished responses carry neither `elapsed_ms` nor `history`. `cg_run`
and `cg_run_many` report `wait_timeout_ms_used` on every call that waited.

```json
{"id": "K3FQ2M", "timed_out": true, "elapsed_ms": 62000,
 "history": {"source": "run", "count": 10, "p50_ms": 690000,
             "p90_ms": 720000, "max_ms": 735000}}
```

`source` says where the numbers came from. `run` is the exact standalone match.
`pool` is the wall time of earlier identical pools. Both carry `count`,
`p50_ms`, `p90_ms`, and `max_ms`. `estimate` is the member estimate. It carries
only `max_ms`, which holds the estimate. The estimate counts only runs that
started before the pool did, so a pool's own members never feed its estimate. An
agent that timed out can size its next `cg_wait` from `elapsed_ms` and
`history`.

<!-- cg-rules:begin -->
This is the reference for the approval rules that `cg mcp` applies to `cg_run`.

`cg_run` checks each command against an approval matcher before running it. The
default mode prompts for unmatched commands when the client supports elicitation,
and otherwise fails closed; `cg mcp --blindly-allow` skips the gate. Sandboxes still apply, as under
`mode: allow-all`.
Rules live in `~/.config/cg/approve.yaml` (global) and `.cg.yaml` /
`.cg/approve.yaml` / `.claude/cg.yaml` (project), merged at startup. Only the first project file
that exists loads, and the others are ignored. `cg lint` warns when more than one exists. The
`rule_files` field of `cg_info` lists each file, its layer, and whether it is `loaded`, `absent`,
or `shadowed`. Edit the `loaded` file. An edit to a `shadowed` file never applies:

```yaml
version: 1
mode: enforce        # enforce (default), allow-all, or deny-all
deny:
  - regex: '^/tmp/'
    message: do not run executables from temporary directories
allow:
  - prefix: [go, test]
  - prefix: [./scripts/build.sh]
  - regex: '^/opt/foo/bin/[^ ]+(\s|$)'
```

In enforce mode the matcher checks deny rules, then allow rules, then restrict
rules, then prompts; deny always wins. Each rule matches by `exact` argv, `prefix`
tokens, `glob`, or `regex`. A fifth kind, `wrapper`, is described below.
`argv[0]` is resolved to an absolute path before
matching. For `exact` and `prefix` rules the first token's shape decides how it
matches: a bare program name (`go`) matches the invoked basename however the
command was spelled, an absolute path pins the exact executable, and a relative
path (`./scripts/build.sh`) resolves against the project root. `glob` and `regex`
rules match the canonical absolute join by default and accept `as_basename: true`
to match the basename join instead; the shape inference covers `exact` and
`prefix`, so `as_basename` is rejected there. Shells and inline-code interpreters
are denied by default and cannot be re-allowed.

A `restrict` section adds a fourth tier below `allow`: a command that matches a
`restrict` rule but no `allow` rule is refused rather than prompted, so a policy
can enumerate the safe subset of a tool and fail the rest closed within that
scope. The tiers run `deny` > `allow` > `restrict` > `prompt`, so an `allow`
carves a command out of a `restrict` scope while an explicit `deny` still beats
everything. `restrict` rules take the same kinds as `deny`, which is every kind
except `wrapper`, and accept an optional `message`.

```yaml
allow:
  - prefix: [git, show]
  - prefix: [git, log]
restrict:
  - prefix: [git]
    message: only read-only git is permitted here
```

Here `git show` and `git log` run, every other `git` subcommand is refused with
the message, and a command outside the `git` scope still prompts.

### The most specific rule decides

Several allow rules can match one command. The most specific one decides the whole
call. It decides whether the command runs, which dangerous `env` overrides it
permits, and every other field the rule carries. A broader rule never rescues a call
the most specific rule refuses. A `deny` still wins over every allow, whatever the
specificity.

```yaml
allow:
  - exact: [make, test]
  - prefix: [make]
    permit_unsafe_envs: [PATH]
```

`make test` with a `PATH` override is refused here. The `exact` rule is more specific
and does not permit `PATH`. The `prefix` rule's permit does not widen it. `make build`
with the override runs, since only the `prefix` rule matches it.

Rules rank in three steps, and the first step that separates two rules decides.

1. The count. A rule counts the leading argv tokens it pins. `exact` and `prefix` count
   their tokens. A `glob` or `regex` counts the literal leading tokens it requires, each
   ending at a literal space or at the end of the text. The count stops at a pattern not
   anchored at the start with `^`, a case-folded literal, a multi-line `^`, and a literal
   that needs shell quoting. `^go test( |$)` counts 2. An unanchored `push --force`
   counts 0. A higher count outranks a lower one.
2. Kind and form together. At equal count, `exact` outranks a pattern, and a pattern
   outranks `prefix`. A path-form rule outranks a bare-name one. A pattern whose only
   constraint after its counted tokens is a boundary, such as `^make test( |$)`, ranks as
   `prefix`. One that ends right after them, such as `^make test$`, ranks as `exact`. One
   rule outranks another when it wins one of the two and ties the other. When one rule
   wins on kind and the other wins on form, neither outranks the other.
3. The layer. At equal kind and form, a project rule outranks a global rule, and a global rule
   outranks a session rule. A session rule is held in the server's memory for one Claude Code
   session. It never decides over a file rule that equals it on the first two steps.

The rules no other rule outranks are the deciding set. The order of the rules in a file
never changes it, so a remember or a restart does not change a verdict.

A deciding set of more than one rule is a tie. Rules tie when they are equal on every step,
or when neither outranks the other. A `glob` or `regex` without `as_basename` is path-form.
A bare pattern needs `as_basename: true` to compare with a bare-name rule. A bare
`regex: "^make test x"` with `as_basename: true` ties with `prefix: [/usr/bin/make, test]`,
since it wins on kind and loses on form. Tied rules decide together. The call runs only
when every tied rule runs after its env check. When one refuses, the call is refused and
names the rule missing the fewest variables, then the rule whose text sorts first. `cg check`
lists every tied rule.

A path-form rule outranks a bare-name one at equal count and kind. When a path-form rule
decides a wrapped inner command, cg hands the wrapper that path. A remembered
`prefix: [/usr/bin/make, test]` therefore outranks a hand-written `prefix: [make, test]`, and
the wrapped `make` is pinned. Write the carve-out with a path-form first token to keep it
deciding.

`cg check` lists every allow that matched each layer, so a rule that matched and ranked
lower shows up beside the rule that decided. Each entry gives its count, kind, form, and
layer. The deciding set is marked `deciding`, and every other entry is marked `outranked`.
Entries sort by dominance level, then by rule text. Level 0 is the deciding set. Level 1
is what only level 0 outranks, and so on. A wrapper chain that competes with the ordinary
rules is listed as `wrapper [...] over <inner rules>`. Its count, kind, form, and layer
are those of its first inner rule, and its level comes from comparing it against every
inner rule. The list shows allows only, never a `deny` or `restrict` rule that matched.
Under `--output json`, each layer carries a `matches` array. The top-level result holds
the typed command's layer, and each `chain` entry holds its own. Use the list to see why a
pattern did not decide, such as one whose count the ranking could not read, and to see a
path-form rule deciding over a bare-name one on a wrapped layer. The list is for reading
only. The gate decides from the deciding set alone.

A `restrict` rule stays a tier below `allow`. Specificity ranks the allow rules only. When
several `deny` or `restrict` rules match, a refusal names the deciding set of them, each with
its message, in rule-text order. A refusal behind wrappers names the outermost layer that
has a matching deny.

### Environment overrides

The caller of `cg_run` sets `env`. Some names can inject code into an allowed
program, or redirect what it runs. A command that sets one is refused unless every
deciding rule permits the name through `permit_unsafe_envs`. In a wrapper chain
that is every rule in the chain. A command with no matching rule has no permit, so
it is refused and never prompted.

The dangerous names are `DYLD_INSERT_LIBRARIES`, `DYLD_LIBRARY_PATH`,
`DYLD_FRAMEWORK_PATH`, `LD_PRELOAD`, `LD_LIBRARY_PATH`, `LD_AUDIT`, `GCONV_PATH`,
`PATH`, `PYTHONPATH`, `NODE_OPTIONS`, `PERL5LIB`, `RUBYOPT`, `DIRENV_DIFF`,
`DIRENV_CONFIG`, `DIRENV_BASH`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `HOME`, and
`BASH_ENV`.

A command headed by a guarded program is stricter. Every `env` name needs that
permit, whichever kind of rule decides it: `exact`, `prefix`, `glob`, `regex`, or
`wrapper`. The same holds for a chain that peels through a guarded program. An
ordinary rule that ties with such a chain needs the permit too. See "Guarded
programs" under "Wrapper rules".

Under `mode: allow-all` and `--blindly-allow`, `env` is not checked.

### Rules file version

A rules file declares `version: 1`, `2`, or `3`.

- Version 2 adds sandboxes, and rejects unknown keys. A version 1 file ignores
  them, and `cg lint` warns about each one.
- Version 3 keeps every version 2 check. A wrapper rule that names a guarded
  program needs it.

A cg that does not know a version fails to load the file, so its server does not
start. An older cg does that with a `version: 3` file. A rule that names a symlink
to a guarded program loads from a lower version, since a load cannot see the link.
It peels only from a `version: 3` file.

A file that `cg rule add` creates for a wrapper rule on a guarded program declares
`version: 3`. It never raises the version of an existing file.

### Home-relative paths

A first token that starts with `~` is a home-relative path. It is a third shape
beside the absolute and project-relative ones, so `prefix: [~/bin/foo]` pins the
file under your home directory and never `<project>/~/bin/foo`. It applies to
`exact`, `prefix`, and `wrapper` rules in every tier.

* `~` and `~/...` expand to `$HOME`, the same lookup that locates the global
  rules file.
* `~user` and `~user/...` expand through the system user database, even when
  `user` is you.
* A `~` anywhere else in the token is literal. Tokens after the first, and
  `glob` and `regex` patterns, are never expanded.
* Expansion happens once, when the rules load. `cg check` and the remember form
  still show the spelling the file uses. A change to `$HOME` mid-session does
  not change what a rule matches.

When remember prompts for a program under your home directory and outside the
project, it pre-fills the first token as `~/...`. Saved unchanged, the rule
names the same program on each of your machines whatever the home path is. In a
committed project file it also allows each teammate's own `~/bin/foo`. Edit the
token back to the absolute path to pin one file. A program inside the project
keeps its project-relative spelling. The `~/...` spelling is offered only when
it matches the command, so a home directory reached through a symlink keeps the
absolute path.

Rules compare as written. A project file may hold `~/bin/foo` and the absolute
path of the same program as two rules, and remember keeps both.

A `~user` that cannot be resolved on this machine fails safe. In an `exact` or
`prefix` allow rule it makes the rule inert: it matches nothing, and `cg lint`
and `cg check` warn about it with the file name. In a `deny`, `restrict`, or
`wrapper` rule it fails the load with an error naming the file and the token.
Release builds without cgo on Linux read only `/etc/passwd`, so a user kept in a
directory service cannot be resolved there. Spell that path absolutely.

`--project-config` takes the same expansion. A value that is absolute, or that
starts with `~`, names that exact file. A relative value still joins the project
root. Project-relative tokens inside the file still resolve against the project
root, not the file's directory.

### Wrapper rules

Some programs run the command they are given: `nice`, `time`, `timeout`,
`nohup`, `caffeinate`. A `prefix: [nice]` allow would let `nice rm -rf ~` run,
because the real command sits in arguments the rule never reads. A `wrapper`
rule names the tokens that make the program run the rest of its arguments as a
command. The rest must then be allowed on its own.

```yaml
allow:
  - wrapper: [nice, -n, "19"]
  - wrapper: [timeout, "5"]
  - exact: [make, test]
```

`nice -n 19 make test` and `timeout 5 make test` run. `nice -n 19 make install`
prompts for `make install`, and the prompt suggests a rule for `make install`,
not for `nice`. `nice -n 19 time make test` is refused when `time` is denied.
Wrapper rules nest, and every layer is judged by the whole rule set. A deny on
any layer refuses the call, whatever the allow rules say.

`wrapper` is valid only under `allow`. It matches tokens the way `prefix` does,
and at least one token must follow them. A bare `nice -n 19` is not matched, so
allow it with an `exact` rule if you want it. Of several wrapper rules that
match, the longest one peels, among those that pass the checks under "When a
command matches" below. At equal length a path-form rule peels over a
bare-name one, and then a project rule over a global one. Wrapper rules that are
still equal must each permit an `env` override.

A peel competes with the ordinary allow rules. It ranks by the chain it settles: the
wrapper's tokens plus the inner rule's count, with the inner rule's kind. A chain that
outranks a covering `prefix: [nice]` decides, so `nice -n 19 make test` is judged by the
rule for `make test`, and its permits are the ones that count. An `exact` carve-out that is
equal to the chain on every step decides, not the chain. When the inner command has no rule,
the chain does not compete, and the covering prefix decides.

A chain is path-form only when every rule in it is. It is a project rule only when every
rule in it is. Otherwise it takes the least specific layer of any rule in it. So a global
carve-out loses to an equal all-project chain, and a chain with one global rule loses to an
equal project allow. A chain with a session rule takes the session layer, so it loses to an
equal project or global allow.

cg never reads the wrapper's flags. The rule's last token marks where the
wrapper ends. The rule is a promise that the program, given exactly those
leading tokens, runs the rest of its arguments as a command. Three things break
that promise:

* A rule that ends on a flag still waiting for its value. With
  `wrapper: [sudo, -u]`, the command `sudo -u make rm -rf /` peels to
  `make rm -rf /`, while `sudo` reads `make` as the user name. cg warns about a
  rule that ends on `-X` or `--word`. A flag that takes no value, such as
  `caffeinate -i`, draws the same warning. Appending `--` changes what the rule
  matches, so it does not silence the warning.
* A program that joins its arguments into a shell string. `watch` and `ssh`
  do, so `watch make 'test;rm -rf ~'` would run a second command that no rule
  judged.
* A program that runs in another filesystem, reads a package spec instead of a
  command, or loads its environment from files the agent can write. Examples
  are `docker exec`, `chroot`, `npx`, and `direnv exec`.

cg carries a built-in list of such programs. See "Programs with a required shape"
below.

An inner command that starts with `-` does not peel. A wrapper that reads
`nice -n 19 -- make test` as flags and a command disagrees with cg about where
the command starts. Write a second rule that ends in `--`, such as
`wrapper: [nice, -n, "19", --]`. A rule whose first token starts with `-` is
rejected under `allow`, and remember never writes one.

The inner program is looked up again by the wrapper. When a path rule such as
`prefix: [/usr/bin/git, status]` allows the inner command, cg hands the wrapper
that path, so a `PATH` that the wrapper changes cannot pick another file. When a
bare-name rule such as `prefix: [git]` allows it, cg passes the name through and
the wrapper's lookup stands. With `wrapper: [uv, run]`, that lookup may find
`.venv/bin/git`. A bare-name rule already accepts any binary of that name, and
rewriting under it would change which program runs. Remembered rules are path
rules by default.

When both rules match, the path-form rule outranks the bare-name one, so the layer is
pinned. A tied set of mixed forms is not pinned. Neither is a layer where a chain ties with
an ordinary allow.

An `env` override that sets a dangerous variable such as `PATH` needs a
`permit_unsafe_envs` entry on every rule in the chain, the wrapper rules and the
rule that allows the inner command. For a command that runs a guarded program,
every `env` name needs that entry. See "Environment overrides". When every layer
permits `PATH` and a bare name decides the inner command, the caller's `PATH`
chooses the inner binary.

A deny rule that names a path is matched by the basename of its path on an inner
layer, since the wrapper may find the denied file through its own lookup. A path-form
deny matched that way ranks as a bare-name rule. Pin a
deny with a `prefix` or `exact` rule. A path-form `glob` or `regex` deny has no
token to take a basename from, so it can miss an inner layer that passes
through.

A plain `prefix: [nice]` allow beside a `wrapper: [nice, -n, "19"]` rule decides
only when the inner command has no rule of its own. A `prefix` deny can make the
wrapper rule dead. `cg lint`, `cg check`, and the `rule_warnings` field of
`cg_info` report both. Warnings are a separate severity: a lint run with only
warnings still exits 0.

#### Programs with a required shape

A built-in list names the programs that do not run their arguments as a command
under every spelling. Each entry has a shape that a wrapper rule on it must
start with, or it has none. cg checks the rule. It does not block the program.

The list holds these entries.

| Entry | Shape |
| --- | --- |
| `ssh` | none |
| `su` | none |
| `sudo -s` | none |
| `sudo -i` | none |
| `flock -c` | none |
| `nix-shell --run` | none |
| `entr -s` | none |
| `parallel` | none |
| `script` | none |
| `xterm -e` | none |
| `fish` | none |
| `dash` | none |
| `ksh` | none |
| `csh` | none |
| `tcsh` | none |
| `pipenv run` | none |
| `watch` | `[watch, -x]` |
| `direnv exec` | `[direnv, exec, DIR]` |
| `docker exec` | `[docker, exec, CONTAINER]` |
| `docker container exec` | `[docker, container, exec, CONTAINER]` |
| `docker compose exec` | `[docker, compose, exec, SERVICE]` |
| `docker-compose exec` | `[docker-compose, exec, SERVICE]` |
| `podman exec` | `[podman, exec, CONTAINER]` |
| `podman container exec` | `[podman, container, exec, CONTAINER]` |
| `chroot` | `[chroot, NEWROOT]` |
| `kubectl exec` | `[kubectl, exec, POD, --]` |
| `docker run` | `[docker, run, --entrypoint=, IMAGE]` |
| `docker container run` | `[docker, container, run, --entrypoint=, IMAGE]` |
| `podman run` | `[podman, run, --entrypoint=, IMAGE]` |
| `podman container run` | `[podman, container, run, --entrypoint=, IMAGE]` |
| `npx` | `[npx, --package=PKG]` |
| `npm exec` | `[npm, exec, --package=PKG, --]` |
| `npm x` | `[npm, x, --package=PKG, --]` |
| `tmux new-session` | `[tmux, new-session, --]` |
| `tmux new` | `[tmux, new, --]` |
| `nsenter` | `[nsenter, --target=PID, --]` |
| `mise exec` | `[mise, exec, --]` |
| `mise x` | `[mise, x, --]` |
| `nix develop` | `[nix, develop, -c]` |

That is the whole list. A rule on an entry with no shape is always rejected. Use an
`exact` rule for that command. An entry that names a flag, such as `sudo -s`,
covers only rules with that flag in that place. So `[sudo]` and `[flock]` load.

The uppercase words stand for one token each. The rest of each shape reads like
this.

- A `--name=value` token may come before a subcommand. So
  `[docker, --context=default, exec, web]` reads as `docker exec`. cg reads the
  tokens as text and knows no program's flags.
- `docker exec`, its relatives, `chroot`, and `kubectl exec` take any number of
  `--name=value` options before the target. The target does not start with `-`.
  So `[docker, exec, --user=root, web]` loads, and `[docker, exec, -u, root]`
  does not.
- `docker run` and `podman run` need the empty `--entrypoint=` among those
  options. It clears the image's entrypoint, which would otherwise read the
  arguments.
- `npx`, `npm exec`, and `npm x` take one or more `--package=PKG`. An empty
  package is rejected.
- `direnv exec` takes any one token as the directory. cg never checks it as a
  path. A token that names a file makes `direnv` run that file. cg does not read
  that file's name as a program either. With `[direnv, exec, ./docker, exec, web]`
  and a sandboxed `ls` rule, `direnv exec ./docker exec web ls` runs under the
  sandbox. If `./docker` is the docker CLI, `ls` runs in the container, where the
  sandbox does not reach.
- `tmux new-session` takes any tokens that start with `-`, then `--`. Attach each
  flag's value to it, such as `-sname`.
- `nsenter` takes long options only, at least one of them `--name=value`, then
  `--`.
- `mise exec` takes tool specs and `--name=value` options other than
  `--command=`, then `--`.
- `nix develop` takes an optional installable, then `-c` or `--command`.

A rule that ends on `-x`, `-c`, or `--command` also draws the warning about a rule
that ends on a flag. Both stand. `direnv exec`, `mise exec`, and `nix develop` load
project files, which can run code before the command does.

A shape is a required start. Tokens may follow it, and they are checked as a layer
of their own.

- The first of them may not start with `-`, so `[npx, --package=p, -c]` and
  `[docker, exec, web, --]` are rejected.
- A listed program there needs its own shape. `[direnv, exec, DIR, watch]` is
  rejected, and `[direnv, exec, DIR, watch, -x]` loads.
- `[direnv, exec, DIR, nice]` loads and peels four tokens.

cg reads every token of a rule that a shape did not take, unless it starts with
`-`, as a possible program. So the value of a flag counts too.
`[sudo, -u, ssh]` is rejected, and `[sudo, --user=ssh]` loads. A rule also fails
when it stops partway through an entry, at its head or after a complete shape,
since the command would supply the rest. Examples are `[docker]` and
`[direnv, exec, DIR, npm]`. Elsewhere only a whole entry counts, so
`[sudo, -g, docker]` is not read as `docker exec`.

A token that is a path is read by the name of its file. A project's own
`./scripts/watch` is read as `watch`.

#### Guarded programs

Some guards follow a program wherever a wrapper rule names it. A listed program is
guarded unless the list holds it only with a flag. The guards read the programs in
a rule, not what a shape takes. A directory, a new root, a container, or a tool
spec is never read as a program, so `[direnv, exec, /srv/docker]` does not name
`docker`.

The guarded programs are `ssh`, `su`, `parallel`, `script`, `fish`, `dash`, `ksh`,
`csh`, `tcsh`, `pipenv`, `watch`, `direnv`, `docker`, `docker-compose`, `podman`,
`chroot`, `kubectl`, `npx`, `npm`, `tmux`, `nsenter`, `mise`, and `nix`.

cg does not guard `sudo`, `flock`, `nix-shell`, `entr`, or `xterm`, which the list
holds only with a flag.

- A guarded program at any position of a wrapper rule needs a `version: 3` file.
  That includes `[nice, docker]` and `[sudo, -g, docker]`. See "Rules file
  version".
- A command headed by a guarded program, or peeled by a rule that names one,
  refuses every `env` name that a deciding rule does not permit. See "Environment
  overrides".
- Some programs run the command where a local sandbox does not reach. When a
  wrapper rule that names one peels, and the inner command's rule names a sandbox,
  the call is refused. That holds in every mode. An allow rule that outranks the
  chain still decides.

The remote programs are `docker`, `docker-compose`, `podman`, `kubectl`, and
`tmux`.

The refusal covers a program that the call peels through. With a `wrapper: [nice]`
rule, a sandboxed `prefix: [docker, ps]` rule still runs `nice docker ps` in its
sandbox. `chroot`,
`nsenter`, and `direnv exec` keep the sandbox too. Through the remote programs,
and through `chroot` and `nsenter`, cg judges a name or a path on this machine.
The file that runs may be another one.

#### When a command matches

A load reads only the words of a rule. cg checks the rule again when a command
matches it, with the programs that the command runs. A program counts by the name
typed, and by the names of the files it resolves to. A rule that fails this check
does not peel, and `cg check` says why. It still peels for deny rules. The check
catches these.

- A rule that names a symlink to a listed program without its shape. With
  `mywatch` linked to `watch`, `[nice, ./mywatch]` does not peel.
- A rule that names a symlink to a guarded program in a file below `version: 3`.
- A `tmux` command with an argument that ends in an unescaped `;`, other than the
  last one. `tmux` runs what follows as another command.

For allow rules, cg holds a failed rule to what would have happened had it
passed. When the call would then run under a sandbox or be refused, the call is
refused or runs under that same sandbox. It may get the verdict it would get with
the rule deleted only when, with the rule passing, it would run with no sandbox
or prompt.

So a failed rule still ranks in the peel's place:

- When an allow rule outranks or ties its chain and wins, that allow rule
  decides the call. One thing can still overrule it: a passing wrapper rule
  whose chain outranks the allow. That chain then counts too.
- When its chain decides, and the call would be refused or sandboxed, the call is
  refused. This holds in every mode.
- When its chain decides, and the call would run with no sandbox or prompt, the
  next best wrapper rule peels.

For example, take `[nice, ./mywatch]` and `[nice]` as wrapper rules, `[ls]` and
`[nice, ./mywatch, ls]` as allow rules, and a sandboxed exact rule for
`[./mywatch, ls, -l]`. `nice ./mywatch ls -l` runs under that sandbox. The bare
allow only ties the failed chain, but the `[nice]` chain is longer than both.

cg checks every failed rule that would have peeled had it passed, not only the
best one.

The same applies behind other wrapper rules. An outer allow that would have run
the call in its sandbox still does, or the call is refused.

One case is excepted. A passing wrapper rule that matches the same command and
peels equal with the failed one, or ahead of it, peels in its place. "Ahead" is
the order that picks the peel: the longer rule, then a path-form rule over a
bare-name one, then a project rule over a global one. So two rules of equal rank
that differ only in `permit_unsafe_envs` are not compared.

cg does not ask what the file would do without the failed rule. So a wrapper rule
that the failed one would have peeled ahead of, or a broader allow that does not
outrank the chain, lifts no refusal, even when it names the same sandbox. Fix the
rule that `cg check` names.

#### When the load rejects a rule

A rejected rule fails the load, so `cg mcp` does not start. `cg rule add` refuses
the rule and writes nothing. For a rule already in a file, edit the file by hand,
since `cg rule rm` loads the rules first. Then run `cg lint` from the new build.
It reports each rejected rule with its line and the shape it needs. A server that
is still running is the old build, so its `cg_check` applies the old list.

Deleting a rejected rule also changes what deny rules reach. A deny no longer
reaches through that program.

#### What the list misses

The list is a backstop. It reads the words of the rule.

- It misses combined flags such as `sudo -Es`, and flags in the middle such as
  `sudo -u bob -s`.
- A bare flag before a subcommand, as in `[docker, --context, x, exec, -u, root]`,
  skips the shape check. So does an abbreviated subcommand such as `tmux new-ses`.
  The guards still apply.
- `podman exec` with `--latest=` or `--cidfile=` needs no container token. cg
  still reads the next token as the container, and judges the words after it.
- `tmux new-session` runs a single argument through a shell, and cg does not check
  for that. `npx` on npm 10 hands the command token to a shell the same way.
- It misses unlisted programs, such as `podman-compose`. Tools that load
  environment variables from project files are one such class.
- A program that resolves to a multi-call binary also counts as that binary. A
  `mise` shim counts as `mise`, which is guarded. With `go` as a shim,
  `prefix: [go]` refuses an unpermitted `env` name. A one-token wrapper rule on a
  shim reads as the start of `mise exec`, so it never peels.

### Lint, check, and prompts

`cg lint` checks each file on its own first, then the merged rules. When one file cannot be
read, as in a shell that may not read `~/.config`, it reports that file as unreadable and
exits 1. It still checks the other file alone: its schema, its sandbox definitions and profiles,
its single-rule warnings, and its `tests:`. A rule that names a sandbox the readable file does not define is
listed as unchecked, since the unreadable file may define it. In JSON output the read error is
the layer's `read_error`, apart from its `issues`, and the lone pass is `merged.checked_alone`
with `merged.unchecked`. Each layer's tests are in its `tests` field.

`cg lint` also warns about each unknown key in a version 1 file, with its line. The keys it
checks are the top-level keys and the keys of each rule, including those that arrive through a
merge or an alias. cg ignores such a key, so a misspelled `mesage:` loads and the message never
appears. The warning appears beside load errors too, and does not change the exit code. Only
`cg lint` reports it.

`cg schema` prints a JSON Schema of the rules files for editors. See "Editor schema".

The `cg_check` tool reports what `cg_run` decides for a list of commands, without running them.
Each command gets two verdicts. The live verdict is what `cg_run` decides now, from the rules the
server loaded at start plus any rule remembered since. The restart verdict is what a freshly started
server would decide, from the rules files on disk. When the two differ, the response says the
restart verdict applies only after the server restarts or the client reconnects. Pass `candidate`
with the text of a project file you have not saved to see its restart verdict. The candidate stands
in for the project file and nothing else, so the global file and the built-in denies still apply.
A candidate or a file that would not load returns its problems, as `cg lint` prints them, and no
restart verdict. The restart verdict compiles sandbox profiles as a fresh server does. It reads a
project file that resolves outside the project tree too, but counts its problems and does not quote
them. A rules file or profile that is not a regular file, a file over its size bound, more than 32
sandbox definitions, or a call that ended makes the restart side come back as `not_evaluated`, with
the path and the reason. It then says nothing about whether a restart would start, and `cg lint` in
a shell checks the files. The tool never writes a file and never prompts. Its `tests` field reports
the `tests:` section of the project file it evaluates, and never the global file's. See "Tests" below.
A list of problems stops at 50 and counts the rest. Inside a verdict, every list stops at 10 items
and `not_shown` counts what it left out. The deciding rule always stays, though its text is cut. A
rule's pattern and name in a verdict are cut at 200 bytes. A rule's message, a refusal, and an issue
are cut at 500. Any other string in the response is cut at 1,024 bytes, and a cut is marked with `…`.
The two verdicts are compared whole, before any cut. A response over 6 MiB, which the worst case the
tests build comes within about 20% of, is replaced by a short `too_large` message that tells you to
check fewer commands or run `cg lint` in a shell. A file or candidate whose YAML aliases
add more than 4 MiB of text is not expanded, so `cg_check` reports its restart side as `not_evaluated`. The
server's own load and `cg lint` read such a file as usual.

Every prompt pre-fills the whole command, with the path of the executable as the
first token. For a wrapped command the form pre-fills the inner command.

The edit decides the kind of the remembered rule. Cg checks the field against
the command the way it checks a rule from the project file. An unchanged field
is an `exact` rule. It fixes every argument, and its first token decides which
programs it covers. The "allow extra arguments" box saves an unchanged field as
a `prefix` rule instead. A field trimmed to a leading part is a `prefix` rule,
whatever the box says. The first token may be the bare program name, the
resolved path, the canonical path, or a project-relative path. A field that
changes a later token, or adds one, matches nothing and is not saved.

When the executable has no canonical path, the pre-filled rule cannot match.
The form says so and names the bare-name edit that does.

A prompt for a program that heads a wrapper rule says so in the rule field's
description. Its remembered rule is always `exact`, so the form has no box. A
trimmed field is rejected, and so is a respelled first token that names a
wrapper program. The accepted edits are a first-token respelling or setting
remember to no. Write a `wrapper` rule by hand for the family. Remember never creates
a `wrapper` rule.

A rejected edit is asked about again on a client at protocol 2026-07-28 or
later. The second round shows only the failed forms. Each carries a note that
names the accepted edits and the command the edit misses. Nothing runs and
nothing is written until the second round resolves, or until a decline, an
expiry, or a cancel ends it. Then every project rule is
written at once. Every session rule is held at once. Setting remember to no runs
the command without saving. Decline or cancel refuses it. A further failed edit
asks again.

An older client gets no second round. The command runs, the remember is skipped,
and the tool result warns with the same note. A rejected edit beside a declined
form, or one that would be skipped anyway, also runs or refuses without a second
round.

Remember refuses a rule that holds a credential-shaped token. The project file
may be committed, and a secret that is pushed cannot be recalled. The check
reads shapes: the value of an `Authorization`, `Proxy-Authorization`, or
`Cookie` header, a `Bearer` value, URL userinfo such as `user:password@`, and
known token prefixes such as `ghp_`, `github_pat_`, `sk-`, `AKIA`, and `xox`.
When the pre-filled rule has such a token, the field's description names its
position. When a remembered rule has one, nothing is saved. The edit goes
through the second round, or the legacy warning, with a note that names the
position and never the token. The note lists setting remember to no, then writing
the rule by hand, then trimming the rule to the tokens before the credential. A
trim widens the rule. The project-file writer refuses the same tokens.

The check misses what it has no shape for, such as `mysql -phunter2`,
`--password hunter2`, `curl -u user:pass`, a token in a query parameter, a
`Bearer` value with no digit, and an opaque value. No warning does not mean a
rule is free of secrets. Read the rule before remembering it.

### Approvals that return as a task

A call that needs approval can return at once as a task. The model is then not blocked on the form. The task holds the
form until the user answers. The mechanism is the MCP tasks extension, `io.modelcontextprotocol/tasks`, at protocol
2026-07-28. Claude Code tells the model that the call started a server-side task and moved to the background. The model
keeps working. The result arrives as a notification. Every client claim below holds under Claude Code 2.1.354, observed
on 2026-12-21, unless a sentence names another build or date.

cg answers with a task only when all of these hold:

- The request lists the tasks extension.
- The call is a first call of `cg_run` or `cg_run_many`, and it needs approval.
- The first round needs at most 16 input keys. A rule form takes one key. A sandbox form and the divergence form take
  one each.
- The task store, which holds 64 tasks, has room. A task that is waiting or working is never dropped to make room. A
  `cg_task_test` task counts toward the same cap.

Every other call keeps the synchronous flow, which has no deadline. That covers a call that needs no approval, a call
that a rule refuses, a retry, and a call over 16 keys. A client that lists no extension gets the synchronous flow too. A
one-shot `claude -p` run lists none. A stream-json run and an Agent SDK session list none unless
`CLAUDE_AUTO_BACKGROUND_TASKS=1` is set.

The command has not run when the task is created. A decline, a dismissal, or a refusal ends the task at once. An expiry
ends it at the deadline. Its result is the refusal with its trailer. Nothing ran. A cancel before the run starts ends
the task as cancelled. An accept moves the task to working. A working task completes when the run finishes or its wait
times out. Its result is what the synchronous call would have returned. `wait`, `wait_timeout_ms`, and
`wait_timeout_auto` apply as they do synchronously. The wait starts when the approved run starts. When the wait times
out, the task completes with the timed-out result and the run id, and the run goes on. Resume it with `cg_wait` on that
id. With `wait=false`, the task completes with the run id once the run starts.

A waiting task expires 5 minutes after the later of its creation and the last `tasks/update` cg received. An update for
any task counts, even a late one, or one for an id cg does not know. Any answer shows that the user is present. An
update never revives a task whose deadline has passed. cg judges every deadline on its own clock. The 5 minutes is
fixed. At expiry the task completes with an error result. It is the refusal with reason `unanswered`, and nothing runs.
Remembers from forms the user already accepted are written. The exception is a round that is stale, or that the rules
now refuse. Then none is written, and the refusal says so. Every task-backed form states when it expires, on the last
line of its message.

At 80 columns, Claude Code cuts a form's header line after 73 characters, and shows only the first three lines of its
message. A task-backed form leads with the same question line as the synchronous form, which names the working
directory. Its commands follow, one per line. The expiry notice is the last line, and reads "Claude kept working. Expires
5m after last answer, not before 20:41 PST." A one-command form has three lines, so it shows the notice. A form with two
or more commands does not show it at 80 columns. A late answer to such a form is still refused with the time the task
expired. This order has not been measured live. The earlier order, with the notice first, was: a one-command form showed
its command, and a two-command probe form showed both. No pool form was measured. No terminal wider than 80 columns was.

Claude Code showed one form at a time. It sent no `tasks/get` while a form was on screen. Observed on 2026-12-10, in a
build whose version was not recorded. The task still expires on cg's clock at its deadline. Claude Code does not see
that, so the form stays on screen. An answer to it reaches cg after the deadline. cg ignores it. The model gets the
refusal when Claude Code next polls. After the user pressed Esc to answer later, Claude Code polled every 2 seconds. Two
waiting tasks, one behind the other, were not polled for three hours.

Claude Code showed at most 16 input keys per task over the task's whole life, observed on 2026-12-10 in a build whose
version was not recorded. It picks them in string order, which is why cg pads its keys. A key past the 16th is never
shown, even after the others are answered. A later round, which asks again after a failed remember edit, takes fresh
keys. A key that first appears after an update is shown. A later round fits only while the task's total stays within 16.
The forms that do not fit are skipped with the remember warning. The commands run.

Claude Code sends every shown form's answer in one `tasks/update`. A client that answers one key at a time also works.
The task waits for every outstanding key. A decline or a dismissal of a command's form ends the task at once, without
waiting for the other forms. The accepted remembers are written first. The reason is `declined` when a command's own
prompt was declined or dismissed. It is `sandbox_declined` when only a sandbox prompt was. When the round is stale, or
the rules now refuse a command, the refusal carries that reason instead, such as `stale` or `deny`. A decline's text
names the commands that were not answered and did not run. A declined `divergence` form does not end the task. It only
skips the project remembers. A user's `Elicitation` hook runs for a task's question in a terminal. Its cancel, decline,
or accept arrives as an answer in `tasks/update`, as for a synchronous form.

A `tasks/cancel` that arrives before the approved run starts cancels the task. Nothing runs. After the run starts, cg
acknowledges the cancel. The run goes on. The task completes as usual, so a client that still follows it gets the run id
and the result. What Claude Code tells the model after a cancel was not captured, so the model may not get the run id.
Find the run with `cg_list`. Claude Code sends `tasks/cancel` when the user stops the task from `/tasks`, when Esc
interrupts a call that it waits on under `CLAUDE_CODE_DISABLE_MCP_TASK_BACKGROUND=1`, and at once for a task that asks a
question in a session that cannot show one. It sends none for `/clear`, for exit, or for a declined or dismissed form.

cg keeps a finished task for an hour after a `tasks/get` fetched its terminal status. It drops the task when it next
makes room after that hour. A task nobody fetched stays until the store needs its slot. The store holds 64 tasks. A
`cg_task_test` task counts toward that cap. When it is full, cg drops finished tasks to make room. Fetched ones go
first. Unfetched ones where nothing ran go next, and unfetched ones that carry a run result go last. A waiting or
working task is never dropped. A dropped run is survivable, since a `tasks/get` for its id is answered from the run
record, as after a restart. A dropped task where nothing ran has no record, so its id is unknown.

A restarted server knows no task. It answers `tasks/get` from the run record, or the pool manifest, that carries the
task id. A finished run answers with its result. A run still going answers `working` until its stored wait ends. It then
completes with the timed-out result and the run id. A call with `wait=false` answers with the run id at once. A run that
died with no exit status answers `failed`. The remember warning of the gate is the one thing that a restart loses.

A task that was still waiting at the restart has no run. Its id is unknown. Nothing ran. Calling the tool again is safe.
A run whose record was pruned also gets the unknown-id error, but its command may have run. The model must look in
`cg_list`, by command and start time, before it calls again. A second call can run the command twice.

After an `/mcp` reconnect, and after `claude --resume`, Claude Code asked the new server for the old id every 2 seconds.
It reported the outcome as unknown after about 5 minutes. A server killed with no reconnect was not polled at all.

Two settings keep a terminal call off tasks. The call is then synchronous, and its form has no deadline.
`MCP_SDK_GENERATION=v1` runs the v2 runtime in compatibility mode. Every server then connects on the earlier handshake.
The mode also keeps weaker sign-in checks. An MCP OAuth sign-in continues when the authorization response names an
unexpected issuer. Token requests can go to a non-local `http://` endpoint. `MCP_PROTOCOL_NEGOTIATION=legacy` stops
Claude Code from asking any server about revision 2026-07-28. Other servers then lose MCP tasks and notification
streams. With either setting, a call came through at protocol 2025-11-25 with no per-request capabilities and no task.
The costs come from Claude Code's docs, read on 2026-12-21.

`CLAUDE_CODE_DISABLE_MCP_TASK_BACKGROUND=1` and `CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS` are not a way off tasks. They make
Claude wait for the call. With the first set to 1 and the second set to 15000, a call whose task form was open stayed in
the foreground for 59 seconds, past the 15 second threshold. Esc in the form then answered `cancel`. The call then
returned its result to the model. The whole 5 minutes was not watched. A value of 0 was not measured. No call but an
approval form was measured.

A `claude -p` run on stream-json, and an Agent SDK session, send the terminal's per-request capabilities when
`CLAUDE_AUTO_BACKGROUND_TASKS=1` is set. Claude Code then cancels a task that asks a question, 1 to 2 milliseconds after
its first poll. It never calls `onElicitation`. Nothing runs. No request field tells these surfaces from the terminal,
so cg offers the task there too. An approval on those surfaces needs an allow rule, or a session that can answer forms.
Leaving `CLAUDE_AUTO_BACKGROUND_TASKS` unset is the switch that was measured. Those surfaces then list no extension. The
synchronous form reaches `onElicitation`.

VS Code and the desktop app were not measured. Their per-request capabilities are not recorded, and neither is a switch
for them. A task-backed approval there may be cancelled at once, and then nothing runs. Also not measured are what
Claude Code tells the model after a cancel, a live pool form, a live expiry, the real mod's `tool.call` hook, and the
two off-task switches outside a terminal. The 5 minutes rests on tests with a fake clock.

Claude Code 2.1.304, 2.1.316, and 2.1.323 each followed a probe task, observed on 2026-12-21. In 2.1.323, Esc in the
form answers `cancel`, so the user cannot defer the form. Builds below 2.1.304 were not measured.

### Remembering for the Claude Code session

The approval form's `remember` field has three choices. `no` runs the command and
saves nothing. `project` saves the rule to the project rules file. `session` holds
the rule in the server's memory for the current Claude Code session.

The form lists `session` only when the `SessionStart` hook is installed. Run
`cg session hook` to print the hook entry. Without the hook, the form offers `no`
and `project`. `cg_info` then reports `session_layer` as `unavailable`, with the
reason and the command that prints the entry.

A session rule is never written to a file. The project rules file is unchanged.
A session remember refuses credential-shaped tokens too. The reason is that
`cg_info` lists session rules with their tokens.

A session rule lasts until `/clear` or until the server exits, whichever comes
first. `/compact` keeps the Claude Code session, so it keeps the rule. An in-app
`/resume` or `/branch` moves to another Claude Code session, so the rule stops
applying. Moving back to an earlier session does not bring its rules back. That
session offers no `session` choice until a `/mcp` reconnect.

A `claude --resume` starts a new server, so every command asks again. A `/mcp`
reconnect also starts a new server, with no session rules. After a reconnect the
form still offers `session`.

cg has no command that revokes one session rule. To drop a rule you approved by
mistake, reconnect the server with `/mcp`. That drops every session rule, and
later commands ask again. `cg_info` lists the current session's rules under
`session_layer`.

### Sandboxes

An allow rule can name a sandbox. cg then runs its command under a macOS Seatbelt profile.
The rules still decide whether a command runs. The profile limits what it can reach once it
does. A file that uses sandboxes must say `version: 2` or later.

```yaml
version: 2

sandboxes:
  go:
    seatbelt:
      profile: ~/.dotfiles/policies/sbpl/go.sb
      already_sandboxed: refuse    # run | refuse | ask
      proxy: http://localhost:3128 # optional
      params:                      # optional, string values only
        LOOPBACK: "1"

allow:
  - prefix: [go, test]
    sandbox: go
```

- A `seatbelt` block needs `profile` and `already_sandboxed`. The profile path accepts `~`. A
  relative path resolves against the project root in a project file, and is an error in the
  global file.
- The profile runs with `HOME` and `PROJECT_PATH`, both with symlinks resolved. `params` adds
  more. SBPL tests a parameter for being set, not for its value, so every value must be a quoted
  YAML string. `HOME` and `PROJECT_PATH` are reserved.
- `proxy` sets `HTTP_PROXY`, `HTTPS_PROXY`, and their lowercase forms for the sandboxed command,
  plus `NO_PROXY` for loopback. The caller's `env` overrides them one variable name at a time, so a
  caller replacing the proxy sets both spellings. Commands with no sandbox see none of them.
- A project definition overrides a global one with the same name. A name that neither file
  defines fails the load.
- Only `exact`, `prefix`, `glob`, and `regex` allow rules take `sandbox`. A wrapped command runs
  under the sandbox of its inner rule. The most specific rule decides the sandbox, and equally
  specific rules that name different sandboxes refuse the call. Some wrapper rules refuse the call
  instead of running it outside the sandbox. See "Wrapper rules".
- A command that a prompt approves, and a rule that remember adds, to the file or to the session,
  runs with no sandbox.
- Each profile is read once at load and applied as written, so editing the file later changes
  nothing until cg restarts. The load also compiles it by running it on `/usr/bin/true`, and a
  profile that is missing or does not compile fails the load. A profile that imports another file
  reads that file at each run. A run whose import broke is refused with the compile error.
- A file at version 2 or later rejects unknown keys, so a typo such as `sanbox:` fails the load. The
  one exception is `tests`, a reserved key. A cg that predates a file's version rejects it outright.
- A sandboxed command execs the path `PATH` found, so a multiplexer shim or a virtualenv
  interpreter keeps working. Its argv[0] is that absolute path. The run record shows the typed
  command and the sandbox name.
- `cg check` names the sandbox a command would run under, including under `mode: allow-all`.
  `cg lint` runs the same load checks. With one rules file unreadable, it runs them on the other
  file alone.
- Under `mode: allow-all` and `--blindly-allow`, a command whose deciding rule names a sandbox
  still runs under it. Every other command runs unsandboxed.
- A sandboxed command is refused when the sandbox has no block for the platform, or when the load
  probe could not confirm the profile applies.
- Seatbelt cannot nest a sandbox inside another. The load probe also tells whether cg itself runs
  inside a sandbox, and `already_sandboxed` says what happens then. `refuse` refuses the command
  and names the outer sandbox as the reason. `run` runs it without the profile, sets none of the
  sandbox's `proxy` variables, and records on the run that the profile was skipped and why. `ask`
  prompts for approval to run it without the profile, with no remember, even under
  `--blindly-allow` and `mode: allow-all`. A client that cannot prompt gets a refusal. Outside a
  sandbox, all three values apply the profile.
- A probe result that is neither a compile failure nor the exact nesting message of
  `sandbox-exec` refuses the command under every `already_sandboxed` value. Each run compiles the
  profile again before it starts, and a result that differs from the load-time one refuses the
  run with the probe's message.
- `cg check` runs the probe in its own shell, so it labels the result as that shell's state. The
  server probes its own process at start, and the two can differ.

### Managing rules with `cg rule`

`cg rule` lists, adds, and removes rules without editing YAML. It writes through the same code the remember
path uses. It keeps comments and the `tests:` section, takes a cross-process lock, and writes atomically.

```sh
cg rule ls
cg rule add allow --kind prefix -- git status
cg rule add deny --kind prefix --message 'use make test' -- go test
cg rule add --global allow --kind glob --as-basename -- 'git *'
cg rule rm deny --kind prefix -- go test
```

- `ls` shows the built-in, global, and project layers, each rule with its section. A project file that exists
  and is ignored because an earlier candidate loads is listed as ignored.
- `add` and `rm` take the section (`deny`, `allow`, or `restrict`), `--kind` (`exact`, `prefix`, `wrapper`,
  `glob`, or `regex`), and the rule after `--`. An exact, prefix, or wrapper rule takes its tokens. A glob or
  regex rule takes one pattern. The fields are `--message`, `--as-basename`, `--permit-unsafe-env` (repeatable),
  and `--sandbox`. The loader's own checks apply, so `--message` on an allow rule is refused. The limits on each
  field are listed under "Contract for clients".
- Writes go to the project file. `--global` writes `~/.config/cg/approve.yaml`. The project file resolves
  like it does for `cg mcp`, from `CLAUDE_PROJECT_DIR` or else the working directory. `--project-root` overrides
  that, and `--project-config` picks the candidate file names. Every write prints the absolute path it changed.
- A rule's identity is its kind and payload. Adding a rule with the same identity and every field the same
  changes nothing and reports `unchanged`. The `permit_unsafe_envs` list is compared in order, so `[A, B]` and
  `[B, A]` differ. Adding one that differs in any other field is refused. `--replace`
  swaps every such entry in one write and reports `replaced`. `rm` removes every entry with that kind and payload
  from that section of that file, and ignores the other rule flags. When none matches, it exits 1 and says where
  the rule exists instead. Built-in rules are compiled in and cannot be removed.
- Text output quotes a token that is empty or holds a space, comma, bracket, or quote, so `["git status"]` and
  `[git, status]` read differently. `add` refuses an empty token.
- Rule warnings, such as a wrapper rule ending on a bare flag, print on stderr. They do not change the exit code.
- A running `cg mcp` never adopts a change. Restart or reconnect it. The text output says so after a write.
- `-o json` prints each result as JSON on stdout. A refused write prints a JSON object with an `error` field
  whose `code` is `conflict`, `not_found`, `lock_timeout`, `invalid`, or `failed`. Exit codes: 0 success, 1 a refused or
  failed change, 2 a bad invocation or a rules file that does not load.
- In the JSON of `add` and `rm`, `count` is the number of existing entries the write touched. It is 0 for
  `added` and `unchanged`, the number of entries swapped out for `replaced`, and the number deleted for `removed`.
  An `add` that reports `added` has count 0 even though it wrote one entry.

### Contract for clients

A client that drives `cg rule` or reads a refusal from `cg_run` or `cg_run_many` can depend on what follows. The
version rule is the same for both surfaces. A change that renames or removes a field, a state, a section, a layer
label, or a reason code is breaking, and bumps `version`. A field added to an object does not bump it. A reason code
added to the list does not bump it either. A client ignores fields it does not know. It treats a reason code it does
not know as a refusal it cannot classify.

`cg rule -o json` payloads carry `"version": 1` as their first field. The version covers the three payloads, the
`files` and `elsewhere` objects inside them, and the flags that `add` and `rm` take.

How a client invokes the tool. Run `cg rule ...`, or `rt cg rule ...` under the multicall binary. A client whose
working directory may differ from the session's project always passes `--project-root DIR`, since the project file
is otherwise resolved from `CLAUDE_PROJECT_DIR` or the working directory. Pass `-o json`.

How a rule object maps to argv. The template is:

```
cg rule add|rm SECTION --kind KIND [--global] [FLAGS] -- TOKENS...
```

- `SECTION` is `deny`, `allow`, or `restrict`. It is the `section` of a listed rule.
- `--kind` is required and takes the `kind` of the rule object.
- After `--` come the `tokens` of an exact, prefix, or wrapper rule, one argument each. For a glob or regex rule
  the one argument is the `pattern`. Everything after `--` is rule payload, so a token that starts with `-` is safe.
- `message` maps to `--message`. `as_basename: true` maps to `--as-basename`. Each entry of `permit_unsafe_envs`
  maps to one `--permit-unsafe-env NAME`. `sandbox` maps to `--sandbox`. A field that is absent is not passed.
- `--global` is passed when the entry's `layer` is `global`. A `project` layer passes nothing. The `builtin` layer
  cannot be written.
- The store rejects a rule whose fields the section does not take. Each case is `invalid`, and nothing is written.
  - `--message` is valid on `deny` and `restrict`. It is refused on `allow`.
  - `--permit-unsafe-env` is valid on `allow` only.
  - `--sandbox` is valid on an `allow` rule of kind `exact`, `prefix`, `glob`, or `regex`. It is refused on `deny`,
    on `restrict`, and on a `wrapper`. The name must be defined under `sandboxes` in the target file, which must be
    `version: 2` or later. A rule with `--sandbox` cannot permit a variable that starts with `DYLD_`.
  - `--as-basename` is valid on `glob` and `regex` rules only, in any section. It is refused on `exact`, `prefix`,
    and `wrapper`, where the first token's shape already picks the form.
  - `--kind wrapper` is valid in `allow` only.
  - An `allow` rule's first token must not start with `-`.
  - A token of an `exact`, `prefix`, or `wrapper` rule must not be empty.
  - A `wrapper` rule must pass the checks under "Programs with a required shape". One that names a guarded
    program needs a target file at `version: 3`. A new file that `add` creates for it declares that version.
- `rm` accepts the same flags and ignores all but `--kind`, the payload, and `--global`, because a rule's identity
  is its kind and payload.
- `add --replace` swaps every existing entry that has the same kind and payload but other fields.

The payloads:

- `ls` prints `version`, `project_root`, `paths` (`global` and `project`, the files that `add` and `rm` write),
  `files`, and `rules`. Each entry of `files` has `layer`, `path`, and `state`, which is `loaded`, `absent`, or
  `shadowed`. Each entry of `rules` has `layer` (`builtin`, `global`, or `project`), `section` (`deny`, `allow`, or
  `restrict`), and `rule`.
- A `rule` object has `kind` (`exact`, `prefix`, `wrapper`, `glob`, or `regex`). It has `tokens` for the first
  three kinds and `pattern` for the other two. It has `message`, `as_basename`, `permit_unsafe_envs`, and `sandbox`
  when set. Its fields are the ones `add` and `rm` take.
- `add` and `rm` print `version`, `outcome` (`added`, `unchanged`, `replaced`, or `removed`), `layer`, `section`,
  `path`, `rule`, `count`, `restart_required`, and `warnings` when there are any. `path` is the absolute path of
  the file the write targeted. `restart_required` is false only for `unchanged`. A running `cg mcp` adopts a
  change only after a restart or reconnect.
- A refused write prints `version`, `error` (`code` and `message`), `layer`, `section`, `path`, and `rule`. `path`
  is always present. It is the absolute path of the file the write targeted, even when the file does not exist or
  the rule never reached it. A refusal adds `existing`, a rule object, for `conflict`, and `elsewhere`, a list of
  `layer` and `section`, for `not_found`.
- The `error.code` is one of five values. A client treats a code it does not know as a failure to show.
  - `conflict` means the same kind and payload exists with other fields. `existing` holds the first such entry.
    Calling again with `--replace` swaps every such entry for the new rule.
  - `not_found` means `rm` matched nothing in that section of that file. `elsewhere` lists where the same kind and
    payload exist. An entry with layer `builtin` means the rule is compiled in and cannot be removed. Any other
    entry says which layer and section to aim at instead.
  - `invalid` means the rule itself is rejected for its content, such as `message` on an allow rule, an empty
    token, a field the section does not take, or a `sandbox` the file does not define. The same call fails again.
    The rule must change.
  - `lock_timeout` means another process held the rules file lock. The same call can be retried.
  - `failed` means any other failure, such as an I/O error. Show the
    `message`.
- Exit 0 is success. Exit 1 is a refused or failed change, and its JSON is on stdout. Exit 2 is a bad invocation or
  a rules file that does not load. It prints no JSON and carries no version. Its text is on stderr, and stdout is
  empty, even under `-o json`.
- A client reads stdout as JSON only after an exit of 0 or 1. Any other outcome is not a JSON answer, and the client
  shows stderr. That includes a `cg` build that has no `cg rule`. Such a build fails before it prints JSON, with
  empty stdout and a non-zero exit. Its stderr holds a usage error, such as `unknown command "rule"`, or `unknown
  flag` or `unknown shorthand flag` for a flag it does not know. This build has no such outcome to show, so the
  exit code of an older build is not part of the contract. The current build's usage errors are the exit 2 above.

Every refusal that `cg_run` and `cg_run_many` return ends with one more line, the trailer. The line starts with
`cg-refusal: ` and holds one line of JSON. It is the last line of the error text. A client reads the last line only.
Text above it can hold a line with the same prefix, such as a rule's `message`, so a client must not search for one.

```
cg_run refused: command was declined at the approval prompt
cg-refusal: {"version":1,"reason":"declined","argv":["echo","hi"],"argvs":[["echo","hi"]]}
```

- `version` is 1. It has its own number, apart from the `cg rule` payloads. The version rule above applies to it.
- `argv` is the first refused command and `argvs` lists every refused command in command order. `argv` is always
  the first entry of `argvs`, and `argvs` is never empty. An entry can itself be an empty array. An `internal`
  refusal for a call that holds no commands carries `"argv":[]` and `"argvs":[[]]`. A client ignores an empty entry. A command is the one the caller typed, even when a wrapper
  rule peeled an inner command out of it. A pool that is refused for one command lists that command alone.
- Quotes, newlines, and U+2028 inside an argument are escaped, so the trailer stays on one line. A byte that is not
  valid UTF-8 becomes U+FFFD. A long argument appears whole, and appears twice, in `argv` and in `argvs`.
- `reason` is one of these codes. A client treats a code it does not know as a refusal it cannot classify.
  - `declined` means the user declined or cancelled an approval prompt. `argvs` lists the declined commands. The text
    above the trailer tells the two apart. A cancelled prompt reads as dismissed without an answer, since the user
    may be away rather than saying no. In a task, a decline beside a prompt that has no
    answer yet also ends the call as `declined`. `argvs` lists the declined commands, and the text names the commands
    left unanswered.
  - `deny` means a deny rule matched.
  - `restrict` means a restrict rule matched and no allow rule did.
  - `unsafe_env` means the env override sets a variable that no rule permits.
  - `no_prompt` means a command needs approval and the client cannot prompt. `argvs` lists the commands that need it.
  - `sandbox` means the sandbox that a rule names cannot be applied.
  - `sandbox_declined` means the user would not let a command run without its sandbox, and no plain command was
    declined. When a call has both kinds of decline, the code is `declined` and `argvs` lists the plain ones.
  - `stale` means an approval no longer describes the call. The nonce is unknown or expired, the call or the rules
    changed, or a client on the synchronous flow left a prompt unanswered. Call the tool again to be prompted afresh.
    On the synchronous flow, when one prompt is unanswered and another was declined, the refusal is `stale`, and the
    declined commands appear in neither its text nor its `argvs`. In a task that case is `declined`.
  - `unanswered` means the user did not answer an approval task by its deadline, and nothing ran. `argvs` lists the
    commands that had no answer. Unlike `stale`, it never invites a retry. The text says to ask the user before calling
    again, since a user who is away would only get the same prompt stacked. It is not a decline.
  - `tie` means equally specific allow rules disagree about the command.
  - `internal` means cg failed. It is never a statement about the command.
- A task delivers its refusal as the task's result. The refusal reaches the model as a task notification, and it may not
  reach a `tool.call` hook. Under Claude Code 2.1.354, observed on 2026-12-21, a stand-in `tool.call` hook saw only
  Claude Code's text that the call started a server-side task, and never the task's result. The real mod was not run.
- An error that is not a refusal has no trailer. That covers a bad argument, a failure after the command was
  allowed, a result that reports a start error, the errors of `cg_check` and the verdict text it returns, and a
  protocol error from a failed prompt.

The session layer. `cg_check`'s `matches[].layer` can be `session`. A live verdict that a session rule is behind carries
`session_layer`, one sentence that says the rule ends on `/clear`, on a restart, and on a client reconnect. The restart
verdict holds no session rule, and neither does the rules file's `tests:` section. `cg_info` has a `session_layer`
object with `layer`, `state` (`available` or `unavailable`), and `rules`, each with a `kind` and its `tokens`. An
unavailable layer says why in `reason` and names the command that prints the hook entry in `hook_command`. `cg rule ls`
and `cg check` never show session rules, since they run with no server.

### Tests

A rules file may carry a `tests:` section. It lists commands and the verdict the file is expected
to give each. It guards an edit: a later change that widens or narrows a rule makes a test fail.
A file of any version takes it. Nothing writes the section but you.

`tests` is a reserved top-level key. The server accepts any value under it and validates none at
load. A `version: 1` file ignores unknown top-level keys, so a cg that predates the section still
loads such a file and enforces its rules.

```yaml
tests:
  - command: [go, test, ./...]
    expect: run
    sandbox: go
  - shell: git status && git diff
    expect: run
  - command: [git, push]
    expect: refuse
  - command: [./scripts/release]
    cwd: tools
    env: {CI: "1"}
    expect: prompt
```

- An entry has `command`, an argv list, or `shell`, a string that is parsed as Bash. It has `expect`,
  one of `run`, `refuse`, or `prompt`. It may also have `cwd`, `env`, and `sandbox`.
- `cwd` is the working directory the command resolves against. An omitted one is the project root,
  and a relative one joins the project root, so a test gives the same answer from any directory. A
  leading `~` expands. `env` is checked for dangerous variables, as `cg check --env` does.
- A test is judged on its own file plus the built-in denies, under that file's own `mode`. The other
  file never decides it, so a committed test passes for a teammate and in CI. The decision is the
  one `cg_run` makes. A refusal because a sandbox cannot be applied never counts as `expect: refuse`.
  That includes a refusal made to keep a wrapped command from running outside its sandbox.
- When the merged rules on this machine decide differently, the test still passes or fails on its own
  file. Its result carries a note that names the cause, such as the global file's mode or a rule in
  the global file.
- A test that names no `sandbox` fails when the command runs under one. Name the sandbox the rule
  selects. A test that names a different sandbox fails too.
  A `sandbox` on a test that expects `refuse` or `prompt` is ignored.
- A test is skipped, with the reason, when a sandbox with the matching name cannot be settled here.
  That is a sandbox defined only in the other file, a platform with no block for it, cg running
  inside another sandbox, a profile whose probe did not say it applies, an executable that did not
  resolve, or a profile that `cg_check` did not check because the rules would not load. A skipped
  test never changes the exit code.
- A `shell` test judges every command the string runs and compares only the aggregate: any refusal
  refuses, else any prompt prompts, else it runs. A string of one command is judged as a `command`.
  A string over 4,096 bytes is an error and is never parsed. A `sandbox` on a string that runs more
  than one command is an error. When the aggregate is `run`
  and a command's sandbox cannot be applied here, the test is skipped and names that command. A
  string of several commands never compares sandbox names, so it cannot catch a rule that gains or
  loses a sandbox. Write a `command` test with `sandbox` for that.
- A command resolves through the host's `PATH`, as the gate does. Use an absolute first token when
  a test needs one resolution.
- `cg lint` runs the tests of each readable file on its own, and exits 1 when a verdict does not
  match or an entry is malformed. It names the test, the expected verdict, and the actual one. With
  `-o json`, each layer has a `tests` field with its counts, its problems, and a result for each
  entry.
- `cg_check` reports the tests of the project file or candidate it evaluates. It judges at most 100
  entries per call, and skips a `shell` string that runs more than 20 commands. It cuts each text
  field it echoes back at 200 bytes, marked with `…`, and keeps the `line`.
  It reads no profile
  beyond what the restart verdict already checked. When the restart side is `not_evaluated`, no test
  is judged. A project file outside the project tree has its tests counted and not judged.
- `cg mcp` never runs the tests and never validates the section. A failing or malformed test does not
  stop the server or change a rule. Remember keeps the section when it writes the project file.

### Editor schema

`cg schema` prints a JSON Schema, draft-07, for the rules files. An editor that runs
`yaml-language-server` can use it to complete keys, show their descriptions, and mark mistakes.
One schema covers the global file and the project files, at versions 1, 2, and 3.

For the global file, save the schema beside it:

```sh
cg schema > ~/.config/cg/cg-rules.schema.json
```

Then make this the first line of `~/.config/cg/approve.yaml`. The path is relative to that file:

```yaml
# yaml-language-server: $schema=cg-rules.schema.json
```

Run `cg schema` again after you upgrade cg. Until you do, the editor can mark a key that the new
cg added as a mistake.

A project file that others share cannot name a path on your machine. Use the URL of the copy in
the rt repository:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/ripta/rt/main/schemas/cg-rules.schema.json
```

That copy follows the `main` branch, so it can be newer than your cg. The editor then accepts a
key or a version that your cg does not know. `cg lint` checks the file against the cg you have
installed.

cg never adds the comment and never reads it. Do not use a `$schema:` key in its place. A file at
version 2 or later rejects that key, and `cg lint` warns about it in a version 1 file.

A file with no marks in the editor can still fail to load, or fail `cg lint`. Run `cg lint` before
you rely on it. It also runs the `tests:` section, where the schema checks only the form of each
entry.

Only `cg lint` finds these:

- Rules
  - A wrapper that runs a command in a way cg cannot check.
  - A wrapper on a guarded program below version 3.
  - An invalid regular expression.
  - A `~user` path that does not resolve. In a profile path, cg checks this on macOS only.
  - An allow rule whose first token is `-0`, or follows a null and starts with a dash.
  - A null entry before a rule.
- Sandboxes
  - A sandbox name that no file defines.
  - A null as the name of a sandbox with a seatbelt block.
  - A relative profile path in the global file.
  - A profile that is null or has no value. cg finds a null one on macOS only.
  - A Seatbelt profile that cg cannot read or compile. cg checks this on macOS only.
  - A Seatbelt profile and params too large to pass to `sandbox-exec`. cg checks this on macOS only.
  - A proxy URL that has a scheme and a host and still does not parse.
  - A date as a `params` value. Quote it.
  - A `!!binary` params key that decodes to a name cg refuses. Such a name is reserved, is empty,
    or holds `=`.
  - A null as a `params` key. A key written as `~` or `null` is one. Quote it to use it as a name.
- Tests
  - A shell test that does not parse.
  - A shell test that holds no command.
  - A shell test over 4096 bytes but not over 4096 characters.
  - A test with `sandbox` whose shell string runs several commands.
  - A `cwd`, `sandbox`, or `shell` in a test with no value.
- YAML forms
  - A duplicate key. cg does not check for one among the keys of a test entry.
  - An alias where cg needs the value written out. Examples are a whole rule, a section, a test
    entry, and a `profile`.
  - An alias as a mapping key.
  - Aliases that contain themselves or expand too far.
  - A null, an inline mapping, or a second `<<` under a `<<` key, where cg refuses it.

The schema is stricter than cg in two places. cg loads a file with either one:

- An unknown key in a version 1 file. cg ignores the key, so a misspelled `mesage:` has no effect.
  `cg lint` warns about it.
- A malformed `tests:` section. It never stops the server, but `cg lint` reports it.

The schema is for a file that holds one document, no merge keys, and no `!!binary` values. cg
reads only the first document, and an editor may mark a second document. The schema also marks a
merge key in a version 1 file, when the key sits in a rule or at the top of the file. cg accepts
it, and `cg lint` does not warn about the merge key itself. cg decodes a `!!binary` value, and
an editor may mark it.
<!-- cg-rules:end -->


`enc`
----

```
go install github.com/ripta/rt/cmd/enc@latest
```

Encode and decode strings using various encodings:

* `a85` for ascii85;
* `b32` for base32 (RFC 4848 standard encoding, `ABCDEFGHIJKLMNOPQRSTUVWXYZ234567`);
* `b32c` for base32 with Crockford's alphabet (`0123456789ABCDEFGHJKMNPQRSTVWXYZ`);
* `b58` for base58;
* `b64` for base64 (RFC 4648 standard encoding, `ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/`);
* `hex` for lowercase hexadecimal;
* `url` for URL escape/unescape; and
* `varsel` for encoding raw bytes into Unicode variation selectors (VS-1 to VS-256).


`hs`
----

```
go install github.com/ripta/rt/cmd/hs@latest
```

Hash the input and print the resulting hash in binary bytes. Run with `-h` to
see the list of supported hash functions that are compiled into the binary,
which is approximately:

* `sha1` for SHA-1;
* `sha224` for SHA-224;
* `sha256` for SHA-256;
* `sha3` for SHA-3/512;
* `sha384` for SHA-384; and
* `sha512` for SHA-512.

To output hexadecimal, pipe the output to `enc hex`. My knowledge graph uses a
different representation for hashes, so it's useful to me to not have the hex
representation.

```
❯ head -n 2 hamlet.txt
To be, or not to be: that is the question:
Whether 'tis nobler in the mind to suffer

❯ cat hamlet.txt | hs sha256 | enc hex
e26671d53d74b6751373ad34768580af77847aa1513203d9a06c292617ab5c4b%

❯ cat hamlet.txt | hs sha256 | enc base64
4mZx1T10tnUTc600doWAr3eEeqFRMgPZoGwpJherXEs=%
```

(ICYDK, that `%` at the end is zsh's `PROMPT_EOL_MARK`.)


`grpcto`
--------

```
go install github.com/ripta/rt/cmd/grpcto@latest
```

Frame and unframe raw bytes in a gRPC envelope. For example, assuming a proto
message crafted using either `toto` (included in this repo) or `protoc
--encode` (the official protobuf compiler), you can frame the message using:

```
echo 'hello:"world"' \
    | protoc --encode foo.bar.v1.Thing ./thing.proto \
    | grpcto frame > message.raw
```

where the resulting `message.raw` can be sent directly to a running gRPC
service using `curl`:

```
curl -X POST --data-binary @message.raw -o response.raw -H 'content-type: application/grpc' --raw https://localhost:8443/foo.bar.v1.Thinger/Thing
```

and the `response.raw` can be unframed and decoded using `protoc`:

```
cat response.raw \
    | grpcto unframe \
    | protoc --decode_raw
```

`lipsum`
--------

Generate some placeholder text, beyond just `lorem ipsum`. It also does some
optional rate-limiting, printing one word at a time.

```
go install github.com/ripta/rt/cmd/lipsum@latest
```

`place`
------

Talk to macOS Location Services from the command line.

```
go install github.com/ripta/rt/cmd/place@latest
```

Query as plaintext:

```
❯ place
Latitude: 34.009414
Longitude: -118.162233
Accuracy: 45.751999
Last observed: 2022-02-02T21:24:40-08:00
```

or as JSON by giving `-j` or `--json`.

`streamdiff`
------------

Helps you pick out field changes off a stream of JSON.

```
go install github.com/ripta/rt/cmd/streamdiff@latest
```

It's technically usable  on any stream as long as the format is one JSON per
line.

It's convenient for viewing Kubernetes resource changes over time.

For example, you can start a watch (`-w`) on pods (`kubectl get pods`) and
pipe it to streamdiff. Most fields won't be printed, except when they change.
Consider this output:

```
❯ kubectl get pods -o json -w | streamdiff
T+23s Pod:pomerium-cache-6c9f84b747-cr2rx
  (1/2): spec.nodeName \ -> gke-vqjp-preemptible-065-38c45f41-wtnb
  (2/2): status.conditions \ -> [map[lastProbeTime:<nil> lastTransitionTime:2023-06-22T06:27:43Z status:True type:PodScheduled]]

T+24s Pod:pomerium-cache-6c9f84b747-cr2rx
  (1/6): status.conditions.0 \ -> map[lastProbeTime:<nil> lastTransitionTime:2023-06-22T06:27:43Z status:True type:Initialized]
  (2/6): status.conditions.1 \ -> map[lastProbeTime:<nil> lastTransitionTime:2023-06-22T06:27:43Z message:containers with unready status: [cache] reason:ContainersNotReady status:False type:Ready]
  (3/6): status.conditions.2 \ -> map[lastProbeTime:<nil> lastTransitionTime:2023-06-22T06:27:43Z message:containers with unready status: [cache] reason:ContainersNotReady status:False type:ContainersReady]
  (4/6): status.startTime \ -> 2023-06-22T06:27:43Z
  (5/6): status.containerStatuses \ -> [map[image:us.gcr.io/dc-02/gke-vqjp/pomerium-cache:v1.0.23.1390 imageID: lastState:map[] name:cache ready:false restartCount:0 started:false state:map[waiting:map[reason:ContainerCreating]]]]
  (6/6): status.hostIP \ -> 10.52.0.34

T+26s Pod:pomerium-cache-6c9f84b747-cr2rx
  (1/8): status.containerStatuses.0.ready false -> true
  (2/8): status.containerStatuses.0.started false -> true
  (3/8): status.containerStatuses.0.state.waiting map[reason:ContainerCreating] -> \
  (4/8): status.containerStatuses.0.state.running \ -> map[startedAt:2023-06-22T06:27:46Z]
  (5/8): status.containerStatuses.0.containerID \ -> containerd://293972feb5b498c80a585137299990c77f44ea46d6236432aba08e72108c35dc
  (6/8): status.phase Pending -> Running
  (7/8): status.podIP \ -> 10.53.1.92
  (8/8): status.podIPs \ -> [map[ip:10.53.1.92]]
```

While there is still some noise, it clearly shows when the pod was assigned to
a node, when the pod finished initializing, and when it changed phases from
Pending to Running.

In addition to a running log (as above), you can also run `streamdiff -i`,
which updates status on the same line instead of printing a new line for
every resource update. YMMV.

```
❯ kubectl get nodes -o json -w | streamdiff -i
\ Node:gke-vqjp-ondemand-370-504f82ce-r0d8	status.conditions.0.{type: FrequentContainerdRestart; status: True -> False} 
\ Node:gke-vqjp-preemptible-065-38c45f41-kvjd	status.conditions.0.lastHeartbeatTime: 2023-06-22T06:44:18Z -> 2023-06-22T06:49:19Z
| Node:gke-vqjp-preemptible-065-38c45f41-pklf	status.conditions.0.lastHeartbeatTime: 2023-06-22T06:44:15Z -> 2023-06-22T06:49:16Z
/ Node:gke-vqjp-preemptible-065-38c45f41-wtnb	status.conditions.0.lastHeartbeatTime: 2023-06-22T06:45:05Z -> 2023-06-22T06:50:11Z
```


`structfiles` (`sf`)
--------------------

Proof of concept tool to examine and compare a pile of structured files (e.g.,
Kubernetes manifests) strewn across multiple directories or files, with any
number of documents per file.

Supports YAML, JSON, TOML, HCLv2, GOB, CSV, MessagePack, and EDN as input and
output, with some caveats:

- HCLv2 output is experimental, due to the way that HCLv2 is schema-driven and
  the lack of a way to represent the schema in structfiles.
- CSV does not support nested maps. CSV treats each row as a separate document.
  The first row of a CSV file is assumed to be the header.
- YAML, JSON, and GOB support multiple documents in one stream.
- EDN decoding forces stringification of map keys, and does not yet support the
  entire EDN spec, e.g., `{:foo #{a 2}}` still trips up the converter.
- Logfmt does not support nested maps. Each log line is treated as a separate 
  document.

Resulting diff currently only in unified diff of YAML (see example).

```
go install github.com/ripta/rt/cmd/sf@latest
```

For a list of supported formats and format-specific options, run `sf formats`:

```
FORMAT    EXTENSIONS      INPUT   OPTIONS      OUTPUT   OPTIONS
csv       .csv            yes     sep:string   yes      sep:string
edn       .edn            yes     -            yes      indent:int prefix:string
gob       .gob            yes     -            yes      -
hcl2      .hcl            yes     -            yes      -
json      .json           yes     -            yes      indent:int no_indent:bool
logfmt    .logfmt         yes     -            yes      -
msgpack   .mpk .msgpack   yes     -            yes      -
toml      .toml           yes     -            yes      indent:int
yaml      .yml .yaml      yes     -            yes      indent:int
```

The simplest subcommand is `eval`, which reads one or more files and prints
the data back out, like a pretty-printer. The default format is JSON with
an indentation of 2 spaces.

```
❯ cat $dangit
{"foo":
"bar"}

❯ sf eval $dangit
{
  "foo": "bar"
}

❯ sf eval -f json $dangit
{
  "foo": "bar"
}

❯ sf eval -f json -o no_indent=true $dangit
{"foo":"bar"}
```

Of course, you can use it to convert between formats by specifying the desired
output format:

```
❯ cat $nabbit
{"foo":[1,2,"bar"]}

❯ sf eval -f toml $nabbit
foo = [1.0, 2.0, "bar"]

❯ rt sf eval -f hcl2 $nabbit
foo = [1, 2, "bar"]
```

Some formats may expect different shape data though:

```
❯ rt sf eval -f csv $nabbit
Error: interface conversion: interface {} is []interface {}, not string
```

As a special case, you can also read from STDIN by specifying `stdin://` (or `-`),
which assumes JSON or YAML. To optionally control the format parser, use `stdin://FORMAT`.

```
❯ mj foo=bar | sf eval -f yaml -
---
foo: bar

❯ mj foo=bar | sf eval -f yaml stdin://json
---
foo: bar

❯ generate-gob | sf eval -f json stdin://gob
{"vals":[1,2,3]}
```

For a more advanced example, compare two directories of Kubernetes manifests
containing all-in-one  manifests (`foo_aio`) and one-resource-per-file
(`foo_each`), using `-k`:

```
❯ sf diff -k ./samples/manifests/foo_aio ./samples/manifests/foo_each
--- ./samples/manifests/foo_aio
+++ ./samples/manifests/foo_each
@@ -25,7 +25,7 @@
             "name": "web",
             "ports": [
               {
-                "containerPort": 80
+                "containerPort": 8080
               }
             ]
           }
@@ -60,7 +60,7 @@
         }
       }
     },
-    "schedule": "*/1 * * * *"
+    "schedule": "* * * * *"
   }
 }
 {
@@ -73,8 +73,8 @@
   "spec": {
     "ports": [
       {
-        "port": 80,
+        "port": 8080,
-        "targetPort": 80
+        "targetPort": 8080
       }
     ],
     "selector": {
```

You can diff multiple files against one file by using the `::` delimiter. Arguments
before the delimiter are taken as one input, while arguments after are taken as
the second input to the diff:

```
❯ sf diff -k ./samples/manifests/foo_aio :: ./samples/manifests/foo_each/*.yaml
```

You can compare piles of structured files of differing formats and control the
output format being diffed with `-f`

```
❯ sf diff -f json ./samples/configs/yaml_each ./samples/configs/toml
--- ./samples/configs/yaml_each
+++ ./samples/configs/toml
@@ -32,7 +32,7 @@
       "role": "backend"
     }
   },
-  "title": "YAML Example One"
+  "title": "TOML Example One"
 }
 {
   "autoscaling_rules": [
@@ -68,5 +68,5 @@
       "role": "frontend"
     }
   },
-  "title": "YAML Example Two"
+  "title": "TOML Example Two"
 }
```

For tab-delimited output, use the CSV format and set the separator to
tab: `-f csv -o sep=$'\t'`


`toto`
------

Some dynamic protobuf inspection tools.

```
go install github.com/ripta/rt/cmd/toto@latest
```

You can build file descriptor set, and use protoc to inspect it:

```
toto compile samples
cat samples/.file_descriptor_set | protoc --decode_raw
```

Or generate an example protobuf message and dynamically convert it to json:

```
toto sample | toto recode -p samples/.file_descriptor_set -f json samples.data.v1.Envelope
```

The `toto compile` step is necessary, because you can't currently parse proto
files directly in go (or at least, I wasn't able to).

`uni`
-----

Unicode-related stuff.

```
# For a smaller installation, excluding the Unicode Han Database:
go install github.com/ripta/rt/cmd/uni@latest

# To include Unicode Han Database, which adds about 25MB to the binary:
go install -tags unihan github.com/ripta/rt/cmd/uni@latest
```

Size comparison:

```
❯ stat -f '%z %N' uni unihan
 6572386 uni
34410114 unihan
```

List characters:

```
❯ uni list java cecak
U+A981 	ꦁ	[EA A6 81   ]	<M,Mn>	JAVANESE SIGN CECAK
U+A9B3 	꦳	[EA A6 B3   ]	<M,Mn>	JAVANESE SIGN CECAK TELU
```

List characters with fewer details:

```
❯ uni list java cecak -o hexbytes,name
[EA A6 81   ]	JAVANESE SIGN CECAK
[EA A6 B3   ]	JAVANESE SIGN CECAK TELU
```

Show only the aggregate count (`-c`), skipping output (`-o none`):

```
❯ uni list java cecak -o none -c
Matched 2 runes
```

Show only characters in a specific character category, e.g.:

```
# All "Pd" (punctuation, dash)
❯ uni list -C Pd

# All "S" (symbols)
❯ uni list -C S

# All "N" (numbers) that aren't "No" (other)
❯ uni list -C N,!No

# All "Lu" (letters, uppercase) and "Ll" (letters, lowercase)
❯ uni list -C Lu,Ll

# All Cyrillic uppercase and lowercase letters (i.e., excluding modifiers and subscripts)
❯ uni list -C Lu,Ll cyrillic

# All iotified Cyrillic letters not containing 'small'
❯ uni list cyrillic iotified !small
```

Show only characters in a specific script, e.g.:

```
# All Sundanese characters, by codepoint name:
❯ uni list sundanese

# All Sundanese characters, by script name, which needs the --all flag:
❯ uni list -S Sundanese --all
```

Show only certain codepoints by character or codepoint:

```
# All lowercase ASCII characters:
❯ uni list -r a-z

# Uppercase A-G and lowercase a-g ASCII characters:
❯ uni list -r A-G,a-g

# Special characters from colon (codepoint 3A) to at sign (codepoint 40):
❯ uni list -r u+3a-40

# Emojis between 🤤 and 🤗 (order does not matter):
❯ uni list -r 🤤-🤗
❯ uni list -r 🤗-🤤

# Combine filters: emojis between 🤤 and 🤗 whose name includes "hand":
❯ uni list -r 🤤-🤗 hand
```

Don't forget to escape `!` in your shell if necessary.

List all character categories, their names, and counts:

```
❯ uni cats
KEY   NAME                    RUNE COUNT
C     Other                   139751
Cc    Control                 65
Cf    Format                  170
Co    Private Use             137468
[...]
```

List all scripts and counts:

```
❯ uni scripts
NAME                     RUNE COUNT
Adlam                    88
Ahom                     65
Anatolian_Hieroglyphs    583
[...]
```

Describe characters:

```
❯ echo 𝗀𝘨| uni describe
U+1D5C0 𝗀       [F0 9D 97 80]   <L,Ll>  MATHEMATICAL SANS-SERIF SMALL G
U+1D628 𝘨       [F0 9D 98 A8]   <L,Ll>  MATHEMATICAL SANS-SERIF ITALIC SMALL G
U+000A  "\n"    [0A         ]   <C,Cc>  <control>
```

Map characters for fun:

```
❯ echo Hello World | uni map smallcaps
Hᴇʟʟᴏ Wᴏʀʟᴅ

❯ echo Hello World | uni map italics
𝐻𝑒𝑙𝑙𝑜 𝑊𝑜𝑟𝑙𝑑
```

Mapping only swaps each character in place, so `upside-down` does not reorder. Pipe through `rev`, which
ships with macOS and util-linux, to flip the text for real:

```
❯ echo Hello World | uni map upside-down | rev
plɹoM ollǝH
```

Canonically compose runes:

```
❯ echo 감 | uni nfc
감

❯ echo 감 | uni nfd
감
```

Sometimes it may be useful to decompose runes before describing:

```
❯ echo 쭈꾸쭈꾸 | uni d
U+CB48  쭈      [EC AD 88   ]   <L,Lo>  <Hangul Syllable>
U+AFB8  꾸      [EA BE B8   ]   <L,Lo>  <Hangul Syllable>
U+CB48  쭈      [EC AD 88   ]   <L,Lo>  <Hangul Syllable>
U+AFB8  꾸      [EA BE B8   ]   <L,Lo>  <Hangul Syllable>
U+000A  "\n"    [0A         ]   <C,Cc>  <control>

❯ echo 쭈꾸쭈꾸 | uni nfd | uni describe
U+110D  ᄍ      [E1 84 8D   ]   <L,Lo>  HANGUL CHOSEONG SSANGCIEUC
U+116E          [E1 85 AE   ]   <L,Lo>  HANGUL JUNGSEONG U
U+1101  ᄁ      [E1 84 81   ]   <L,Lo>  HANGUL CHOSEONG SSANGKIYEOK
U+116E          [E1 85 AE   ]   <L,Lo>  HANGUL JUNGSEONG U
U+110D  ᄍ      [E1 84 8D   ]   <L,Lo>  HANGUL CHOSEONG SSANGCIEUC
U+116E          [E1 85 AE   ]   <L,Lo>  HANGUL JUNGSEONG U
U+1101  ᄁ      [E1 84 81   ]   <L,Lo>  HANGUL CHOSEONG SSANGKIYEOK
U+116E          [E1 85 AE   ]   <L,Lo>  HANGUL JUNGSEONG U
U+000A  "\n"    [0A         ]   <C,Cc>  <control>
```

Sort input with different collation (`-l`):

```
❯ cat input.txt
Œthelwald
Zeus
Achilles

❯ cat input.txt | uni sort -l en-US
Achilles
Œthelwald
Zeus

❯ cat input.txt | uni sort -l da
Achilles
Zeus
Œthelwald

❯ cat input.txt | uni sort -l da -r
Œthelwald
Zeus
Achilles
```


`yfmt`
------

Reindent YAML while preserving comments.

```
go install github.com/ripta/rt/cmd/yfmt@latest
```

This tool treats comments as nodes and therefore will _not_ preserve comment
indentation. For example:

```
❯ cat in.yaml
# does this work?
foo:
   - 123   # I hope
           # maybe
   - 456

❯ yfmt < in.yaml
# does this work?
foo:
  - 123 # I hope
  # maybe
  - 456
```
