// internal/delta/delta.go
package delta

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/pmezard/go-difflib/difflib"
)

// Key identifies the exact command on the same host in the same context.
// Body-file runs pass "body:"+sha256hex(body)[:16] as command.
func Key(host, ctx, command string) string {
	// Old keys could contain runs whose commands only looked equal after
	// whitespace normalization, so do not reuse that namespace.
	sum := sha256.Sum256([]byte("exact\x00" + host + "\x00" + ctx + "\x00" + command))
	return hex.EncodeToString(sum[:8])
}

const (
	maxDiffBytes = 1 << 20
	maxDiffLines = 2000
)

var errDiffLimit = fmt.Errorf("unified diff skipped: limit is %d MiB and %d lines per artifact", maxDiffBytes>>20, maxDiffLines)

type diffInput struct {
	file  *os.File
	data  []byte
	size  int64
	label string
}

func openDiffInput(path, label string) (diffInput, error) {
	f, err := os.Open(path) // #nosec G304 -- the path comes from the artifact store.
	if err != nil {
		return diffInput{}, fmt.Errorf("read %s: %w", label, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return diffInput{}, fmt.Errorf("read %s: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return diffInput{}, fmt.Errorf("read %s: not a regular file", label)
	}
	return diffInput{file: f, size: info.Size(), label: label}, nil
}

// chunk reads exactly the requested span or returns a view into an existing
// in-memory artifact. Callers use the size of the opened artifact as the bound.
func (in diffInput) chunk(buf []byte, offset int64) ([]byte, error) {
	if in.file == nil {
		return in.data[offset : offset+int64(len(buf))], nil
	}
	if len(buf) > 0 {
		if _, err := in.file.ReadAt(buf, offset); err != nil {
			return nil, fmt.Errorf("read %s: %w", in.label, err)
		}
	}
	return buf, nil
}

func (in diffInput) readSmall() ([]byte, error) {
	if in.file == nil {
		return in.data, nil
	}
	return in.chunk(make([]byte, int(in.size)), 0)
}

func exceedsLineLimit(data []byte) bool {
	lines := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	return lines > maxDiffLines
}

func writeDiff(w io.Writer, old, new diffInput, oldID, newID string) error {
	if old.size > maxDiffBytes || new.size > maxDiffBytes {
		if old.size != new.size {
			return errDiffLimit
		}
		// The large-input path never creates line slices. Read to the first
		// mismatch, or to the end of both artifacts to prove equality.
		var oldBuf, newBuf [32 << 10]byte
		for offset := int64(0); offset < old.size; {
			n := min(int64(len(oldBuf)), old.size-offset)
			a, err := old.chunk(oldBuf[:n], offset)
			if err != nil {
				return err
			}
			b, err := new.chunk(newBuf[:n], offset)
			if err != nil {
				return err
			}
			if !bytes.Equal(a, b) {
				return errDiffLimit
			}
			offset += n
		}
		return nil
	}

	a, err := old.readSmall()
	if err != nil {
		return err
	}
	b, err := new.readSmall()
	if err != nil {
		return err
	}
	if bytes.Equal(a, b) {
		return nil
	}
	if exceedsLineLimit(a) || exceedsLineLimit(b) {
		return errDiffLimit
	}

	if err := difflib.WriteUnifiedDiff(w, difflib.UnifiedDiff{
		A:        difflib.SplitLines(string(a)),
		B:        difflib.SplitLines(string(b)),
		FromFile: oldID,
		ToFile:   newID,
		Context:  3,
	}); err != nil {
		return fmt.Errorf("compute diff against %s: %w", oldID, err)
	}
	return nil
}

// DiffFiles writes a bounded-input unified diff between two stored artifacts.
// Identical content produces no output, even above the diff input limits.
func DiffFiles(w io.Writer, oldPath, newPath, oldID, newID string) error {
	old, err := openDiffInput(oldPath, "artifact "+oldID)
	if err != nil {
		return err
	}
	defer old.file.Close()

	new, err := openDiffInput(newPath, "artifact "+newID)
	if err != nil {
		return err
	}
	defer new.file.Close()

	err = writeDiff(w, old, new, oldID, newID)
	if errors.Is(err, errDiffLimit) {
		return fmt.Errorf("%w; inspect with `sshai q %s -- head -c 4096` and `sshai q %s -- head -c 4096`", err, oldID, newID)
	}
	return err
}

// deltaClipSuffix is appended when Render's diff is trimmed to fit
// budgetTokens. Unlike cli's q/diff clipSuffix, the raw bytes are not lost —
// the full new artifact is always stored (run.go's own invariant), so the
// message points at `sshai diff` instead of claiming the data is gone.
const deltaClipSuffix = "\n… [diff clipped at budget — full artifacts kept, rerun with --budget N or `sshai diff <old> <new>`]"

// Render summarizes unchanged artifacts or renders a budgeted unified diff.
// Oversized differing inputs get an inspection hint instead of a diff.
func Render(prevPath string, newData []byte, prevID string, prevTs time.Time, budgetTokens int) (string, error) {
	old, err := openDiffInput(prevPath, "previous artifact "+prevPath)
	if err != nil {
		return "", err
	}
	defer old.file.Close()

	var diff strings.Builder
	err = writeDiff(&diff, old, diffInput{data: newData, size: int64(len(newData))}, prevID, "new")
	if errors.Is(err, errDiffLimit) {
		return fmt.Sprintf("%s; inspect with `sshai q %s -- head -c 4096` and the same query for the new artifact ID above", err, prevID), nil
	}
	if err != nil {
		return "", err
	}
	if diff.Len() == 0 {
		return fmt.Sprintf("no change since %s (%s)", prevID, humanizeAge(time.Since(prevTs))), nil
	}
	return trimToBudget(diff.String(), budgetTokens), nil
}

// humanizeAge renders d as a short "<N><unit> ago" string, e.g. "3m ago" or
// "2h ago" — matching the design doc's `no change since a12 (3m ago)`
// example. artifact.HumanDuration (used for a run's own duration) only
// covers the ms/s range and has no "ago" framing, so a delta age — which
// can span minutes, hours or days between runs of the same command — needs
// this small local humanizer instead.
func humanizeAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// trimToBudget clips the diff on a UTF-8 rune boundary. A nonpositive
// resolved run budget suppresses the diff body, but not the inspection hint.
func trimToBudget(s string, budgetTokens int) string {
	if budgetTokens <= 0 {
		return strings.TrimPrefix(deltaClipSuffix, "\n")
	}
	if artifact.EstTokens([]byte(s)) <= budgetTokens {
		return s
	}
	// The preceding size comparison guarantees multiplication cannot overflow.
	maxBytes := budgetTokens * 4
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes] + deltaClipSuffix
}
