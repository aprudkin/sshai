package cli

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/aprudkin/sshai/internal/config"
)

const (
	verifyPass    = "pass"
	verifyFail    = "fail"
	verifySkipped = "skipped"
)

type verifyOptions struct {
	id, host string
	json     bool
}

type verifyChecks struct {
	Metadata     string `json:"metadata"`
	Host         string `json:"host"`
	RegularFile  string `json:"regular_file"`
	Size         string `json:"size"`
	SHA256       string `json:"sha256"`
	NotTruncated string `json:"not_truncated"`
	Exit         string `json:"exit"`
	NoErrors     string `json:"no_errors"`
}

type verifyReceipt struct {
	ID             string `json:"id"`
	Host           string `json:"host"`
	Ctx            string `json:"ctx"`
	Ts             string `json:"ts"`
	Bytes          int64  `json:"bytes"`
	SHA256         string `json:"sha256"`
	Interpreter    string `json:"interpreter"`
	Exit           int    `json:"exit"`
	Truncated      bool   `json:"truncated"`
	TransportError string `json:"transport_error"`
	SetupError     string `json:"setup_error"`
	LocalError     string `json:"local_error"`
}

type verifyReport struct {
	SchemaVersion    string         `json:"schema_version"`
	ID               string         `json:"id"`
	ExpectedHost     string         `json:"expected_host,omitempty"`
	Valid            bool           `json:"valid"`
	CommandSucceeded bool           `json:"command_succeeded"`
	Checks           verifyChecks   `json:"checks"`
	Issues           []string       `json:"issues"`
	Receipt          *verifyReceipt `json:"receipt"`
}

// Verify checks local evidence without contacting the recorded host or
// rendering the stored command, output, or error diagnostics.
func Verify(args []string, stdout, stderr io.Writer) int {
	opts, err := parseVerifyArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "verify: %v\nusage: sshai verify <id> [--host HOST] [--json]\n", err)
		return exitUsage
	}

	report := verifyStoredRun(opts)
	if opts.json {
		err = json.NewEncoder(stdout).Encode(report)
	} else {
		err = writeVerifyText(stdout, report)
	}
	if err != nil {
		fmt.Fprintln(stderr, "verify: could not write verification result")
		return 1
	}
	if !report.Valid || !report.CommandSucceeded || report.Checks.NotTruncated != verifyPass {
		return 1
	}
	return 0
}

func parseVerifyArgs(args []string) (verifyOptions, error) {
	var opts verifyOptions
	positionalOnly := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !positionalOnly {
			switch {
			case arg == "--":
				positionalOnly = true
				continue
			case arg == "--json":
				opts.json = true
				continue
			case arg == "--host":
				if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
					return opts, errors.New("--host requires a host alias")
				}
				i++
				opts.host = args[i]
				continue
			case strings.HasPrefix(arg, "--host="):
				opts.host = arg[len("--host="):]
				if opts.host == "" {
					return opts, errors.New("--host requires a host alias")
				}
				continue
			case strings.HasPrefix(arg, "-"):
				return opts, fmt.Errorf("unknown option %q", arg)
			}
		}
		if opts.id != "" || arg == "" {
			return opts, errors.New("expected exactly one artifact ID")
		}
		opts.id = arg
	}
	if opts.id == "" {
		return opts, errors.New("expected exactly one artifact ID")
	}
	return opts, nil
}

func verifyStoredRun(opts verifyOptions) verifyReport {
	r := verifyReport{
		SchemaVersion: "v1",
		ID:            opts.id,
		ExpectedHost:  opts.host,
		Checks: verifyChecks{
			Metadata: verifySkipped, Host: verifySkipped, RegularFile: verifySkipped,
			Size: verifySkipped, SHA256: verifySkipped, NotTruncated: verifySkipped,
			Exit: verifySkipped, NoErrors: verifySkipped,
		},
		Issues: []string{},
	}
	cfg, err := config.Load()
	if err != nil {
		r.issue("config_error")
		return r
	}
	// Verify must not initialize a new store when there cannot be any receipt.
	if info, err := os.Lstat(filepath.Join(cfg.Root, "db.sqlite")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			r.Checks.Metadata = r.check(false, "unknown_id")
		} else {
			r.issue("store_error")
		}
		return r
	} else if !info.Mode().IsRegular() {
		r.issue("store_error")
		return r
	}
	store, err := artifact.OpenStore(cfg.Root)
	if err != nil {
		r.issue("store_error")
		return r
	}
	defer store.Close()

	m, _, err := store.Get(opts.id)
	pruned := errors.Is(err, artifact.ErrPruned)
	if err != nil && !pruned {
		if errors.Is(err, sql.ErrNoRows) {
			r.Checks.Metadata = r.check(false, "unknown_id")
		} else {
			r.Checks.Metadata = r.check(false, "metadata_error")
		}
		return r
	}

	var wantSHA [sha256.Size]byte
	if !validVerifyMeta(opts.id, m, &wantSHA) {
		r.Checks.Metadata = r.check(false, "invalid_metadata")
		return r
	}
	r.Checks.Metadata = verifyPass
	r.Receipt = &verifyReceipt{
		ID: m.ID, Host: m.Host, Ctx: m.Ctx, Ts: m.Ts.UTC().Format(time.RFC3339Nano),
		Bytes: m.Bytes, SHA256: m.SHA256, Interpreter: m.Interpreter, Exit: m.Exit,
		Truncated: m.Truncated, TransportError: m.TransportErr, SetupError: m.SetupErr,
		LocalError: m.LocalError,
	}
	if opts.host != "" {
		r.Checks.Host = r.check(opts.host == m.Host, "host_mismatch")
	}
	r.Checks.NotTruncated = r.check(!m.Truncated, "truncated")
	r.Checks.Exit = r.check(m.Exit == 0, "command_exit")
	r.Checks.NoErrors = verifyPass
	if m.TransportErr != "" {
		r.Checks.NoErrors = r.check(false, "transport_error")
	}
	if m.SetupErr != "" {
		r.Checks.NoErrors = r.check(false, "setup_error")
	}
	if m.LocalError != "" {
		r.Checks.NoErrors = r.check(false, "local_error")
	}
	r.CommandSucceeded = r.Checks.Exit == verifyPass && r.Checks.NoErrors == verifyPass
	if pruned {
		r.Checks.RegularFile = r.check(false, "pruned")
		return r
	}

	r.verifyFile(store.Root, m.ID, m.Bytes, wantSHA)
	r.Valid = r.Checks.Host != verifyFail && r.Checks.RegularFile == verifyPass &&
		r.Checks.Size == verifyPass && r.Checks.SHA256 == verifyPass
	return r
}

