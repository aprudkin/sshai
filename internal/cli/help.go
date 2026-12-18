// internal/cli/help.go
package cli

import (
	"fmt"
	"io"
	"strings"
)

// helpOrder follows the command inventory in cmd/sshai/main.go.
var helpOrder = []string{"run", "local", "verify", "q", "diff", "log", "hosts", "gc", "help"}

// helpSummary is the one-line-each inventory `sshai help` prints with no
// argument. Kept short and hand-written (not reflected off flag.FlagSet)
// so the whole screen stays comfortably under the brief's 400-estimated-
// token budget (see TestHelpDefaultListsEverySubcommandUnderTokenBudget).
var helpSummary = map[string]string{
	"run":    "run [flags] <host...> -- <command>      run a diagnostic over SSH and save evidence",
	"local":  "local [flags] --shell S -- <command>     execute through an explicit local bash or pwsh",
	"verify": "verify <id> [--host H] [--json]          check artifact integrity and command outcome",
	"q":      "q [--budget N] <id> -- <tool> <args...>  run a local tool over a stored artifact",
	"diff":   "diff [--budget N] <id1> <id2>            unified diff between two artifacts",
	"log":    "log [--host H] [--since T] [--grep P]    search the run-log",
	"hosts":  "hosts                                    list known host aliases, detected OS, readonly flag",
	"gc":     "gc [--dry-run]                           prune artifacts per retention policy, or preview",
	"help":   "help [command]                           this screen, or the full reference for one command",
}

