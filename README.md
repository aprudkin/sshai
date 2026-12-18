Русская версия: [README.ru.md](README.ru.md).

# sshai

<p align="center"><img src="assets/readme/banner.svg" width="100%" alt="sshai: remote commands in, compact evidence out"></p>

[![CI](https://github.com/aprudkin/sshai/actions/workflows/ci.yml/badge.svg)](https://github.com/aprudkin/sshai/actions/workflows/ci.yml)
[![Security Check](https://github.com/aprudkin/sshai/actions/workflows/security.yml/badge.svg)](https://github.com/aprudkin/sshai/actions/workflows/security.yml)
[![Release](https://img.shields.io/github/v/release/aprudkin/sshai?display_name=tag&sort=semver)](https://github.com/aprudkin/sshai/releases/latest)
[![Homebrew](https://img.shields.io/badge/Homebrew-aprudkin%2Ftap-FBB040?logo=homebrew&logoColor=black)](https://github.com/aprudkin/homebrew-tap)
[![Go 1.26.5](https://img.shields.io/badge/Go-1.26.5-00ADD8?logo=go&logoColor=white)](go.mod)
[![MIT license](https://img.shields.io/github/license/aprudkin/sshai)](LICENSE)
[![Agent Skill included](https://img.shields.io/badge/Agent_Skill-included-6f42c1)](.ai-archive/skills/sshai/SKILL.md)

`sshai` is a Go CLI for AI agents that runs non-interactive Linux commands through Bash by default
or an explicitly selected POSIX shell, and Windows PowerShell commands over SSH. It also runs an
explicit local Bash or PowerShell 7 (`pwsh`) interpreter when no remote transport is intended.
Remote Windows execution prefers PowerShell 7 and falls back to Windows PowerShell 5.1 when `pwsh`
is unavailable; either host can be required explicitly per invocation. It keeps captured command
output in a local artifact and returns a compact passport instead of flooding agent context.

Commands in. Compact evidence out.

## Who it is for

Use `sshai` for already-authorized, non-interactive diagnostics on hosts reachable through
`ssh_config`, when you need bounded output, a retained artifact, or comparable snapshots. It is
not the default for all SSH work. Use ordinary OpenSSH for simple one-off checks with small
output, and the approved workflow for transfers, interactive tasks, and changes.

## Agent skill

For agent-driven use, install the bundled [`sshai` skill](.ai-archive/skills/sshai/SKILL.md) together with the
CLI. The CLI works on its own, but the skill teaches an agent when to use `sshai`, how to keep large
output out of context, how to query saved artifacts, and where the safety boundaries are.

The skill follows the Agent Skills specification and is not tied to Pi. Pi and other compatible
agent harnesses can load the same skill.

## Capabilities

- Run commands on one or more Linux SSH aliases through Bash by default or a selected POSIX shell.
- Run commands on one or more Windows/PowerShell SSH aliases, preferring PowerShell 7 by default
  with a Windows PowerShell 5.1 fallback or an explicitly required host.
- Run an explicitly selected local `bash` or `pwsh` through `sshai local`; it is not an SSH fallback.
- Store output locally and return a bounded passport with outcome and artifact location.
- Verify, query, and compare retained artifacts without replaying whole command results.
- Use `--body-file` for multiline commands, JSON result envelopes, `--delta`, and named contexts.
- Return bounded, sanitized diagnostics for recognized SSH failures.
- Fail closed for interactive programs, secret stdin, ad-hoc identities, and unsupported two-hop
  execution.

The execution path keeps captured output local and returns only bounded evidence to agent context:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/architecture-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/readme/architecture-light.svg">
  <img
    src="assets/readme/architecture-light.svg"
    width="100%"
    alt="Sequence diagram showing an AI agent calling sshai through OpenSSH, sshai saving captured output locally, and only bounded passport or queried evidence returning to agent context">
</picture>

## Install

Remote execution requires OpenSSH and a configured SSH alias; local execution requires `bash` or
`pwsh` on `PATH`. Building from source also requires Go `1.26.5` or newer in the `1.26` line.

### Homebrew

Review the [`aprudkin/homebrew-tap`](https://github.com/aprudkin/homebrew-tap) repository first.
If you trust it, add the third-party tap explicitly, then install the CLI and its bundled skill:

```bash
brew tap aprudkin/tap
brew install aprudkin/tap/sshai
```

The explicit `brew tap` step is the trust decision; Homebrew will not add this third-party tap
implicitly.

Pi users can then enable the installed skill explicitly:

```bash
pi install "$(brew --prefix sshai)/share/sshai"
```

Other Agent Skills-compatible harnesses can load
`$(brew --prefix sshai)/share/sshai/skills/sshai/SKILL.md`.

### From source

```bash
git clone https://github.com/aprudkin/sshai.git
cd sshai
go test ./...
scripts/install.sh
```

The installer puts the binary in `${SSHAI_INSTALL_DIR:-$HOME/.local/bin}` and the skill in
`${SSHAI_SHARE_DIR:-$HOME/.local/share/sshai}/skills/sshai/SKILL.md`. Add the binary directory
to `PATH` if needed. Pi can load the share directory as a local package:

```bash
pi install "${SSHAI_SHARE_DIR:-$HOME/.local/share/sshai}"
```

Other compatible harnesses can load the installed `SKILL.md` or copy its containing `skills/sshai`
directory into their configured skill location.

## Quick start

```bash
sshai run web01 -- df -h
```

Replace the example aliases with your configured SSH aliases. Put all `run` options before the
first alias. Each alias must match `[A-Za-z0-9._-]+`, must not start with `-` or be `.` or `..`,
and may appear only once per invocation. Fan-out runs at most five hosts at a time by default;
set `--parallel N` to change the limit. Results are reported in input order.

Keep a multiline body out of process arguments. Use a prepared script without secrets, and omit
the `-- <command>` form when using `--body-file`:

```bash
sshai run --body-file check.ps1 win01
```

Run a local command only when the task explicitly calls for local execution. Select the interpreter;
`bash` and `pwsh` must be available on `PATH`:

```bash
sshai local --shell bash --body-file check.sh
sshai local --shell pwsh -- Get-Date
```

Local results use the same bounded artifacts, passports, JSON v1 envelope, `--delta`, named state,
history, `q`, and retention paths as remote results. They use synthetic targets `local-bash` and
`local-pwsh`, which appear in results and logs but never in `sshai hosts`. Local PowerShell runs
only `pwsh`; it has no Windows PowerShell 5.1 fallback.

Linux uses Bash by default. On a Linux host such as OpenWrt that lacks Bash, select its POSIX shell
explicitly:

```bash
sshai run --posix-shell /bin/ash openwrt01 -- uname -s
```

`--posix-shell` accepts one path/token without whitespace or control characters. It affects Linux
hosts only; Windows hosts in a mixed fan-out retain their PowerShell selection. A missing selected
shell is a remote error—`sshai` never falls back to Bash.

On Windows, the default selection prefers PowerShell 7 and falls back to Windows PowerShell 5.1
when PowerShell 7 is unavailable. Use `--powershell-host pwsh` to require PowerShell 7 without a
fallback, or select Windows PowerShell 5.1 when a command requires it:

```bash
sshai run --powershell-host windows-powershell --body-file check.ps1 sccm01
```

`--powershell-host` requires a Windows target. If SSH discovery or cached host facts identify
a target as Unix, the body is not sent to Bash or any other shell. The `json-v2` result for that
target reports `status=setup_failure`, `failure_phase=probe`, and `remote_completion=not_started`.
The flag does not change automatic selection for later runs. Remote PowerShell stages each
script at a unique path and attempts to remove it after the run. A crash, timeout, or lost
connection can leave files behind; local `gc` cannot remove them.

Remote runs are stateful by default: they replay and capture working-directory and environment
state for the selected context. If a saved working directory cannot be restored, the body does
not run. Fix the directory or choose a fresh context. For an independent check, use
`sshai run --no-shell-state web01 -- uptime`. This works on Linux (Bash or POSIX shell) and Windows
(both PowerShell hosts) and leaves existing shell-state snapshots alone. When SSH discovery
detects Darwin on macOS, it records the Unix host fact as `OS=linux` and uses the same Bash/POSIX
path. Set any required working directory in the body. The shell still inherits its environment,
and artifacts, history, and Windows staging remain. `sshai local` rejects `--no-shell-state`.

After direct authorization for one exact alias, accept only its previously unknown host key:

```bash
sshai run --accept-new-host-key new01 new01 -- uname -a
```

Bypass a configured `ProxyJump` for one direct-route invocation without changing `ssh_config`:

```bash
sshai run --proxy-jump=none direct01 -- uname -a
```

### Read and verify evidence

For new automation, use `json-v2`. The `runs` array has one entry per target in input order,
including failures without a saved artifact. Check each entry's `status` and whether it has an
artifact ID; `exit` is `null` when no command exit is available. `interpreter` names the shell that
was selected, or is empty when unknown. Existing consumers can keep the v1 schema with
`--result-format=json`; v1 does not guarantee a row for every target.

```bash
sshai run --no-shell-state --result-format=json-v2 --parallel 2 web01 web02 -- uname -a
```

Either JSON format can also write the same envelope atomically to a private file with
`--result-out FILE`. Protect that file separately from the artifact store.

To check a saved artifact, substitute its ID below. `verify` checks retained bytes locally and
reports integrity separately from the recorded command outcome; it does not reconnect or rerun
the command. Exit `0` requires intact, non-truncated evidence and command success; exit `1`
means verification failed or evidence was unavailable. Use `--host` to match the recorded alias.
The check does not authenticate the evidence against changes to both the local index and file.

```bash
sshai verify a123 --host web01 --json
sshai q a123 -- head -n 20
sshai diff a123 a124
```

For a new saved run, its JSON `ts` (v1 or v2) matches `verify --json`'s `receipt.ts`: RFC 3339
in UTC to whole seconds. Older run JSON may contain fractional seconds that were dropped when
the run was saved. For those receipts, truncate the original timestamp to whole seconds before
comparing, rather than rejecting on that difference alone. Still match `id`, `host`, `bytes`,
and `sha256` and assess the verification result.

`q` appends the stored file path to a local tool's arguments, not stdin. Use a trusted reader:
`q` bounds returned output, not tool permissions or runtime. `q` and `diff` accept `--budget`
from 1 to 262144 tokens (default 500, at about four bytes per token). A clipped preview is not
the full artifact, and discarded capture (`truncated=1`) cannot be recovered from the store.
For differing artifacts, `diff` produces a unified diff only up to 1 MiB and 2,000 lines per
artifact. For larger results, query a portion instead, e.g. `sshai q a123 -- head -c 4096`.
Explicit `diff` compares the saved data for the IDs you give it. Automatic `--delta` compares only
successful, complete, retained text snapshots of the same host, context, and body with matching
known interpreter and shell-state mode. If no comparable baseline exists, there is no delta;
the run still records its own result.

### Follow a long-running check

For one authorized host check expected to take about four minutes, allow five minutes for setup
and execution, and opt into bounded JSONL events on stderr while preserving the final stdout
result. Replace `web01` and `long-running-check` with the configured alias and authorized command:

```bash
sshai run --timeout 300 --follow --follow-interval 5 web01 -- long-running-check
```

Set the agent harness's shell-tool timeout separately to allow the whole CLI operation (for example,
330 seconds here, including local cleanup and result publication headroom). Increasing that outer
limit does not change sshai's configured `timeout_sec` (factory default 60 seconds). These example
limits are task-specific, not a guarantee for slow local I/O. `--follow` does not extend the CLI
deadline; heartbeat frequency is not application progress. A timeout does not guarantee remote
cancellation. See [remote timeout budgets](.ai-archive/docs/agent-usage.md#remote-timeout-budget) before sizing
limits or reconciling an interrupted operation.

Recognized SSH failures expose only a canonical `transport_diagnostic`; raw SSH stderr remains
private. If a Windows host cannot create its required scratch directory through either supported
PowerShell setup form, sshai records `setup-error=windows-shell` with a fixed diagnostic, returns
exit `99`, and neither runs the user body nor caches host facts. An explicitly authorized host-key
acceptance also returns the accepted algorithm and SHA-256 fingerprint.

### Manage local retention

Run `sshai gc --dry-run` to see what the current retention policy would reclaim, then `sshai gc`
to apply it. By default, captured output files are subject to a seven-day age limit and a 1 GiB
store size cap. Runs also clean up opportunistically, keeping the artifacts they just produced.
Standalone `gc` can also clean up abandoned local artifact-write temp files at least ten minutes
old. Run-log metadata, audit history, shell state, host facts and exported JSON need separate
retention rules. OpenSSH's idle connection lifetime is separate (`control_persist`, default
`15m`); abandoned remote staging must be handled on the remote host.

Run `sshai help` for the command inventory and `sshai help run`, `sshai help verify`, or
`sshai help gc` for details.

## Safety boundary

`sshai` is a transport and evidence tool. It does not grant permission to access or change a
host.

- Use it only for separately authorized actions on configured aliases.
- `readonly = true` is a heuristic check on command text, not a sandbox or proof of no side
  effects. Enforce access with remote account permissions and use only trusted commands.
- Keep passwords, tokens, keys, certificates, and expected secret output out of command text and
  artifacts.
- Use `--accept-new-host-key HOST` only after direct authorization for that exact alias, and
  `--proxy-jump=none` only for an explicitly selected direct-route invocation.
- Use a separate approved workflow for secret stdin, file transfer, interactive programs,
  ad-hoc identity options, or unsupported two-hop execution.
- A policy denial, transport failure, Windows shell setup failure, local failure, and remote non-zero
  exit are different outcomes.
- `sshai local` is neither SSH nor a remote fallback, readonly-policy check, authorization layer, or
  security sandbox. It rejects remote-only flags and `--follow`.
- Local interpreter start failures, timeouts, output limits, and other capture failures are recorded
  as `local-error=start`, `local-error=timeout`, `local-error=output-limit`, and `local-error=capture`;
  each returns process exit `96`. The timeout includes draining inherited output to EOF after the
  interpreter exits; a zero child exit alone does not prove complete capture. Cancellation stops
  only the direct child interpreter and closes local capture; descendant-process cleanup is not
  guaranteed across platforms.
- The archived `ps_ssh.py` helper is not a fallback.

See [agent usage](.ai-archive/docs/agent-usage.md) for default-use and fallback rules.

## Development and contributing

```bash
go test ./...
go vet ./...
go build ./...
```

The **Security Check** badge covers automated known-vulnerability and static-analysis checks. It is
not a security audit or a guarantee that `sshai` is safe in every environment.

Integration tests require reachable test hosts and are intentionally outside CI:

```bash
go test -tags=integration ./...
```

Read [CONTRIBUTING.md](CONTRIBUTING.md), [SECURITY.md](SECURITY.md), and the
[Code of Conduct](CODE_OF_CONDUCT.md) before opening an issue or pull request.

## Measured results

These studies use different tasks and metrics; their results should not be combined.
Historical byte-based token estimates use `ceil(UTF-8 bytes / 4)`, not actual model usage.

### Local autonomous-session study

A local macOS synthetic-task study reported on 2026-10-06 used `gpt-5.6-sol` / high through
Codex 0.151.0: six tasks, three paired repetitions, **36 fresh diagnostic sessions**.
Across all outcomes, cumulative input was **2,514,333 tokens with sshai versus 1,330,784
with ordinary execution: 88.9% higher**, not a saving. Cached input is included in both totals.
A separate model assessor marked **18/18 answers successful in each arm**, with evidence and
recommendation scores of 2/2; these are model judgments, not proof of equal quality.

One denied fixture-write attempt remains a nonconforming outcome. These are descriptive
full-population totals; the conforming comparison and confidence interval are unavailable,
with no clean-subset substitution. This local cohort establishes no remote or monetary
effect. See the [local study report](docs/benchmarks/issue10-local-measured-results.md)
for all 18 pairs, secondary metrics and evidence limitations.

### Linux autonomous-session study

The separate Linux synthetic-task cohort reported on 2026-10-09 retained **36 original
diagnostic sessions**, using `gpt-5.6-sol` / high and Codex 0.151.0. Across all 18 pairs,
cumulative input was **1,711,462 tokens with sshai versus 1,641,366 with ordinary
execution: 4.27% higher**, not a saving. Cached input is included in both totals.
The separate model assessor marked **14/18 sshai answers and 16/18 baseline answers
successful** under the complete rubric; both arms had 18/18 model-assessed correct diagnoses.
The prescribed no-observed-degradation criterion failed; these are not human grades.

Only 15/18 pairs have fully supported recorded conformance. All original outcomes remain
in the descriptive totals; the full conforming comparison and confidence interval are
unavailable, with no clean-subset substitution. Linux and local results are not pooled.
Windows remains unqualified, and no monetary effect is established. See the
[Linux study report](docs/benchmarks/issue10-linux-measured-results.md) for quality scores,
all original pairs, retained exceptions and measurement limitations.

### Controlled v1.1 benchmark

The controlled benchmark ran on 2026-08-13 with 36 read-only observations across two Linux hosts
and one Windows host running PowerShell 7.6.3. The raw-SSH and `sshai` branches each used a fresh
Codex session.

| Measurement | Raw SSH | `sshai` | Difference |
| --- | ---: | ---: | ---: |
| Total agent-visible marked output, estimated tokens | 855,806 | 1,227 | **99.86% lower** |
| Agent-visible marked output p95, estimated tokens | 262,152 | 50 | **99.98% lower** |
| Actual Codex input tokens | 2,896,077 | 1,601,293 | **44.71% lower** |
| Successful observations | 34 / 36 | 34 / 36 | equal (94.44%) |

Four of the five predefined targets passed. The primary target of at least 80% lower actual input
tokens did not; the recorded decision is **needs work**. The two runs had the same success rate but
failed on different observations, so this measurement does not compare transport reliability.
The method, data boundaries, and failure details are documented in the
[v1.1 benchmark report](docs/benchmarks/v1.1-results-2026-08-13.md).

### Production collection

An anonymized production run on 2026-08-25 used `sshai` for an approved PCI DSS collection across
79 Windows servers. It produced 158 raw report files. Archives were retrieved separately, and the
SHA-256 of every retrieved archive matched the value reported by its source.

| Measurement | Bytes | Estimated tokens |
| --- | ---: | ---: |
| Full set of 158 reports | 8,123,158 | ~2.03M |
| Agent-visible orchestration, status, and receipt stream | 49,846 | ~12.5K |

The agent-visible stream was 0.61% of the report data: about **163× smaller**, or **99.39% fewer
bytes**. This was an operational measurement, not a controlled comparison with raw SSH.

## License

MIT. See [LICENSE](LICENSE).
