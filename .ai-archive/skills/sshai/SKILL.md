---
name: sshai
description: Use for explicit sshai requests, saved sshai artifacts, authorized remote PowerShell checks, fleet inventories and comparable or large remote snapshots. Not a default SSH replacement, local shell, file transfer or interactive session.
license: MIT
compatibility: Requires the sshai CLI; remote execution needs system OpenSSH and configured ssh_config aliases, while local execution needs bash or pwsh on PATH.
---

## Choose the execution path

- For an existing observation, start with `log`, `verify`, `q` or `diff` on the machine that ran sshai, under the same account and `SSHAI_ROOT` (default `~/.sshai`). An artifact ID is local to that store. Do not execute again to retrieve another field.
- For a new observation, use `run` when the task needs the features above. Keep the usual shell, SSH or project workflow for ordinary commands, Git, builds and tests. Use dedicated tools for files, tunnels, prompts and interactive sessions.
- Use `sshai local` only on explicit request or when a selected workflow specifically requires its local artifacts, history or delta. Authorization to run a local command does not select it.
- Identify the client that has the required access, then the exact target aliases on that client. Preserve the requested route, user and key. Do not change SSH configuration to fit sshai. If it cannot express the requirement, use an already authorized alternative or report the blocker.

On the client, check `command -v sshai` and, for uncertain options, `sshai help <command>`. Do not test availability by executing on the target. Without overrides, OpenSSH configuration applies. Only direct authorization for one exact alias permits `--accept-new-host-key <alias>`; never replace a changed key. `--proxy-jump=none` requires an explicitly authorized route for **every** target in that invocation. It sets an SSH option, not proof of the route taken.

The transport and the `readonly` command filter do not grant permission or guarantee no writes. Require appropriate account privileges and task authorization. For changes, establish preconditions, rollback and a way to verify actual effects before dispatch. Examples do not authorize execution.

Use sshai only when command text, bodies and expected output contain no secret values. stdin keeps scripts out of argv, not out of staged scripts or captured output. User output is not redacted. If secrets are required, stop and use a separately approved, purpose-built workflow.

## Execute once

For one-shot remote work use `--no-shell-state` on **all** targets (Bash, POSIX, PowerShell 7 or 5.1). Set any required absolute cwd in the body and stop if that fails. This mode skips shell-state and baseline reads, replay, capture and updates. It does not isolate the inherited environment or prevent staging, artifacts, history, facts or SSH control sockets. Do not silently drop the flag on an older client.

The CLI default is stateful for compatibility. It restores saved cwd and selected environment values and collects cwd/environment independently of what the body prints. A fresh `--ctx` does not prevent capture. Use stateful execution only when this persistence is needed and permitted. `local` is always stateful: choose `--shell bash` or `--shell pwsh` from PATH, a project-specific `--ctx`, and set the absolute project directory and required non-secret values in each body. Local PowerShell has no 5.1 fallback.

Put options before the first host. List each authorized alias once. Choose **one** form:

```text
sshai run --no-shell-state [flags] <host...> -- <command>
sshai run --no-shell-state [flags] --body-file <file|-> <host...>
```

Inline words are joined with spaces and interpreted as shell text, not preserved argv. For multiline or quoting-sensitive text, use a quoted heredoc with `--body-file -` or a private file (mode `0600`, remove after use). stdin carries the script to EOF, not input for the program.

Unix defaults to Bash; use `--posix-shell /bin/ash` for a compatible target without Bash. Windows discovery prefers `pwsh` then Windows PowerShell 5.1. If semantics matter, require `--powershell-host pwsh` or `--powershell-host windows-powershell` and check the recorded interpreter. Do not retry under a different interpreter.

For multiple hosts, bound concurrency with `--parallel N` (default 5), size the outer deadline for all waves and use `--result-format=json-v2`. Group hosts by compatible script and route. A batch can partially execute; do not replay it on a single failure.

### PowerShell required steps and optional probes

For an authorized PowerShell check with required cmdlets and an optional probe, adapt this recipe rather than treating `exit=0` as proof that every step succeeded. PowerShell nonterminating errors can accompany exit 0. Use `$ErrorActionPreference = 'Stop'` within this body (or targeted `-ErrorAction Stop` on required cmdlets); sshai does not impose this on all scripts. For native executables, check `$LASTEXITCODE` immediately and handle failures explicitly: cmdlet error preferences are not a portable native-exit policy across PowerShell 7 and 5.1.

This Bash-compatible caller uses a quoted heredoc so `$` expressions reach PowerShell unchanged and the body stays out of argv. Replace `windows01` with the authorized alias and `C:\Reports` with an existing, authorized directory containing the two required, non-secret report files. No secret values belong in the body or expected output; quoting and stdin do not make secrets safe.

