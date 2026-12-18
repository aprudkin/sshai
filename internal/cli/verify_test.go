package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aprudkin/sshai/internal/artifact"
)

const (
	verifyTestBody    = "private captured data"
	verifyTestCommand = "private command text"
	verifyTestDiag    = "private SSH diagnostic"
)

type verifyTestReport struct {
	SchemaVersion    string            `json:"schema_version"`
	ID               string            `json:"id"`
	ExpectedHost     string            `json:"expected_host"`
	Valid            bool              `json:"valid"`
	CommandSucceeded bool              `json:"command_succeeded"`
	Checks           map[string]string `json:"checks"`
	Issues           []string          `json:"issues"`
	Receipt          map[string]any    `json:"receipt"`
}

func saveVerifyTestRun(t *testing.T, change func(*artifact.Meta)) (*artifact.Store, artifact.Meta) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("SSHAI_ROOT", root)
	store, err := artifact.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	meta := artifact.Meta{
		Host: "web01", Ctx: "deploy", Command: verifyTestCommand, Interpreter: "/bin/ash",
		Ts: time.Date(2026, 12, 4, 7, 6, 7, 987654321, time.FixedZone("UTC+2", 2*60*60)),
	}
	if change != nil {
		change(&meta)
	}
	meta, err = store.Save(meta, "receipt-case", []byte(verifyTestBody))
	if err != nil {
		t.Fatal(err)
	}
	return store, meta
}

func readVerifyTestReport(t *testing.T, wantCode int, args ...string) verifyTestReport {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := Verify(args, &stdout, &stderr); code != wantCode || stderr.Len() != 0 {
		t.Fatalf("Verify(%q) = %d, want %d; stdout=%s stderr=%s", args, code, wantCode, &stdout, &stderr)
	}
	for _, secret := range []string{verifyTestBody, verifyTestCommand, verifyTestDiag} {
		if strings.Contains(stdout.String(), secret) {
			t.Fatalf("verify exposed %q: %s", secret, &stdout)
		}
	}
	var report verifyTestReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode verification result: %v; stdout=%s", err, &stdout)
	}
	return report
}

func TestVerifyReceipt(t *testing.T) {
	store, meta := saveVerifyTestRun(t, nil)
	run := makeResultEntryV2(store.Root, meta.Host, newSavedRunOutcome(meta))
	for _, args := range [][]string{
		{"--host", meta.Host, meta.ID, "--json"},
		{"--json", meta.ID, "--host=" + meta.Host},
	} {
		r := readVerifyTestReport(t, 0, args...)
		if r.SchemaVersion != "v1" || r.ID != meta.ID || r.ExpectedHost != meta.Host ||
			!r.Valid || !r.CommandSucceeded || r.Issues == nil || len(r.Issues) != 0 {
			t.Fatalf("unexpected success report: %+v", r)
		}
		for _, field := range []string{"metadata", "host", "regular_file", "size", "sha256", "not_truncated", "exit", "no_errors"} {
			if r.Checks[field] != "pass" {
				t.Errorf("check %q = %q, want pass", field, r.Checks[field])
			}
		}
		wantReceipt := map[string]any{
			"id": meta.ID, "host": "web01", "ctx": "deploy", "ts": "2026-12-04T05:06:07Z",
			"bytes": float64(len(verifyTestBody)), "sha256": meta.SHA256,
			"interpreter": "/bin/ash", "exit": float64(0), "truncated": false,
			"transport_error": "", "setup_error": "", "local_error": "",
		}
		if run.Ts != r.Receipt["ts"] {
			t.Fatalf("run ts=%s differs from verify ts=%v", run.Ts, r.Receipt["ts"])
		}
		if !reflect.DeepEqual(r.Receipt, wantReceipt) {
			t.Errorf("receipt = %#v, want %#v", r.Receipt, wantReceipt)
		}
	}
}

