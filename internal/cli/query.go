// internal/cli/query.go
package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"unicode/utf8"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/aprudkin/sshai/internal/config"
	"github.com/aprudkin/sshai/internal/delta"
)

// defaultQueryBudget is q/diff's own --budget default (500 tokens). This is
// deliberately independent of config.BudgetTokens (also 500 today, but that
// is `run`'s output budget and could diverge from this one in the future) —
// per the task brief, "this is q's own default, independent of config's run
// budget".
const (
	defaultQueryBudget = 500
	maxQueryBudget     = 1 << 18 // At four bytes per token, 1 MiB per stream.
	clipSuffix         = "\n… [output clipped at budget — raw tool output preserved nowhere, rerun with --budget N]"
)

func validQueryBudget(command string, tokens int, stderr io.Writer) bool {
	if tokens >= 1 && tokens <= maxQueryBudget {
		return true
	}
	fmt.Fprintf(stderr, "%s: --budget must be between 1 and %d tokens\n", command, maxQueryBudget)
	return false
}

// queryOutput retains only a prefix. A full Write count keeps exec's copy
// goroutine draining the pipe even after the retained output stops growing.
type queryOutput struct {
	buf     bytes.Buffer
	limit   int
	clipped bool
}

func (o *queryOutput) Write(p []byte) (int, error) {
	n := min(len(p), o.limit-o.buf.Len())
	if n > 0 {
		_, _ = o.buf.Write(p[:n])
	}
	o.clipped = o.clipped || n < len(p)
	return len(p), nil
}

func (o *queryOutput) writeTo(w io.Writer) {
	p := o.buf.Bytes()
	if o.clipped && len(p) > 0 {
		// Drop an incomplete final rune without rewriting the retained bytes.
		start := len(p) - 1
		for start > 0 && len(p)-start < utf8.UTFMax && !utf8.RuneStart(p[start]) {
			start--
		}
		if !utf8.FullRune(p[start:]) {
			p = p[:start]
		}
	}
	if len(p) > 0 {
		_, _ = w.Write(p)
	}
	if o.clipped {
		_, _ = io.WriteString(w, clipSuffix)
	}
}

// resolveArtifact opens the store's root and resolves id to its artifact
// file path, printing a distinct stderr message for each of the two ways a
// lookup can fail:
//   - unknown id: no such run was ever recorded.
//   - pruned id: the run is recorded (Meta is populated) but its artifact
//     bytes were reclaimed by retention (artifact.ErrPruned).
//
// Both are exit 96 (usage: the id given is not usable as-is) — the brief
// explicitly allows sharing the exit code as long as the messages differ,
// which is what lets a caller (human or agent) tell the two apart from
// stderr alone.
func resolveArtifact(store *artifact.Store, id string, cmdName string, stderr io.Writer) (path string, ok bool) {
	_, path, err := store.Get(id)
	if err != nil {
		if errors.Is(err, artifact.ErrPruned) {
			fmt.Fprintf(stderr, "%s: artifact %s has been pruned (metadata retained, data reclaimed by retention)\n", cmdName, id)
		} else {
			fmt.Fprintf(stderr, "%s: unknown artifact id %s: %v\n", cmdName, id, err)
		}
		return "", false
	}
	return path, true
}

// openQueryStore loads config (for its Root only — q/diff never touch
// config.BudgetTokens, see defaultQueryBudget) and opens the artifact store
// beneath it.
func openQueryStore() (*artifact.Store, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	store, err := artifact.OpenStore(cfg.Root)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	return store, nil
}