func validVerifyMeta(id string, m artifact.Meta, wantSHA *[sha256.Size]byte) bool {
	if m.ID != id || len(id) < 2 || id[0] != 'a' || id[1] == '0' ||
		validateHost(m.Host) != nil || validateCtx(m.Ctx) != nil || m.Ts.IsZero() ||
		m.Bytes < 0 || len(m.SHA256) != hex.EncodedLen(sha256.Size) {
		return false
	}
	for _, digit := range id[1:] {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	_, err := hex.Decode(wantSHA[:], []byte(m.SHA256))
	return err == nil
}

func (r *verifyReport) issue(code string) {
	r.Issues = append(r.Issues, code)
}

func (r *verifyReport) check(ok bool, issue string) string {
	if ok {
		return verifyPass
	}
	r.issue(issue)
	return verifyFail
}

func (r *verifyReport) fileError(err error) {
	if errors.Is(err, os.ErrNotExist) {
		r.Checks.RegularFile = r.check(false, "missing_artifact")
	} else {
		r.Checks.RegularFile = r.check(false, "artifact_read_error")
	}
}

func (r *verifyReport) verifyFile(rootDir, id string, wantSize int64, wantSHA [sha256.Size]byte) {
	// Root confines lookups even if a path component is replaced concurrently.
	// Lstat rejects links that would resolve inside the root as well.
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		r.fileError(err)
		return
	}
	defer root.Close()

	dir, err := root.Lstat("art")
	if err != nil {
		r.fileError(err)
		return
	}
	if !dir.IsDir() {
		r.Checks.RegularFile = r.check(false, "non_regular_artifact")
		return
	}

	name := filepath.Join("art", id)
	before, err := root.Lstat(name)
	if err != nil {
		r.fileError(err)
		return
	}
	if !before.Mode().IsRegular() {
		r.Checks.RegularFile = r.check(false, "non_regular_artifact")
		return
	}
	f, err := root.Open(name)
	if err != nil {
		r.fileError(err)
		return
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		r.fileError(err)
		return
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		r.Checks.RegularFile = r.check(false, "artifact_changed")
		return
	}
	r.Checks.RegularFile = verifyPass

	digest := sha256.New()
	size, err := io.Copy(digest, f)
	if err != nil {
		r.issue("artifact_read_error")
		return
	}
	after, err := root.Lstat(name)
	dirAfter, dirErr := root.Lstat("art")
	if err != nil || dirErr != nil || !os.SameFile(dir, dirAfter) ||
		!after.Mode().IsRegular() || !os.SameFile(opened, after) ||
		after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		r.Checks.RegularFile = r.check(false, "artifact_changed")
		return
	}

	var gotSHA [sha256.Size]byte
	digest.Sum(gotSHA[:0])
	r.Checks.Size = r.check(size == wantSize, "size_mismatch")
	r.Checks.SHA256 = r.check(gotSHA == wantSHA, "sha256_mismatch")
}

func writeVerifyText(stdout io.Writer, r verifyReport) error {
	issues := strings.Join(r.Issues, ", ")
	if issues == "" {
		issues = "none"
	}
	if r.Receipt == nil {
		_, err := fmt.Fprintf(stdout, "verify: %q valid=false command_succeeded=false issues=%s\n", r.ID, issues)
		return err
	}
	_, err := fmt.Fprintf(stdout, "verify: %q host=%q expected_host=%q valid=%t command_succeeded=%t exit=%d truncated=%t issues=%s\n",
		r.ID, r.Receipt.Host, r.ExpectedHost, r.Valid, r.CommandSucceeded, r.Receipt.Exit, r.Receipt.Truncated, issues)
	return err
}