func TestVerifyAcceptsEmptyLegacyCapture(t *testing.T) {
	store, base := saveVerifyTestRun(t, nil)
	meta, err := store.Save(artifact.Meta{Host: base.Host, Ctx: base.Ctx, Ts: base.Ts}, "legacy", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := readVerifyTestReport(t, 0, "--json", "--", meta.ID)
	if !r.Valid || !r.CommandSucceeded || r.Checks["host"] != "skipped" ||
		r.Receipt["bytes"] != float64(0) || r.Receipt["interpreter"] != "" {
		t.Errorf("unexpected empty legacy capture result: %+v", r)
	}
}

func TestVerifySeparatesIntegrityFromCommandOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, host, issue, check string
		change                   func(*artifact.Meta)
		valid, succeeded         bool
	}{
		{name: "different host", host: "WEB01", issue: "host_mismatch", check: "host", succeeded: true},
		{name: "truncated", issue: "truncated", check: "not_truncated", valid: true, succeeded: true,
			change: func(m *artifact.Meta) { m.Truncated = true }},
		{name: "nonzero exit", issue: "command_exit", check: "exit", valid: true,
			change: func(m *artifact.Meta) { m.Exit = 23 }},
		{name: "transport", issue: "transport_error", check: "no_errors", valid: true,
			change: func(m *artifact.Meta) { m.TransportErr, m.TransportDiagnostic = "timeout", verifyTestDiag }},
		{name: "setup", issue: "setup_error", check: "no_errors", valid: true,
			change: func(m *artifact.Meta) { m.SetupErr, m.SetupDiagnostic = "windows-shell", verifyTestDiag }},
		{name: "local", issue: "local_error", check: "no_errors", valid: true,
			change: func(m *artifact.Meta) { m.LocalError = "start" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, meta := saveVerifyTestRun(t, tc.change)
			args := []string{meta.ID, "--json"}
			if tc.host != "" {
				args = append(args, "--host", tc.host)
			}
			r := readVerifyTestReport(t, 1, args...)
			if r.Valid != tc.valid || r.CommandSucceeded != tc.succeeded || !slices.Equal(r.Issues, []string{tc.issue}) ||
				r.Checks[tc.check] != "fail" || r.Checks["sha256"] != "pass" || r.Receipt == nil {
				t.Errorf("unexpected failure report: %+v", r)
			}
		})
	}
}

func TestVerifyRejectsUnavailableOrAlteredEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		issues                    []string
		metadata, file, size, sha string
		haveReceipt               bool
	}{
		{"unknown", []string{"unknown_id"}, "fail", "skipped", "skipped", "skipped", false},
		{"pruned", []string{"pruned"}, "pass", "fail", "skipped", "skipped", true},
		{"missing", []string{"missing_artifact"}, "pass", "fail", "skipped", "skipped", true},
		{"same-size edit", []string{"sha256_mismatch"}, "pass", "pass", "pass", "fail", true},
		{"different size", []string{"size_mismatch", "sha256_mismatch"}, "pass", "pass", "fail", "fail", true},
		{"bad digest metadata", []string{"invalid_metadata"}, "fail", "skipped", "skipped", "skipped", false},
		{"symlink", []string{"non_regular_artifact"}, "pass", "fail", "skipped", "skipped", true},
		{"directory", []string{"non_regular_artifact"}, "pass", "fail", "skipped", "skipped", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, meta := saveVerifyTestRun(t, nil)
			id := meta.ID
			path := filepath.Join(store.Root, "art", id)
			var err error
			switch tc.name {
			case "unknown":
				id = "a42"
			case "pruned":
				// Even leftover bytes cannot override the index's retention marker.
				_, err = store.DB.Exec(`UPDATE runs SET pruned=1 WHERE art_id=?`, id)
			case "missing":
				err = os.Remove(path)
			case "same-size edit":
				err = os.WriteFile(path, bytes.Repeat([]byte{'x'}, len(verifyTestBody)), 0o600)
			case "different size":
				err = os.WriteFile(path, []byte("x"), 0o600)
			case "bad digest metadata":
				_, err = store.DB.Exec(`UPDATE runs SET sha256=? WHERE art_id=?`, strings.Repeat("z", 64), id)
			case "symlink":
				target := filepath.Join(store.Root, "art", "target")
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(target, path)
				if err != nil && runtime.GOOS == "windows" {
					t.Skipf("symlink creation not permitted: %v", err)
				}
			case "directory":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				err = os.Mkdir(path, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			r := readVerifyTestReport(t, 1, id, "--json")
			if r.Valid || r.CommandSucceeded != tc.haveReceipt || (r.Receipt != nil) != tc.haveReceipt ||
				!slices.Equal(r.Issues, tc.issues) || r.Checks["metadata"] != tc.metadata ||
				r.Checks["regular_file"] != tc.file || r.Checks["size"] != tc.size || r.Checks["sha256"] != tc.sha {
				t.Errorf("unexpected verification report: %+v", r)
			}
		})
	}
}

func TestVerifyUninitializedRootDoesNotCreateStore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-created")
	t.Setenv("SSHAI_ROOT", root)
	r := readVerifyTestReport(t, 1, "a1", "--json")
	if r.Valid || r.CommandSucceeded || r.Receipt != nil || !slices.Equal(r.Issues, []string{"unknown_id"}) {
		t.Errorf("unexpected verification report: %+v", r)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("verify initialized the missing store: stat error = %v", err)
	}
}

func TestVerifyRejectsInvalidInvocation(t *testing.T) {
	for _, args := range [][]string{
		{"--json"}, {"a1", "a2"}, {"a1", "--host"}, {"--host", "--json", "a1"},
		{"a1", "--host="}, {"a1", "--unknown"},
	} {
		var stderr bytes.Buffer
		if rc := Verify(args, io.Discard, &stderr); rc != 96 || !strings.Contains(stderr.String(), "usage: sshai verify") {
			t.Errorf("Verify(%q) = %d, stderr=%s; want usage (96)", args, rc, &stderr)
		}
	}
}
