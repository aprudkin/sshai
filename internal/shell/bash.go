// internal/shell/bash.go
package shell

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
)

// State captures a bash session's working directory and export
// environment. BashWrap re-injects a State's Cwd and a diff of its Env
// (see EnvRestoreSet) before running a command, and BashParse recovers a
// fresh State from that command's trap-EXIT epilogue output.
type State struct {
	Cwd string
	Env map[string]string
}

// shq single-quotes s for safe embedding as one word in a POSIX shell
// command line, closing and reopening the quote around any embedded
// single quote (the standard close-quote/backslash-quote/open-quote
// idiom). No other character needs escaping inside single quotes, so
// this is safe for arbitrary s.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// POSIXShellInvocation builds the remote bootstrap for an explicitly selected
// POSIX shell. The wrapped command remains on stdin: the bootstrap uses -c
// only to exec the selected shell again with -s, so no command body enters SSH
// argv.
func POSIXShellInvocation(path string) string {
	return shq(path) + " -c " + shq("exec "+shq(path)+" -s")
}

// NewSentinel returns a fresh, unpredictable marker line used to
// delimit a wrapped script's real output from the state its epilogue
// appends (see BashWrap, BashParse). The random suffix keeps a sentinel
// from colliding with a line the wrapped command happens to print.
func NewSentinel() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		panic("shell: crypto/rand unavailable: " + err.Error())
	}
	return "__SSHAI_" + hex.EncodeToString(buf) + "__"
}

// BashWrap wraps body in a trap-EXIT epilogue that runs on every exit
// path out of the body and prints, after the command's own output: a blank
// line, the sentinel, the remote cwd, and a base64-encoded `env -0` dump,
// all consumed by BashParse. If a snapshot fails, no state frame is emitted
// and the body's exit status is preserved. Before body runs, it restores
// st.Cwd (when non-empty, aborting if unavailable) and re-exports every
// variable in restore, sorted by name so the generated script is
// deterministic across runs with the same inputs. The returned bytes are
// meant for `bash -s` on stdin, keeping body text out of interpreter argv.
// This is argv protection, not secret handling: captured output can retain
// body-derived data and is not redacted. Do not embed secret values in body.
func BashWrap(body string, st State, restore map[string]string, sentinel string) []byte {
	return BashWrapFollow(body, st, restore, sentinel, "")
}

// BashWrapFollow adds a control line immediately before the user body
// when marker is nonempty.
func BashWrapFollow(body string, st State, restore map[string]string, sentinel, marker string) []byte {
	return bashWrap(body, st, restore, sentinel, marker, true)
}

// BashWrapNoState uses only POSIX shell syntax and builtins. It frames
// output without restoring or collecting cwd/environment. The child still
// inherits its normal cwd and process environment.
func BashWrapNoState(body, sentinel, marker string) []byte {
	return bashWrap(body, State{}, nil, sentinel, marker, false)
}

func bashWrap(body string, st State, restore map[string]string, sentinel, marker string, captureState bool) []byte {
	var b strings.Builder

	if st.Cwd != "" {
		b.WriteString("if ! cd " + shq(st.Cwd) + " 2>/dev/null; then\n")
		b.WriteString("  printf 'sshai: could not restore saved working directory: %s\\n' " + shq(st.Cwd) + "\n")
		b.WriteString("  exit 1\nfi\n")
	}

	b.WriteString("__sshai_epilogue() {\n")
	b.WriteString("  __sshai_rc=$?\n")
	if captureState {
		// POSIX pipelines have no pipefail. Send upstream failures around
		// the pipeline through fd 3, using a byte outside the base64 alphabet.
		b.WriteString(`  if __sshai_cwd=$(pwd) && __sshai_env=$(
    {
      { command env -0 || printf '!' >&3; } |
        { command base64 || printf '!' >&3; } |
        command tr -d '\n'
    } 3>&1
  ); then
    case "$__sshai_env" in
      *'!'*) ;;
      *) printf '\n%s\n%s\n%s\n' ` + shq(sentinel) + ` "$__sshai_cwd" "$__sshai_env"
         exit "$__sshai_rc" ;;
    esac
  fi
  printf '\n%s\n' 'sshai: could not capture shell state'
`)
	} else {
		b.WriteString("  printf '\\n%s\\n' " + shq(sentinel) + "\n")
	}
	b.WriteString("  exit \"$__sshai_rc\"\n")
	b.WriteString("}\n")
	b.WriteString("trap __sshai_epilogue EXIT\n")

	names := make([]string, 0, len(restore))
	for name := range restore {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b.WriteString("export " + name + "=" + shq(restore[name]) + "\n")
	}

	if marker != "" {
		b.WriteString("printf '%s\\n' " + shq(marker) + "\n")
		// In follow mode local SSH stderr is deliberately not streamed. Combine
		// the body's stderr remotely so user output still arrives on stdout.
		b.WriteString("{\n:\n") // A comment-only body still needs a nonempty group.
		b.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			b.WriteString("\n")
		}
		b.WriteString("} 2>&1\n")
		return []byte(b.String())
	}
	b.WriteString(body)

	return []byte(b.String())
}

