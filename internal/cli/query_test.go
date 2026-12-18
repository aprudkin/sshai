// internal/cli/query_test.go
package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aprudkin/sshai/internal/artifact"
)

func TestMain(m *testing.M) {
	switch os.Getenv("SSHAI_QUERY_TEST_HELPER") {
	case "cat":
		os.Exit(queryTestCat(os.Args[1:]))
	case "grep":
		os.Exit(queryTestGrep(os.Args[1:]))
	case "flood":
		chunk := strings.Repeat("x", 32<<10)
		for i, w := range []*os.File{os.Stdout, os.Stderr} {
			prefix := []string{"abcé", "xyzé"}[i]
			if _, err := w.WriteString(prefix); err != nil {
				os.Exit(3)
			}
			for range 64 {
				if _, err := w.WriteString(chunk); err != nil {
					os.Exit(3)
				}
			}
		}
		os.Exit(37)
	case "signal":
		p, err := os.FindProcess(os.Getpid())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := p.Signal(os.Kill); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		time.Sleep(time.Second)
		os.Exit(1)
	default:
		os.Exit(m.Run())
	}
}

func queryTestTool(t *testing.T, mode string) string {
	t.Helper()
	t.Setenv("SSHAI_QUERY_TEST_HELPER", mode)
	return os.Args[0]
}

func queryTestCat(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "missing artifact path")
		return 2
	}
	data, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, _ = os.Stdout.Write(data)
	return 0
}

func queryTestGrep(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: grep PATTERN PATH")
		return 2
	}
	pattern := args[0]
	data, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	matched := false
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if strings.Contains(line, pattern) {
			_, _ = io.WriteString(os.Stdout, line)
			matched = true
		}
	}
	if !matched {
		return 1
	}
	return 0
}

// newQueryTestStore opens a store rooted at a fresh t.TempDir() (via
// SSHAI_ROOT, matching config.Load()'s own precedence) and saves two
// artifacts that differ by exactly one line, returning their ids.
func newQueryTestStore(t *testing.T) (root, id1, id2 string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("SSHAI_ROOT", root)

	st, err := artifact.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m1, err := st.Save(artifact.Meta{Host: "h1", Ctx: "default", Command: "cat f1", Ts: time.Now()}, "k1", []byte("alpha\nbeta\n"))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := st.Save(artifact.Meta{Host: "h1", Ctx: "default", Command: "cat f2", Ts: time.Now()}, "k2", []byte("alpha\ngamma\n"))
	if err != nil {
		t.Fatal(err)
	}
	return root, m1.ID, m2.ID
}

func TestQRunsLocalToolOverArtifact(t *testing.T) {
	_, id1, _ := newQueryTestStore(t)
	tool := queryTestTool(t, "grep")

	var out, errB bytes.Buffer
	rc := Q([]string{id1, "--", tool, "beta"}, &out, &errB)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errB.String())
	}
	if !strings.Contains(out.String(), "beta") {
		t.Fatalf("stdout missing %q: %q", "beta", out.String())
	}
	if strings.Contains(out.String(), "gamma") {
		t.Fatalf("stdout must not contain %q (wrong artifact): %q", "gamma", out.String())
	}
}

func TestQDrainsBothStreamsAfterClipping(t *testing.T) {
	_, id, _ := newQueryTestStore(t)
	tool := queryTestTool(t, "flood")

	var out, errOut bytes.Buffer
	if rc := Q([]string{"--budget", "1", id, "--", tool}, &out, &errOut); rc != 37 {
		t.Fatalf("exit = %d, want child's exit 37; stderr = %q", rc, &errOut)
	}
	if out.String() != "abc"+clipSuffix || errOut.String() != "xyz"+clipSuffix {
		t.Fatalf("stdout = %q, stderr = %q; want independent rune-safe prefixes and clip notices", &out, &errOut)
	}
}

func TestQueryBudgetRejectsOutOfRange(t *testing.T) {
	for _, cmd := range []struct {
		name string
		run  func([]string, io.Writer, io.Writer) int
		args []string
	}{
		{"q", Q, []string{"a1", "--", "cat"}},
		{"diff", Diff, []string{"a1", "a2"}},
	} {
		for _, invalid := range []string{"0", "-1", "262145"} {
			t.Run(cmd.name+"/"+invalid, func(t *testing.T) {
				var stderr bytes.Buffer
				rc := cmd.run(append([]string{"--budget", invalid}, cmd.args...), io.Discard, &stderr)
				if rc != 96 || !strings.Contains(stderr.String(), "--budget must be between 1 and 262144 tokens") {
					t.Fatalf("exit = %d, stderr = %q; want budget usage error", rc, &stderr)
				}
			})
		}
	}
}