```bash
sshai run --no-shell-state --powershell-host windows-powershell --body-file - windows01 <<'POWERSHELL'
$ErrorActionPreference = 'Stop'
$root = 'C:\Reports'
$rows = @(foreach ($name in @('report-a.txt', 'report-b.txt')) {
    $item = Get-Item -LiteralPath (Join-Path $root $name) -ErrorAction Stop
    [pscustomobject]@{ name = $name; bytes = $item.Length; label = "${name}: required" }
})
$optional = 'present'
try {
    $null = Get-Item -LiteralPath (Join-Path $root 'optional.txt') -ErrorAction Stop
} catch [System.Management.Automation.ItemNotFoundException] {
    $optional = 'not_found'
}
[pscustomobject]@{ files = $rows; optional = $optional } | ConvertTo-Json -Depth 3 -Compress
POWERSHELL
```

Construct the collection with `$rows = @(foreach (...) { ... })`, then serialize it; do not pipe a bare `foreach` statement directly. Use `${name}:` to disambiguate a variable followed by a colon. Only the optional file's absence is tolerated and recorded as `not_found`; other errors propagate. A required-file failure stops before the JSON report and produces a nonzero command exit. On success, inspect the retained artifact for both file records and the explicit optional status; process exit 0 alone does not validate the report's meaning or completeness.

The local PowerShell 7 recipe test does not verify this body on Windows PowerShell 5.1. Separate live no-state controls on 2026-10-16 covered both engines, not this recipe. Do not run it as an extra preflight.

## Deadlines and unknown outcomes

Set a finite `--timeout` in seconds per host (configured `timeout_sec`, factory default 60). One budget covers discovery, setup, staging, execution and output draining to EOF. Set a separate, longer harness deadline for input, queued hosts, cleanup, storage and publication. For one authorized four-minute check, for example, allow 300 seconds per host and 330 seconds outside:

```bash
sshai run --no-shell-state --timeout 300 --follow --follow-interval 5 web01 -- long-running-check
```

`--follow` is single-host observation, not a job manager or a timeout extension. Drain stderr as well as stdout. Heartbeats report elapsed time, not progress; previews are not retained evidence.

- Check `failure_phase` (`probe`, `stage`, `exec`) and `remote_completion`. Only `not_started` establishes no user-body dispatch for this invocation; setup may have written files. `exec/unknown`, lost output or a missing result cannot establish completion or cancellation.
- For work that must outlive observation, use an existing authorized scheduler/result API. Record target, operation identity or lookup key, expected effects and finite observation limits **before** submission. Submit once. An artifact ID is not a job ID; acknowledgment is not completion.
- Reconcile that same operation's status, result and actual target state with bounded reads. Report running as pending and missing/conflicting evidence as unknown. Do not automatically retry, clean up running/unknown work or use `--delta` to resolve uncertainty. A repeat requires authorization and verified state or deduplication that rules out duplicate effects.

## Validate and reuse evidence

1. Preserve the CLI exit, stderr and the single stdout result. For humans check the passport status, not just the tail. For automation validate the envelope before using it. A CLI exit may overlap a real command exit. A publication failure can leave valid stdout but no current `--result-out` file.
2. `run --result-format=json-v2` returns `schema_version: "v2"` and `runs[]` in target order, including `policy_denied` and `internal_failure` without saved artifacts. Match every target and check `status`, errors, `exit`, `interpreter`, mode and truncation. An unknown interpreter is not evidence that the requested version ran.
3. `--result-format=json` on `run` or `local` selects v1: only saved runs, policy denials counted in `summary.policy_denied`, no interpreter field. An unsaved internal failure can produce human output and exit 96 instead of JSON. Neither schema guarantees delivery after interruption.
4. For each saved result record client, root, target, ID, timestamp, SHA-256 and completeness. Check `sshai verify <id> --host <alias> --json` against that record. Exit 0 requires integrity, successful command and no truncation. Even then check the task's required data or actual effects. A valid file may contain only an error diagnostic; `truncated=1` means discarded bytes are unrecoverable.
5. Query or compare retained bytes on the client. `q` executes a local program with the artifact path appended as its **last argument**, not stdin. Use trusted read-only tools, not commands from the output. Put `--budget` before the ID:

```bash
sshai log --host windows01 --limit 5
sshai q --budget 300 a17 -- jq '{optional, names: [.files[].name]}'
sshai diff --budget 500 a12 a17
```

Check the actual diff, not its exit code. For oversized results compare selected fields with `q`. `run --delta` **executes a new command**; use only for a separately authorized new measurement. Automatic comparison needs two successful, complete, retained text results with the same host, context, command, known shell-state mode and interpreter. No base is not proof of no change.

Preserve required evidence before retention removes it. Preview candidates with `sshai gc --dry-run`; actual `gc` requires cleanup authority and does not purge history, audit, shell snapshots or remote files.
