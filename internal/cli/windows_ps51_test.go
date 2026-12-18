//go:build windows

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/aprudkin/sshai/internal/session"
	"github.com/aprudkin/sshai/internal/shell"
	"github.com/aprudkin/sshai/internal/transport"
)

const windowsPS51Host = "windows-fixture"

// Model a cmd.exe DefaultShell without starting OpenSSH. The real probe and
// staged wrapper both use a relative scratch path, rooted in dir by cmd.Dir.
// Only the synthetic host, preparation commands, and our uploaded file are
// supported. cmd.exe gets the original invocation, not a rewritten PS script.
type windowsPS51Transport struct {
	cmdPath, dir string
	staged       string
}

func (tr *windowsPS51Transport) Put(host, local, remote string, _ time.Duration) error {
	name, ok := strings.CutPrefix(remote, shell.RemoteDir+"/")
	if host != windowsPS51Host || tr.staged != "" || !ok || !filepath.IsLocal(name) || filepath.Base(name) != name || filepath.Ext(name) != ".ps1" {
		return fmt.Errorf("unexpected staging target %s:%s", host, remote)
	}
	contents, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tr.dir, remote), contents, 0o600); err != nil {
		return err
	}
	tr.staged = remote
	return nil
}

func (tr *windowsPS51Transport) Exec(host, invocation string, stdin []byte, timeout time.Duration) (transport.Result, error) {
	if host != windowsPS51Host || len(stdin) != 0 {
		return transport.Result{}, fmt.Errorf("unexpected host or stdin for local Windows fixture: %s", host)
	}
	if invocation == "uname -s" {
		// Git for Windows can put a Unix uname on PATH; it isn't on this
		// synthetic host, which models the Windows cmd.exe default shell.
		return transport.Result{ExitCode: 1}, nil
	}
	native := `"` + shell.WindowsPowerShellShell + `" `
	prep := native + `-NoProfile -Command "`
	if !strings.HasPrefix(invocation, prep) && !strings.HasPrefix(invocation, "& "+prep) &&
		(tr.staged == "" || invocation != native+"-NoProfile -ExecutionPolicy Bypass -File "+tr.staged) {
		return transport.Result{}, fmt.Errorf("unexpected local Windows invocation: %s", invocation)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, tr.cmdPath)
	cmd.Dir = tr.dir
	cmd.WaitDelay = time.Second
	// cmd.exe does not follow the standard Windows argv quoting rules.
	// /d disables AutoRun and /s strips the outer /c quotes, retaining the
	// exact quoting of the interpreter and its -Command program.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + tr.cmdPath + `" /d /v:off /s /c "` + invocation + `"`}
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return transport.Result{}, &transport.TransportError{Reason: "timeout"}
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return transport.Result{Output: output}, nil
	case errors.As(err, &exit):
		return transport.Result{ExitCode: exit.ExitCode(), Output: output}, nil
	default:
		return transport.Result{}, fmt.Errorf("run local Windows command: %w", err)
	}
}