func TestQUnknownIDExits96(t *testing.T) {
	newQueryTestStore(t)
	tool := queryTestTool(t, "grep")

	var out, errB bytes.Buffer
	rc := Q([]string{"a999", "--", tool, "beta"}, &out, &errB)
	if rc != 96 {
		t.Fatalf("rc=%d, want 96; stderr=%s", rc, errB.String())
	}
	if errB.String() == "" {
		t.Fatal("expected an error message on stderr for an unknown id")
	}
}

func TestDiffShowsAddedAndRemovedLines(t *testing.T) {
	_, id1, id2 := newQueryTestStore(t)

	var out, errB bytes.Buffer
	rc := Diff([]string{id1, id2}, &out, &errB)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errB.String())
	}
	if !strings.Contains(out.String(), "-beta") {
		t.Fatalf("diff missing removed line %q: %q", "-beta", out.String())
	}
	if !strings.Contains(out.String(), "+gamma") {
		t.Fatalf("diff missing added line %q: %q", "+gamma", out.String())
	}
}

func TestDiffOfArtifactWithItselfPrintsNoDifference(t *testing.T) {
	_, id1, _ := newQueryTestStore(t)

	var out, errB bytes.Buffer
	rc := Diff([]string{id1, id1}, &out, &errB)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errB.String())
	}
	if !strings.Contains(out.String(), "no difference") {
		t.Fatalf("stdout = %q, want it to contain %q", out.String(), "no difference")
	}
}

func TestDiffLargeArtifactsWithSameSize(t *testing.T) {
	root, id1, id2 := newQueryTestStore(t)
	const size = 1<<20 + 1
	var paths []string
	for _, id := range []string{id1, id2} {
		path := filepath.Join(root, "art", id)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Truncate(size)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("prepare %s: truncate=%v close=%v", id, err, closeErr)
		}
		paths = append(paths, path)
	}

	var out, stderr bytes.Buffer
	if rc := Diff([]string{id1, id2}, &out, &stderr); rc != 0 || !strings.Contains(out.String(), "no difference") {
		t.Fatalf("identical artifacts: exit=%d, stdout=%q, stderr=%q", rc, &out, &stderr)
	}

	f, err := os.OpenFile(paths[1], os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{'x'}, size-1)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("change final byte: write=%v close=%v", err, closeErr)
	}

	out.Reset()
	stderr.Reset()
	if rc := Diff([]string{id1, id2}, &out, &stderr); rc != 96 ||
		!strings.Contains(stderr.String(), "sshai q "+id1+" -- head -c 4096") ||
		!strings.Contains(stderr.String(), "sshai q "+id2+" -- head -c 4096") ||
		strings.Contains(out.String(), "no difference") {
		t.Fatalf("large differing artifacts: exit=%d, stdout=%q, stderr=%q", rc, &out, &stderr)
	}
}

// TestQBudgetTrimAppendsClipMessage covers the trim path directly: a
// --budget too small for the tool's own output must clip it and append the
// brief's exact clip message, not silently truncate.
func TestQBudgetTrimAppendsClipMessage(t *testing.T) {
	_, id1, _ := newQueryTestStore(t)
	tool := queryTestTool(t, "cat")

	var out, errB bytes.Buffer
	rc := Q([]string{"--budget", "1", id1, "--", tool}, &out, &errB)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errB.String())
	}
	if !strings.Contains(out.String(), "output clipped at budget") {
		t.Fatalf("stdout not clipped despite --budget 1: %q", out.String())
	}
	if strings.Contains(out.String(), "beta") {
		t.Fatalf("clipped output should not still contain the tail of the artifact: %q", out.String())
	}
}

// markPruned flips the given artifact's row to pruned=1 directly in SQLite
// (mirroring internal/artifact's own TestGetUnknownAndPruned, since there is
// no exported "prune" API yet — gc/retention is a later task), simulating
// artifact.ErrPruned's "metadata intact, bytes gone" state for Q/Diff.
func markPruned(t *testing.T, root, id string) {
	t.Helper()
	st, err := artifact.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB.Exec(`UPDATE runs SET pruned=1 WHERE art_id=?`, id); err != nil {
		t.Fatal(err)
	}
}

// TestQPrunedIDExits96WithDistinctMessage covers the pruned branch of
// resolveArtifact: same exit code as an unknown id (96, per the brief) but
// a message that names the id as pruned rather than unknown, so a caller
// can tell the two apart from stderr alone.
func TestQPrunedIDExits96WithDistinctMessage(t *testing.T) {
	root, id1, _ := newQueryTestStore(t)
	markPruned(t, root, id1)
	tool := queryTestTool(t, "grep")

	var out, errB bytes.Buffer
	rc := Q([]string{id1, "--", tool, "beta"}, &out, &errB)
	if rc != 96 {
		t.Fatalf("rc=%d, want 96; stderr=%s", rc, errB.String())
	}
	if !strings.Contains(errB.String(), "pruned") {
		t.Fatalf("stderr must name %s as pruned, got %q", id1, errB.String())
	}
	if strings.Contains(errB.String(), "unknown") {
		t.Fatalf("pruned id must not be reported as unknown: %q", errB.String())
	}
}