// BashParse splits the raw output of a BashWrap-wrapped script into the
// command's real output and the state its trap-EXIT epilogue appended.
// It scans from the end for the last line exactly equal to sentinel —
// this finds the final state marker even if the command's own output
// happens to contain the same text. out excludes the epilogue's own
// leading blank line (from its `printf '\n%s\n'`) and its three state
// lines, but retains any descendant output after them. The two lines that follow
// the sentinel are the cwd and the base64 env -0 dump; a missing
// trailing newline after either is tolerated since it only changes
// whether an extra empty line trails the split.
//
// ok is false when sentinel never appears in raw — e.g. the command was
// killed before the epilogue ran. out is then raw unchanged and st is
// the zero State; the caller simply does not update its stored state.
func BashParse(raw []byte, sentinel string) (out []byte, st State, ok bool) {
	lines := strings.Split(string(raw), "\n")

	out, rest, ok := splitAtSentinel(lines, sentinel)
	if !ok {
		return raw, State{}, false
	}

	if len(rest) > 0 {
		st.Cwd = rest[0]
	}
	if len(rest) > 1 {
		st.Env = decodeEnvDump(rest[1])
	}
	return out, st, true
}

// BashParseNoState removes the last exact sentinel line and its framing
// newline, retaining output after the frame. Without a sentinel it returns
// raw unchanged.
func BashParseNoState(raw []byte, sentinel string) []byte {
	for end := len(raw); ; {
		start := bytes.LastIndexByte(raw[:end], '\n') + 1
		if string(raw[start:end]) == sentinel {
			before := raw[:max(start-1, 0)]
			if end+1 >= len(raw) {
				return before
			}
			if len(before) == 0 {
				return raw[end+1:]
			}
			return slices.Concat(before, raw[end+1:])
		}
		if start == 0 {
			return raw
		}
		end = start - 1
	}
}

// splitAtSentinel scans lines from the end for the last line exactly
// equal to sentinel. It removes the marker, cwd and encoded env dump,
// retaining output both before the epilogue and after its final newline.
// Descendants can keep writing after the direct shell's epilogue. The
// lines following the sentinel are returned as rest for state parsing. ok is
// false when sentinel never appears in lines, in which case out and rest
// are both nil — shared by BashParse and PwshParse, whose state lines
// carry differently-encoded env dumps but split off the same way.
func splitAtSentinel(lines []string, sentinel string) (out []byte, rest []string, ok bool) {
	return splitAtSentinelLines(lines, sentinel, 2)
}

// splitAtSentinelLines retains output after the specified number of state lines.
// A no-state wrapper has only framing and passes zero.
func splitAtSentinelLines(lines []string, sentinel string, stateLines int) (out []byte, rest []string, ok bool) {
	idx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i] == sentinel {
			idx = i
			break
		}
	}
	if idx == -1 {
		return nil, nil, false
	}
	body := strings.Join(lines[:idx], "\n")
	if next := idx + 1 + stateLines; next < len(lines) {
		body += strings.Join(lines[next:], "\n")
	}
	return []byte(body), lines[idx+1:], true
}

// decodeEnvDump decodes b64 — the base64 form of a NUL-separated
// `env -0` dump — into a name->value map. Each entry is split on the
// first '=' only, so a value containing '=' round-trips correctly. The
// dump's trailing NUL produces one empty entry after splitting on
// '\x00'; it is skipped rather than treated as a malformed variable.
func decodeEnvDump(b64 string) map[string]string {
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil
	}

	env := make(map[string]string)
	for _, entry := range strings.Split(string(decoded), "\x00") {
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