func TestWindowsPowerShell51(t *testing.T) {
	sandbox := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP"} {
		t.Setenv(key, sandbox)
	}
	t.Setenv("PSModulePath", filepath.Join(filepath.Dir(shell.WindowsPowerShellShell), "Modules"))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	version := exec.CommandContext(ctx, shell.WindowsPowerShellShell, "-NoProfile", "-NonInteractive", "-Command",
		`'{0} {1}.{2}' -f $PSVersionTable.PSEdition, $PSVersionTable.PSVersion.Major, $PSVersionTable.PSVersion.Minor`)
	version.Dir = sandbox
	if output, err := version.CombinedOutput(); err != nil || strings.TrimSpace(string(output)) != "Desktop 5.1" {
		t.Fatalf("%s must be Windows PowerShell Desktop 5.1: %v, output=%q", shell.WindowsPowerShellShell, err, output)
	}
	cmdPath := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")

	t.Run("probe", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			blocked bool
		}{
			{name: "create_scratch"},
			{name: "scratch_is_file", blocked: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tr := &windowsPS51Transport{cmdPath: cmdPath, dir: t.TempDir()}
				scratch := filepath.Join(tr.dir, shell.RemoteDir)
				if tc.blocked {
					if err := os.WriteFile(scratch, []byte("not a directory"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				facts, err := session.Probe(tr, windowsPS51Host, shell.WindowsPowerShellShell, false, 30*time.Second)
				if tc.blocked {
					var setup *session.RemoteSetupError
					if !errors.As(err, &setup) || setup.Class != session.RemoteSetupWindowsShell || facts.OS != "" {
						t.Fatalf("probe must reject a regular file as scratch directory: facts=%+v, err=%v", facts, err)
					}
					if data, err := os.ReadFile(scratch); err != nil || string(data) != "not a directory" {
						t.Fatalf("probe changed the fixture file: data=%q, err=%v", data, err)
					}
					return
				}
				if err != nil || facts.OS != "windows" || facts.Shell != shell.WindowsPowerShellShell || facts.Form != "cmd" {
					t.Fatalf("probe failed in a writable directory: facts=%+v, err=%v", facts, err)
				}
				if info, err := os.Stat(scratch); err != nil || !info.IsDir() {
					t.Fatalf("probe did not create its scratch directory: %v", err)
				}
			})
		}
	})

	const body = `$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath 'reports' -ErrorAction Stop
$service = Get-Content -LiteralPath 'IAS.json' -Raw -ErrorAction Stop | ConvertFrom-Json
$rows = @(foreach ($file in (Get-ChildItem -LiteralPath . -Filter '*.txt' -File -ErrorAction Stop | Sort-Object Name)) {
    $file.Name
})
[pscustomobject]@{
    name = $service.Name
    status = [string]$service.Status
    label = 'Проверка — 東京'
    rows = $rows
} | ConvertTo-Json -Compress
`
	for _, tc := range []struct {
		name, status string
		rows         []string
	}{
		{name: "zero_rows", status: "Stopped", rows: []string{}},
		{name: "one_row", status: "Running", rows: []string{"a.txt"}},
		{name: "many_rows", status: "Running", rows: []string{"a.txt", "b.txt", "c.txt"}},
		{name: "required_failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &windowsPS51Transport{cmdPath: cmdPath, dir: t.TempDir()}
			root := t.TempDir()
			t.Setenv("SSHAI_ROOT", root)
			reports := filepath.Join(tr.dir, "reports")
			if err := os.Mkdir(reports, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.rows {
				if err := os.WriteFile(filepath.Join(reports, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wantExit, wantStatus := 1, "remote_nonzero"
			if tc.status != "" {
				fixture := fmt.Sprintf(`{"Name":"IAS","Status":%q}`, tc.status)
				if err := os.WriteFile(filepath.Join(reports, "IAS.json"), []byte(fixture), 0o600); err != nil {
					t.Fatal(err)
				}
				wantExit, wantStatus = 0, "success"
			}

			bodyPath := filepath.Join(tr.dir, "input.ps1")
			if err := os.WriteFile(bodyPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			args := []string{"--no-shell-state", "--powershell-host", "windows-powershell", "--timeout", "30",
				"--result-format=json-v2", "--body-file", bodyPath, windowsPS51Host}
			if rc := runWith(tr, args, &out, &stderr); rc != wantExit {
				t.Fatalf("exit=%d, want %d; stdout=%s; stderr=%s", rc, wantExit, &out, &stderr)
			}
			if tr.staged == "" {
				t.Fatal("PowerShell script was not staged")
			}
			if _, err := os.Stat(filepath.Join(tr.dir, tr.staged)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("PowerShell wrapper did not remove the staged script: stat error=%v", err)
			}

			var result struct {
				Runs []artifact.ResultEntryV2 `json:"runs"`
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result.Runs) != 1 {
				t.Fatalf("invalid run result: err=%v, stdout=%s", err, &out)
			}
			run := result.Runs[0]
			if run.ResultEntry == nil || run.Exit == nil || *run.Exit != wantExit || run.Status != wantStatus ||
				run.Interpreter != "windows-powershell" || run.ShellStateMode != "none" || run.Truncated {
				t.Fatalf("unexpected result: stdout=%s", &out)
			}
			captured, err := os.ReadFile(run.ArtifactPath)
			if err != nil {
				t.Fatal(err)
			}
			if wantExit != 0 {
				if !bytes.Contains(captured, []byte("IAS.json")) || bytes.Contains(captured, []byte(`"rows"`)) {
					t.Fatalf("required file failure must stop before the success report: %q", captured)
				}
				return
			}
			var report struct {
				Name, Status, Label string
				Rows                []string
			}
			if err := json.Unmarshal(captured, &report); err != nil {
				t.Fatalf("invalid PowerShell report: %v, data=%q", err, captured)
			}
			if report.Name != "IAS" || report.Status != tc.status || report.Label != "Проверка — 東京" ||
				report.Rows == nil || !slices.Equal(report.Rows, tc.rows) {
				t.Fatalf("unexpected PowerShell report: %q", captured)
			}
		})
	}
}