// TestDiffPrunedIDExits96WithDistinctMessage is Diff's counterpart to
// TestQPrunedIDExits96WithDistinctMessage.
func TestDiffPrunedIDExits96WithDistinctMessage(t *testing.T) {
	root, id1, id2 := newQueryTestStore(t)
	markPruned(t, root, id2)

	var out, errB bytes.Buffer
	rc := Diff([]string{id1, id2}, &out, &errB)
	if rc != 96 {
		t.Fatalf("rc=%d, want 96; stderr=%s", rc, errB.String())
	}
	if !strings.Contains(errB.String(), "pruned") {
		t.Fatalf("stderr must name %s as pruned, got %q", id2, errB.String())
	}
}

// TestQMissingToolBinaryExits96 covers the exec.LookPath failure branch:
// a tool name that resolves to nothing on PATH must fail with the reserved
// usage exit code, not a transport or generic error code.
func TestQMissingToolBinaryExits96(t *testing.T) {
	_, id1, _ := newQueryTestStore(t)

	var out, errB bytes.Buffer
	rc := Q([]string{id1, "--", "definitely-not-a-real-tool-xyz"}, &out, &errB)
	if rc != 96 {
		t.Fatalf("rc=%d, want 96; stderr=%s", rc, errB.String())
	}
	if errB.String() == "" {
		t.Fatal("expected an error message on stderr for a missing tool binary")
	}
}

// TestQBudgetTrimIsValidUTF8AtMultiByteBoundary guards queryOutput's
// rune-boundary backoff: a raw byte cut at budgetTokens*4 can land inside a
// multi-byte rune (this tool's remote output is arbitrary UTF-8 — Cyrillic
// hostnames, pwsh CLIXML, etc.), which would hand the agent an invalid,
// mojibake-producing string. The artifact is 50 repeats of "привет мир "
// (Cyrillic is 2-byte UTF-8; the trailing ASCII space shifts alignment
// every repeat), and --budget 4 is not an arbitrary small number: it was
// picked by computing the byte layout by hand and confirming maxBytes=16
// lands on a continuation byte (the second byte of "и") rather than a rune
// start — i.e. the naive cut this test guards against is a real, verified
// failure mode here, not a hoped-for one.
func TestQBudgetTrimIsValidUTF8AtMultiByteBoundary(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SSHAI_ROOT", root)
	st, err := artifact.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	cyrillic := strings.Repeat("привет мир ", 50)
	m, err := st.Save(artifact.Meta{Host: "h1", Ctx: "default", Command: "cat", Ts: time.Now()}, "k1", []byte(cyrillic))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	tool := queryTestTool(t, "cat")

	var out, errB bytes.Buffer
	rc := Q([]string{"--budget", "4", m.ID, "--", tool}, &out, &errB)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errB.String())
	}
	if !strings.Contains(out.String(), "output clipped at budget") {
		t.Fatalf("expected a clip with --budget 4 against %d bytes of Cyrillic: %q", len(cyrillic), out.String())
	}
	if !utf8.ValidString(out.String()) {
		t.Fatalf("clipped output is not valid UTF-8: %q", out.String())
	}
}

// signalKillTr is not a transport fake — Q never touches the network — it
// just names what this test targets: cmd.Run()'s error path when the local
// tool dies from a signal rather than exiting normally, where ExitCode()
// returns a negative number per its own documented contract.
//
// TestQSignalKilledToolExits96NotNegative covers that branch: passing a
// negative "exit code" straight to os.Exit would wrap to a nonsensical
// status (e.g. -1 -> 255, indistinguishable from a real exit 255), so Q
// must recognize it and fall back to the reserved usage code instead.
func TestQSignalKilledToolExits96NotNegative(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose POSIX signal termination as a negative process exit code")
	}
	_, id1, _ := newQueryTestStore(t)
	tool := queryTestTool(t, "signal")

	var out, errB bytes.Buffer
	rc := Q([]string{id1, "--", tool}, &out, &errB)
	if rc != 96 {
		t.Fatalf("rc=%d, want 96 (usage) for a signal-killed tool; stderr=%s", rc, errB.String())
	}
	if errB.String() == "" {
		t.Fatal("expected an error message on stderr for a signal-killed tool")
	}
}