// Q implements `sshai q <id> -- <tool> <args...>`: it resolves id to its
// artifact's local file path and runs tool locally against it, with the
// path appended as tool's final argument, so an agent can grep/jq/awk a
// stored artifact without ever pulling its raw bytes back into context.
// Only a bounded prefix of each stream is retained; both pipes are drained.
// Normal exit codes are mirrored. If the tool cannot start or dies from a
// signal, Q reports exit 96.
func Q(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("q", flag.ContinueOnError)
	fs.SetOutput(stderr)
	budget := fs.Int("budget", defaultQueryBudget, "output budget in tokens (~bytes/4)")

	if err := fs.Parse(args); err != nil || !validQueryBudget("q", *budget, stderr) {
		return exitUsage
	}

	rest := fs.Args()
	before, after, found := splitAtDashDash(rest)
	if !found || len(before) != 1 || len(after) == 0 {
		fmt.Fprintln(stderr, "q: usage: sshai q [--budget N] <id> -- <tool> <args...>")
		return exitUsage
	}
	id := before[0]
	toolName, toolArgs := after[0], after[1:]

	toolPath, err := exec.LookPath(toolName)
	if err != nil {
		fmt.Fprintf(stderr, "q: tool %q not found in PATH: %v\n", toolName, err)
		return exitUsage
	}

	store, err := openQueryStore()
	if err != nil {
		fmt.Fprintf(stderr, "q: %v\n", err)
		return exitUsage
	}
	defer store.Close()

	path, ok := resolveArtifact(store, id, "q", stderr)
	if !ok {
		return exitUsage
	}

	// The path is appended as the FINAL argument, per the brief's exact
	// exec.Command(tool, append(args, path)...) shape — toolArgs is copied
	// first so the caller-supplied slice is never mutated by append.
	fullArgs := append(append([]string{}, toolArgs...), path)
	cmd := exec.Command(toolPath, fullArgs...) // #nosec G204 -- explicit q tool invocation uses LookPath and no shell.
	outBuf, errBuf := queryOutput{limit: *budget * 4}, queryOutput{limit: *budget * 4}
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()

	outBuf.writeTo(stdout)
	errBuf.writeTo(stderr)

	if runErr == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		code := exitErr.ExitCode()
		if code < 0 {
			// Negative means the tool died from a signal (ExitCode's own
			// documented contract), not a normal exit — passing that
			// straight to os.Exit would wrap to a nonsensical status (e.g.
			// -1 -> 255, indistinguishable from a real exit 255). Report it
			// and fall back to the reserved usage code instead of
			// mirroring a code that was never a real exit status.
			fmt.Fprintf(stderr, "q: %s: %v\n", toolName, exitErr)
			return exitUsage
		}
		return code
	}
	// The tool binary was found via LookPath but still failed to start
	// (e.g. permission denied, not actually executable) — not one of the
	// reserved policy/transport codes, so this falls back to usage.
	fmt.Fprintf(stderr, "q: run %s: %v\n", toolName, runErr)
	return exitUsage
}

// Diff renders a budgeted unified diff between stored artifacts, or reports
// "no difference". Differing inputs must fit delta's size and line limits.
func Diff(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	budget := fs.Int("budget", defaultQueryBudget, "output budget in tokens (~bytes/4)")

	if err := fs.Parse(args); err != nil || !validQueryBudget("diff", *budget, stderr) {
		return exitUsage
	}

	rest := fs.Args()
	if len(rest) != 2 {
		fmt.Fprintln(stderr, "diff: usage: sshai diff [--budget N] <id1> <id2>")
		return exitUsage
	}
	id1, id2 := rest[0], rest[1]

	store, err := openQueryStore()
	if err != nil {
		fmt.Fprintf(stderr, "diff: %v\n", err)
		return exitUsage
	}
	defer store.Close()

	path1, ok := resolveArtifact(store, id1, "diff", stderr)
	if !ok {
		return exitUsage
	}
	path2, ok := resolveArtifact(store, id2, "diff", stderr)
	if !ok {
		return exitUsage
	}

	out := queryOutput{limit: *budget * 4}
	if err := delta.DiffFiles(&out, path1, path2, id1, id2); err != nil {
		fmt.Fprintf(stderr, "diff: %v\n", err)
		return exitUsage
	}

	// Explicit IDs may cross modes; never infer a legacy record was no-state.
	meta1, _, err1 := store.Get(id1)
	meta2, _, err2 := store.Get(id2)
	if err1 != nil || err2 != nil {
		fmt.Fprintln(stderr, "diff: metadata became unavailable")
		return exitUsage
	}
	mode1, mode2 := meta1.ShellStateMode, meta2.ShellStateMode
	if mode1 == "" {
		mode1 = "unknown"
	}
	if mode2 == "" {
		mode2 = "unknown"
	}
	if mode1 != mode2 || mode1 == "unknown" {
		fmt.Fprintf(stdout, "shell-state: %s=%s %s=%s\n", id1, mode1, id2, mode2)
	}

	if out.buf.Len() == 0 {
		fmt.Fprintln(stdout, "no difference")
		return 0
	}

	// Exit 0 here too, deliberately: the brief only pins the identical
	// case's exit code, and this is a query tool for an agent to read
	// output from, not POSIX diff(1) — a caller expecting diff(1)'s exit 1
	// on a non-empty diff will not get it. If that distinction ever
	// matters to a caller, it's already visible in the output itself
	// ("no difference" line vs. a printed diff).
	out.writeTo(stdout)
	return 0
}