// helpDetail is `sshai help <command>`'s full flag reference — the flags
// and semantics Tasks 11-15 actually implemented (run.go, query.go,
// misc.go), written out for an agent to read once rather than reflected
// off flag.FlagSet: the code in those files remains the source of truth,
// and this text is checked against it (see help_test.go's flag-presence
// assertions) rather than generated from it, so drift is caught by a
// failing test instead of silently inheriting flag.FlagSet's own terse
// usage strings.
var helpDetail = map[string]string{
	"run": `sshai run [flags] <host...> -- <command>
sshai run [flags] --body-file <file|-> <host...>

Put all sshai options before the first host; at least one host is required.
Use unique configured SSH aliases matching [A-Za-z0-9._-]+, not starting
with "-" and not equal to "." or "..".
For example: sshai run --body-file check.ps1 windows01
Not:         sshai run windows01 --body-file check.ps1
Use either --body-file or the -- <command> form, not both. In the inline form,
everything after the separator -- is command text, not sshai options.

Use run for authorized non-interactive diagnostics that need bounded or
retained evidence, not as the default SSH command. Fan-out is limited by
--parallel; human results print in host (argv) order, followed by one
aggregate line ("hosts=N ok=X failed=Y transport-errors=Z", with
"setup-errors=N" only when applicable). The command
body is never placed in ssh/scp argv: use "-- <words>" for a short inline
command in sshai's own argv, or --body-file for long, multi-line text or
characters that would need shell escaping ("-" reads stdin instead of a file).

Do not embed secret values in command text or script bodies, or request output
containing them. stdin/body-file keeps body text out of argv, not out of staged
scripts or captured output/artifacts. sshai does not redact user-command output.
Secret input requires a separately authorized, purpose-built workflow,
not an implicit raw-SSH or archived-helper fallback.
On hosts marked readonly, command text is screened by a heuristic allowlist.
This is not a shell parser, a sandbox, or proof that an allowed command
cannot change remote state. Use remote permissions to enforce access.

Saved results use a compact passport, not raw output: a status line carrying
exactly one of exit=N, setup-error=R, or transport-error=R, then "file=<path>" pointing
at the captured result on disk, then either the full captured body (when
it fits the budget) or a suffix of its last 3 lines ("tail3:"). The body
preview is bounded to 4 bytes per budget token, clipping at UTF-8 boundaries;
framing and the "preview omitted" query notice add at most 80 bytes, excluding
the status/path metadata and final newline. Preview omission does not change
the retained artifact or imply truncated=1. Recognized SSH failures
store only a safe canonical diagnostic in that artifact; raw SSH error text
is never exposed. Only captured output up to the configured stream cap is
retained; output beyond that cap is discarded and marked truncated=1.
Query the file locally with ` + "`sshai q`" + ` or your own tools.

Unix control sockets normally use <SSHAI_ROOT>/cm. Paths that cannot safely
fit use a private, user/root-scoped /tmp/sshai-cm-<hash> directory instead;
artifact/state storage, routing, and host-key policy are unchanged.
Unavailable socket directories report a canonical transport diagnostic.
Windows clients continue to omit Unix connection-sharing options.

Saved transport/setup failures add failure-phase=probe|stage|exec and
remote-completion=not_started|unknown to the status line (JSON fields
failure_phase and remote_completion, also in follow completed outcomes).
probe covers discovery/setup; stage covers Windows script upload;
exec covers the execution boundary, including deadline expiry before dispatch.
not_started means this invocation did not dispatch user-body execution;
unknown means execution was attempted but completion is unconfirmed.
Probe/setup and stage failures are not_started. An exec failure is unknown
unless the deadline expired before dispatch. These fields do not diagnose the
root cause or prove cancellation. Check actual remote state before replaying side effects.
Normal command results, local runs and older records omit the fields.
Missing fields are not evidence that the body did not run.

Flags:
  --body-file FILE   read the command body from FILE ("-" for stdin)
                      instead of the "-- command" form
  --posix-shell PATH select the Linux interpreter, for example /bin/ash
                      on OpenWrt. Bash remains the default when omitted;
                      Windows hosts are unaffected
  --powershell-host HOST
                      require a Windows target and "pwsh" (PowerShell 7) or
                      "windows-powershell" (Windows PowerShell 5.1).
                      Unix facts, including cached facts, cause setup_failure
                      in JSON v2 (failure_phase=probe, remote_completion=not_started);
                      the body is not sent to Bash or any other shell.
                      When omitted on Windows, prefer PowerShell 7 and fall
                      back to 5.1 if unavailable. An explicit selection does
                      not change later automatic selection
  --no-shell-state    on Linux (Bash or POSIX) and Windows (PowerShell 7 or 5.1),
                      skip cwd/env replay and capture, including baseline
                      reads/writes. Leave existing snapshots unchanged,
                      even on failure. macOS detected as Darwin uses the same
                      Bash/POSIX path: the Unix host fact is stored as OS=linux.
                      Not accepted by sshai local
  --parallel N        maximum simultaneous hosts in this invocation (default 5,
                      minimum 1). Queuing does not consume a host's --timeout
  --accept-new-host-key HOST
                      only after direct user authorization for this exact
                      alias: add a previously unknown key for HOST, while
                      still refusing changed known keys. HOST must occur
                      exactly once in this invocation; a newly added key's
                      algorithm and SHA256 fingerprint are returned
  --proxy-jump none   disable the configured ProxyJump for this invocation
                      only. ssh_config is not modified; omitting the flag
                      preserves the configured route
  --delta             compare only successful, complete, retained text snapshots
                      with the same host, context, command body, known interpreter
                      and known shell-state mode. Legacy history may be ineligible.
                      Without a comparable baseline show this run's own result.
                      The new artifact is stored either way. Large differing
                      snapshots get a limit notice instead of a unified diff
  --budget N          output budget in tokens (~bytes/4); default from
                      config (factory default 500).
                      Fan-out divides this across hosts, floored at
                      100 tokens/host
  --timeout N         per-host budget in seconds; default from config timeout_sec
                      (factory default 60). Starts before cached facts are
                      loaded, after local policy/selector validation; covers
                      probing/setup, script staging, execution and output
                      draining to EOF, even after SSH exits.
                      Each later step gets only the remaining time; fan-out
                      hosts have independent budgets. --follow does not
                      extend it. Timeout reports transport-error=timeout,
                      not guaranteed remote cancellation. Local SSH/SCP
                      pipe cleanup allows up to 100ms extra plus scheduling;
                      result persistence/publication is outside this budget
  --ctx NAME          named state context: cwd and env persist per
                      (host, ctx) between calls; default $SSHAI_CTX or
                      "default"
  --result-format FORMAT  "human" (default), "json" (schema_version=v1),
                          or "json-v2" (schema_version=v2). JSON uses one stdout
                          envelope without human previews. V1 runs describes saved
                          artifacts; unsaved outcomes are not rows. V2 has a
                          batch_id, summary and one runs entry per target in input
                          order, even without an artifact. V2 status is success,
                          remote_nonzero, transport_failure, setup_failure,
                          policy_denied or internal_failure. exit is the actual
                          command exit or null; interpreter is bash, a POSIX
                          selector, pwsh, windows-powershell, or "" when unknown.
                          Saved results include artifact details; check status
                          before treating a saved artifact as a successful run
  --result-out FILE       with json or json-v2: atomically publish the stdout
                          envelope to a private file (mode 0600). Existing
                          regular files are replaced; symlinks and other
                          non-regular paths are refused. Failed side-file
                          publication leaves stdout available and exits 96
  --follow                for exactly one host, write ephemeral live JSONL v1
                          events to stderr. Output is combined UTF-8, capped at
                          64 KiB/256 lines and 4 KiB per raw data payload, with
                          at most one output event per 100ms. Final stdout and
                          --result-out remain unchanged
                          and are written only on completion
  --follow-interval N     heartbeat interval in seconds while following;
                          default 10, minimum 1, requires --follow


Shell state is enabled by default for compatibility. If a saved cwd cannot be
restored, the remote wrapper reports the failure and exits 1 before running
the body, leaving the previous snapshot unchanged. Restore the directory or
choose a fresh context. If capture of new state fails after the command runs,
the wrapper reports it and retains the old snapshot and the command exit.
A fresh --ctx separates replay state; it is not a capture opt-out.
--no-shell-state prevents capture/replay, but the child still inherits the
OS/session environment and can read it. Set required cwd explicitly in the body.
This is not environment isolation, secret delivery, output redaction, or
diskless execution: artifacts, history, discovery/facts and staging remain.
Each PowerShell run uses a unique staged script that attempts to remove itself
on exit. A script that never starts, cannot be parsed, or is forcibly stopped
may leave files behind. Local gc does not clean remote files.
Results/metadata add shell_state_mode=none|stateful (JSON string); passports/log
use shell-state=none|stateful. Old records without mode evidence remain unknown.
On pre-dispatch failures mode is the selected contract, not proof the body ran.
PowerShell 7 testing does not verify Windows PowerShell 5.1.

Long-running example (replace web01 and long-running-check with an authorized
alias and command expected to take about four minutes):
  sshai run --timeout 300 --follow --follow-interval 5 web01 -- long-running-check

The agent harness's shell-tool timeout is a separate outer deadline. Increasing
it does not change sshai's --timeout or configured default. Set it separately
with room for the whole CLI operation: initialization, the per-host budget,
local cleanup and result persistence/publication. For this example, 330 seconds
leaves 30 seconds of local-overhead headroom, not a guarantee for slow local I/O.
Do not set both deadlines equal; choose finite task-appropriate limits before
execution, not automatic increases or retries after a timeout. If the harness
stops waiting first, the final passport or JSON result may be missing; that does
not establish the remote outcome or guarantee cancellation.
--follow does not extend or reset --timeout. --follow-interval only changes
heartbeat frequency: heartbeats show elapsed time, not application progress.
Live previews are non-authoritative; assess the final result and retained artifact.

A single ordinary command result mirrors the remote command's exit code.
Fan-out uses a batch exit, not the exit of every host; inspect each result.
Reserved: 96 usage or internal error, 97 policy denied (host marked readonly,
command not on the allowlist), 98 transport error (delivery or observation
failed; execution may have occurred), 99 remote setup error (for example,
a Unix target with an explicit PowerShell host or failed PowerShell setup).
A genuine remote
exit of 96/97/98/99 is never confused with these: the status line's exit=N,
setup-error=R, or transport-error=R is the source of truth, not the process
exit code alone.
`,
	"local": `sshai local [flags] --shell <bash|pwsh> -- <command>
sshai local [flags] --shell <bash|pwsh> --body-file <file|->

Execute arbitrary code through the explicitly selected interpreter on the
machine running sshai. This is not SSH, a remote fallback, an authorization
layer, or a security sandbox. Only the direct interpreter process is stopped
on timeout or output overflow; cross-platform descendant-process cleanup is
outside this command's contract.

The body never enters interpreter argv. Bash runs as "bash -s" with the
wrapped body on stdin. PowerShell runs only "pwsh -NoProfile -File" with a
private temporary script; there is no Windows PowerShell 5.1 fallback.
Do not embed secret values in command text or script bodies, or request output
containing them. stdin/body-file keeps body text out of argv, not out of temporary
scripts or captured output/artifacts. sshai does not redact user-command output.
Secret input requires a separately authorized, purpose-built workflow,
not an implicit raw-SSH or archived-helper fallback.

Results use the same bounded artifacts, passports, JSON v1 envelope, state,
delta, history, query, and retention machinery as remote runs. Stable targets
"local-bash" and "local-pwsh" isolate shell state and appear in results and
logs, but never in ` + "`hosts`" + `.
The body preview uses at most 4 bytes per budget token plus at most 80 bytes
of framing/omission notice, excluding status/path metadata and the final
newline. Oversized tails are clipped at UTF-8 boundaries; "preview omitted"
points to retained output via sshai q and does not imply truncated=1.

Flags:
  --shell SHELL       required: "bash" or "pwsh"
  --body-file FILE    read body from FILE ("-" for stdin) instead of the
                      "-- command" form; use this for multiline bodies that must stay out of argv
  --delta             compare successful, complete, retained text snapshots
                      with matching shell, state mode, context, and body
  --budget N          passport output budget in tokens (~bytes/4); default from config
  --timeout N         interpreter and output-drain timeout in seconds;
                      default from config; child exit alone does not end capture
  --ctx NAME          named state context; default $SSHAI_CTX or "default"
  --result-format FORMAT
                      "human" (default) or a JSON v1 envelope
  --result-out FILE   atomically write the private JSON envelope; requires
                      --result-format=json

A normal shell exit with complete capture is stored and mirrored. Output is
drained to EOF within the same timeout, including descendant output after the
shell exits and after its state epilogue. A pipe still open at the deadline is
a timeout even if the shell exited zero.
Start failure, timeout, output overflow, and other capture failure are stored
as local-error=start, local-error=timeout, local-error=output-limit, or
local-error=capture and sshai exits 96. Failures retain partial raw output,
skip shell-state updates, and use metadata/JSON exit=0 only as a placeholder
paired with local_error, not success. Overflow retains exactly the configured
stream cap and marks truncated=1; truncated=false does not prove complete
capture on a failed run. Pipe cleanup allows up to 100ms extra plus scheduling.
Remote-only flags, --no-shell-state and --follow are rejected.
`,
	"verify": `sshai verify <id> [--host HOST] [--json]

Check a retained artifact offline in the existing local store. --host
requires an exact match to the recorded alias. Check metadata, a regular
file, byte count and SHA-256; also report truncation and the recorded
command outcome. It does not connect, rerun the command, or print captured
output. This is a local consistency check, not a signature or proof
against changes to both the index and file.

Flags:
  --host HOST   require the recorded alias to equal HOST
  --json        emit a JSON v1 receipt with valid, command_succeeded,
                checks, issues and receipt (null if unavailable).
                Check values are pass, fail or skipped

valid describes integrity and the optional host match. command_succeeded
means recorded exit 0 with no recorded execution errors; it does not
imply integrity or complete capture. Exit 0 requires both and no truncation.
Exit 1 is failed or unavailable verification; exit 96 is incorrect usage.

For a new saved run, run JSON (v1 or v2) and receipt.ts use the same RFC 3339
UTC timestamp to whole seconds. Older run JSON may include fractional seconds
that were dropped at storage time. Truncate those timestamps to whole seconds
before comparing; still match id, host, bytes and SHA-256 and check the report.

Example: sshai verify a123 --host web01 --json
`,
	"q": `sshai q [--budget N] <id> -- <tool> <args...>

Run a local tool against a stored artifact without pulling its raw bytes
back into context. The artifact is not sent on stdin. q invokes:
  <tool> <args...> <artifact-path>
so the artifact path is always the final argv element. stdout and stderr
are each drained and budget-trimmed independently. q limits returned output,
not tool permissions or execution time. Use only a trusted local tool.
The tool's exit is mirrored; failure to start or termination by a signal
exits 96 instead.

Flags:
  --budget N   output budget in tokens (~bytes/4); 1 to 262144, default 500,
               independent of run's config. Invalid budgets exit 96

Example (Python consumes the final argv path):
  sshai q a17 -- python3 -c 'import sys; print(open(sys.argv[-1]).readline())'
`,
	"diff": `sshai diff [--budget N] <id1> <id2>

Unified diff (3 lines of context), computed locally between two stored
artifacts — works across hosts and across runs. Identical artifacts
print "no difference" instead of an empty diff. Explicit IDs may cross shell-state
modes; different or unknown modes are identified even when output is identical.
Missing mode information in legacy records is unknown, never proof of no-state.
This compares retained bytes; use verify before relying on completeness.
Identical artifacts can be recognized above the unified diff limits. For
differing artifacts, the unified diff is limited to 1 MiB and 2000 lines per
artifact. If over either limit, diff exits 96; inspect a portion with q,
for example sshai q a12 -- head -c 4096.

Flags:
  --budget N   output budget in tokens (~bytes/4); 1 to 262144, default 500.
               Invalid budgets exit 96

A completed comparison exits 0 whether or not the artifacts differ.

Example: sshai diff a12 a17
`,
	"log": `sshai log [--host H] [--since T] [--grep P] [--limit N]

Search the local run-log — every run recorded by ` + "`run`" + ` or ` + "`local`" + `, whether
or not its artifact survived retention — newest first. One line per match:
  <id>  <ts>  <host>  exit=N|setup-error=R|transport-error=R|local-error=R  <duration>  <command>
<command> is clipped to 60 runes with a trailing "…" marker.
New records add shell-state=none|stateful after the exit/error status;
legacy records without mode evidence omit it.

Flags:
  --host H    filter by host
  --since T   only runs at or after T: a duration ("2h", "30m", "7d")
              or a date ("2026-08-01")
  --grep P    filter: substring match on command text
  --limit N   maximum number of runs to print; default 20

Example: sshai log --host web01 --since 2h --grep nginx
`,
	"hosts": `sshai hosts

List every host alias sshai knows: the union of every non-wildcard Host
pattern in $HOME/.ssh/config and every [hosts.X] entry in config.toml,
sorted, one line each:
  <name>  os=<linux|windows|->  readonly=<true|false>

os is read from the per-host facts cached by the most recent ` + "`run`" + `
against that host if any, else config.toml's [hosts.X].os, else shown
as "-" — hosts never probes a host on demand, it only reports what is
already known.
`,
	"gc": `sshai gc [--dry-run]

Apply config.toml's artifact retention policy: first prune artifacts
older than retention_days (default 7; 0 makes already-dated artifacts
eligible), then oldest-first until under retention_max_bytes (default
1 GiB; 0 or less disables the size cap). Standalone gc also cleans up
orphaned artifact-write temp files at least 10 minutes old.
Prints "pruned N artifacts, freed X".

Flags:
  --dry-run   estimate the same cleanup without deleting files or marking
              rows pruned. Prints "would prune N artifacts, free X"

Run-log rows remain after their files are pruned. q and diff cannot read
the reclaimed data, and verify cannot verify it. This is not a complete
purge: shell-state/baseline snapshots, host facts, audit history, remote
staged files, exported JSON and transport/control sockets are outside
this retention policy. OpenSSH's separate control_persist default is 15m.

run and local also prune opportunistically by age and size, protecting
all new artifacts from the current invocation. Standalone gc does not
exempt any artifact from policy.
`,
	"help": `sshai help [command]

With no argument: one line per subcommand. With a command name: the
full flag reference and semantics for that command.
`,
}

// Help implements `sshai help [command]`. Deliberately the one subcommand
// that never calls config.Load or artifact.OpenStore: a fresh agent's very
// first invocation may well be `sshai help`, before ~/.sshai exists at all
// (see TestHelpNeverTouchesStoreOrConfig), and R5's whole point (design
// doc) is that this information is available for free, with no setup cost.
func Help(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, renderHelpDefault())
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "help: usage: sshai help [command]")
		return exitUsage
	}
	topic := args[0]
	detail, ok := helpDetail[topic]
	if !ok {
		fmt.Fprintf(stderr, "help: unknown command %q\n", topic)
		return exitUsage
	}
	fmt.Fprint(stdout, detail)
	return 0
}

// renderHelpDefault builds the bare `sshai help` screen: one line per
// helpOrder entry, from helpSummary.
func renderHelpDefault() string {
	var b strings.Builder
	b.WriteString("sshai — remote diagnostics and explicit local execution with retained evidence\n\n")
	for _, name := range helpOrder {
		b.WriteString("  " + helpSummary[name] + "\n")
	}
	b.WriteString("\nsshai help <command> for the full flag reference.\n")
	return b.String()
}
