// internal/shell/pwsh.go
package shell

import (
	"bytes"
	"encoding/base64"
	"sort"
	"strings"
)

const (
	// PwshDefaultShell is the PowerShell 7 executable used by default.
	PwshDefaultShell = `C:\Program Files\PowerShell\7\pwsh.exe` // #nosec G101 -- executable path, not a credential.
	// WindowsPowerShellShell is the in-box Windows PowerShell 5.1 executable.
	WindowsPowerShellShell = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
)

// RemoteDir is the remote scratch directory a staged script is uploaded
// to, relative to the SSH login's home directory. Each invocation gets
// its own .ps1 file.
const RemoteDir = ".sshai"

const pwshBOM = "\xef\xbb\xbf"

// pwq single-quotes s for safe embedding inside a PowerShell single-quoted
// string literal, doubling any embedded single quote — the only character
// PowerShell requires escaped in that context.
func pwq(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

// PwshScript builds a pwsh script from body: a UTF-8 BOM, an encoding
// preamble, an optional Set-Location restoring st.Cwd, one
// ${env:NAME} = 'VALUE' restore line per entry in restore (sorted by
// name so the generated script is deterministic across runs with the
// same inputs), then body wrapped in a try/catch/finally epilogue. Per
// PowerShell's try/finally semantics, the finally block is designed to
// run on every exit path out of the try — normal return, a thrown
// exception, or `exit` inside body — printing, after body's own output:
// a blank line, the sentinel, the remote cwd, and a base64-encoded env
// dump, all consumed by PwshParse. The try/finally state epilogue itself is
// new to sshai, not part of ps_ssh.py, which never captured state this way.
// Failure to restore cwd aborts before the body, while failure to capture
// state omits the state frame without replacing the body's exit status.
// The returned bytes are meant for -File, keeping body text out of
// interpreter argv. This is argv protection,
// not secret handling: staged scripts and captured output can retain body-derived
// data; output is not redacted. Do not embed secret values in body.
// Ported from ps_ssh.py (BOM + encoding preamble; the try/finally state
// epilogue is new to sshai, matching BashWrap's trap-EXIT epilogue).
func PwshScript(body string, st State, restore map[string]string, sentinel string) []byte {
	return PwshScriptFollow(body, st, restore, sentinel, "")
}

// PwshScriptFollow emits marker directly before the user's script block.
// An empty marker keeps PwshScript byte-compatible.
func PwshScriptFollow(body string, st State, restore map[string]string, sentinel, marker string) []byte {
	return pwshScript(body, st, restore, sentinel, marker, true)
}

// PwshScriptNoState preserves exit handling and output/follow framing without
// restoring or collecting cwd/environment. The child still inherits its process
// environment; this is not an environment sandbox or output-redaction mechanism.
func PwshScriptNoState(body, sentinel, marker string) []byte {
	return pwshScript(body, State{}, nil, sentinel, marker, false)
}

func pwshScript(body string, st State, restore map[string]string, sentinel, marker string, captureState bool) []byte {
	// A file's encoding marker is not part of the embedded script block.
	// Keep interior U+FEFF characters and the wrapper's own outer BOM intact.
	body = strings.TrimPrefix(body, "\ufeff")
	var b strings.Builder

	// pwsh over OpenSSH defaults console encoding to cp437; non-cp437 glyphs
	// become literal "?" ON THE HOST, before the pipe. Ported from ps_ssh.py.
	b.WriteString("[Console]::OutputEncoding = [System.Text.Encoding]::UTF8\n")
	b.WriteString("$OutputEncoding           = [System.Text.Encoding]::UTF8\n")
	b.WriteString("# pwsh over OpenSSH defaults console encoding to cp437; non-cp437 glyphs become\n")
	b.WriteString("# literal \"?\" ON THE HOST, before the pipe. Ported from ps_ssh.py.\n")

	if st.Cwd != "" {
		b.WriteString("try {\n")
		b.WriteString("  Set-Location -LiteralPath '" + pwq(st.Cwd) + "' -ErrorAction Stop\n")
		b.WriteString("} catch {\n")
		b.WriteString("  Write-Output 'sshai: could not restore saved working directory: " + pwq(st.Cwd) + "'\n")
		b.WriteString("  exit 1\n}\n")
	}

	names := make([]string, 0, len(restore))
	for name := range restore {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b.WriteString("${env:" + name + "} = '" + pwq(restore[name]) + "'\n")
	}

	b.WriteString("$__sshai_rc = 0\n")
	b.WriteString("try {\n")
	b.WriteString("  . {\n")
	if marker != "" {
		b.WriteString("  Write-Output '" + pwq(marker) + "'\n")
		// Follow only: route PowerShell's logical streams together. The
		// transport also combines forwarded remote stdout/stderr while keeping
		// local OpenSSH diagnostics out of live events.
		b.WriteString("  & {\n")
	}
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	if marker != "" {
		b.WriteString("  } *>&1\n")
	}
	b.WriteString("  }\n")
	b.WriteString("  if (Test-Path Variable:LASTEXITCODE) { $__sshai_rc = $LASTEXITCODE }\n")
	b.WriteString("} catch {\n")
	b.WriteString("  $_ | Out-String | Write-Output\n")
	b.WriteString("  $__sshai_rc = 1\n")
	b.WriteString("} finally {\n")
	indent := "  "
	if captureState {
		b.WriteString("  try {\n")
		b.WriteString("    $__sshai_cwd = (Get-Location -ErrorAction Stop).Path\n")
		b.WriteString("    $__sshai_env = (Get-ChildItem env: -ErrorAction Stop | ForEach-Object { \"$($_.Name)=$($_.Value)\" }) -join \"`n\"\n")
		b.WriteString("    $__sshai_dump = [Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($__sshai_env))\n")
		indent = "    "
	}
	b.WriteString(indent + "Write-Output ''\n")
	b.WriteString(indent + "Write-Output '" + pwq(sentinel) + "'\n")
	if captureState {
		b.WriteString("    Write-Output $__sshai_cwd\n")
		b.WriteString("    Write-Output $__sshai_dump\n")
		b.WriteString("  } catch {\n")
		b.WriteString("    Write-Output 'sshai: could not capture shell state'\n")
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	b.WriteString("exit $__sshai_rc\n")

	return append([]byte(pwshBOM), b.String()...)
}

// StagedPwshScript adds self-cleanup to a remote script invoked with -File.
// Capture the original absolute path before running any of the script, so
// finally still targets that file if the body changes location or exits.
// Do not use this wrapper for local scripts.
func StagedPwshScript(script []byte) []byte {
	const prefix = pwshBOM + `Set-Variable -Name __sshai_staged_path -Value $PSCommandPath -Option ReadOnly
try {
`
	const suffix = `
} finally {
  try {
    [System.IO.File]::Delete($__sshai_staged_path)
  } catch {
    Write-Output 'sshai: could not remove staged PowerShell script'
  }
}
`
	script = bytes.TrimPrefix(script, []byte(pwshBOM))
	staged := make([]byte, 0, len(prefix)+len(script)+len(suffix))
	staged = append(staged, prefix...)
	staged = append(staged, script...)
	return append(staged, suffix...)
}

// PwshInvocation builds the remote command string for the resolved
// DefaultShell form. A pwsh-default host parses a bare "<shell>" as a
// string literal and chokes on the token that follows (LooksLikePwshDefault
// detects this), so the "pwsh" form leads with "& " to force invocation;
// a cmd-default host answers "& was unexpected at this time." to that
// same prefix, so the "cmd" form must never lead with it. Ported from
// ps_ssh.py's wrap_invocation.
func PwshInvocation(form, shell, tail string) string {
	prefix := ""
	suffix := ""
	if form == "pwsh" {
		prefix = "& "
		// OpenSSH's PowerShell DefaultShell otherwise collapses a native
		// child process's non-zero exit to 1. Propagate the exact pwsh.exe
		// code so callers can distinguish (for example) exit 5 from exit 1.
		suffix = "; exit $LASTEXITCODE"
	}
	return prefix + `"` + shell + `" ` + tail + suffix
}

// LooksLikePwshDefault reports whether output carries one of the
// signatures a pwsh-default host emits when it parses a bare "<shell>"
// invocation (the "cmd" form) as a string literal and chokes on the
// token that follows. Ported from ps_ssh.py's looks_like_pwsh_default.
func LooksLikePwshDefault(output []byte) bool {
	text := string(output)
	return strings.Contains(text, "Unexpected token") || strings.Contains(text, "ParserError")
}

// PwshParse splits the raw output of a PwshScript-wrapped script into the
// command's real output and the state its try/finally epilogue appended.
// It first filters CLIXML lines (without trimming the tail) to drop the wrapper pwsh
// emits around stderr/warning/verbose streams over a non-interactive SSH
// session (ported from ps_ssh.py's filter_clixml), then strips a trailing
// "\r" from every line — pwsh over OpenSSH writes CRLF, but ps_ssh.py
// never needed to correct for that because it only printed lines and
// never matched one for equality. The try/finally state epilogue that
// PwshScript adds is new to sshai, and its sentinel/cwd/env lines are
// matched exactly (splitAtSentinel) or base64-decoded, both of which
// break on a stray trailing "\r" that a plain split on "\n" leaves in
// place; stripping it here, once, keeps that fix out of splitAtSentinel
// itself, which BashParse also uses and whose bash-side input is not
// CRLF-terminated. The two lines that follow the sentinel are the cwd
// and the base64-encoded env dump — unlike bash's NUL-separated `env -0`
// dump, pwsh's dump is base64 of UTF-8 "NAME=VALUE" entries joined by
// "\n" (see the script template's $__sshai_env line), so it gets its own
// decode path (decodePwshEnvDump) rather than forcing decodeEnvDump to
// serve both formats.
//
// ok is false when sentinel never appears in the filtered lines — e.g.
// the command was killed before the epilogue ran. out is then raw
// unchanged (CLIXML noise and all — the caller sees the same raw bytes a
// non-epilogue failure path would) and st is the zero State; the caller
// simply does not update its stored state.
func PwshParse(raw []byte, sentinel string) (out []byte, st State, ok bool) {
	lines := filterCLIXMLLines(string(raw))
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}

	out, rest, ok := splitAtSentinel(lines, sentinel)
	if !ok {
		return raw, State{}, false
	}

	if len(rest) > 0 {
		st.Cwd = rest[0]
	}
	if len(rest) > 1 {
		st.Env = decodePwshEnvDump(rest[1])
	}
	return out, st, true
}

// PwshParseNoState removes only output framing, never interpreting subsequent
// output as cwd/environment. Missing framing (e.g. truncation) retains raw bytes.
func PwshParseNoState(raw []byte, sentinel string) []byte {
	lines := filterCLIXMLLines(string(raw))
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	out, _, ok := splitAtSentinelLines(lines, sentinel, 0)
	if !ok {
		return raw
	}
	return out
}

// decodePwshEnvDump decodes b64 — the base64 form of UTF-8 "NAME=VALUE"
// entries joined by "\n" that the script template's $__sshai_env line
// produces from `Get-ChildItem env:` — into a name->value map. Each entry
// is split on the first '=' only, so a value containing '=' round-trips
// correctly. Unlike decodeEnvDump's NUL-separated `env -0` dump, this is
// pwsh's own newline-joined format, so it gets a separate decode path
// rather than one decoder distorting either.
func decodePwshEnvDump(b64 string) map[string]string {
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil
	}

	env := make(map[string]string)
	for _, entry := range strings.Split(string(decoded), "\n") {
		if entry == "" {
			continue
		}
		name, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		env[name] = value
	}
	return env
}
