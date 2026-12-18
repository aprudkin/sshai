package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/aprudkin/sshai/internal/session"
	"github.com/aprudkin/sshai/internal/shell"
	"github.com/aprudkin/sshai/internal/transport"
)

const rdsFleetBody = `$ErrorActionPreference = 'Stop'
$service = Get-Service -Name TermService
[pscustomobject]@{ host = $env:COMPUTERNAME; status = [string]$service.Status } | ConvertTo-Json -Compress
`

func rdsFleetReport(host string) string {
	return `{"host":"` + host + `","status":"Running"}` + "\n"
}

type rdsFleetTarget struct {
	gate                 chan struct{}
	puts, execs          int
	remotePath, sentinel string
	released             bool // accessed only by the test controller
}

type rdsFleetTransport struct {
	t       *testing.T
	stop    <-chan struct{}
	mu      sync.Mutex
	targets map[string]*rdsFleetTarget
}

func (tr *rdsFleetTransport) Put(host, localPath, remotePath string, timeout time.Duration) error {
	target := tr.targets[host]
	if target == nil {
		tr.t.Errorf("unexpected upload to %s", host)
		return &transport.TransportError{Reason: "scp"}
	}
	script, err := os.ReadFile(localPath)
	if err != nil {
		tr.t.Errorf("read staged script for %s: %v", host, err)
		return &transport.TransportError{Reason: "scp"}
	}
	sentinel := sentinelFromStdin(script)
	if sentinel == "" || !bytes.Contains(script, []byte(rdsFleetBody)) {
		tr.t.Errorf("%s: staged PowerShell script is missing the inventory body or output framing", host)
	}
	for _, snapshot := range []string{"Get-Location", "Set-Location", "Get-ChildItem env:", "ToBase64String"} {
		if bytes.Contains(script, []byte(snapshot)) {
			tr.t.Errorf("%s: staged script uses shell state through %q", host, snapshot)
		}
	}
	if timeout != 90*time.Second {
		tr.t.Errorf("%s: upload budget=%s, want 90s", host, timeout)
	}
	tr.mu.Lock()
	target.puts++
	target.remotePath, target.sentinel = remotePath, sentinel
	tr.mu.Unlock()
	return nil
}

func (tr *rdsFleetTransport) Exec(host, command string, stdin []byte, timeout time.Duration) (transport.Result, error) {
	target := tr.targets[host]
	if target == nil {
		tr.t.Errorf("unexpected execution on %s", host)
		return transport.Result{}, &transport.TransportError{Reason: "ssh"}
	}
	tr.mu.Lock()
	target.execs++
	path, sentinel := target.remotePath, target.sentinel
	tr.mu.Unlock()
	if path == "" || !strings.HasPrefix(command, `& "`+shell.WindowsPowerShellShell+`" `) || !strings.Contains(command, " -File "+path+";") || len(stdin) != 0 {
		tr.t.Errorf("%s: expected invocation of the uploaded script with Windows PowerShell 5.1, got %q", host, command)
	}
	if timeout != 90*time.Second {
		tr.t.Errorf("%s: execution budget=%s, want 90s", host, timeout)
	}
	select {
	case <-target.gate:
	case <-tr.stop:
	}
	return transport.Result{Output: []byte(rdsFleetReport(host) + "\n" + sentinel + "\n")}, nil
}

func TestRunRDSFleetParallelWorkflow(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SSHAI_ROOT", root)
	hosts := []string{"rds03", "rds05", "rds01", "rds04", "rds02"}
	for _, host := range hosts {
		facts := session.Facts{OS: "windows", Shell: shell.WindowsPowerShellShell, Form: "pwsh"}
		if err := session.SaveFacts(root, host, facts); err != nil {
			t.Fatal(err)
		}
	}
	bodyFile := filepath.Join(root, "inventory.ps1")
	if err := os.WriteFile(bodyFile, []byte(rdsFleetBody), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"--ctx", "fleet-test", "--no-shell-state", "--powershell-host", "windows-powershell",
		"--parallel", "2", "--timeout", "90", "--result-format=json-v2", "--body-file", bodyFile}, hosts...)

	synctest.Test(t, func(t *testing.T) {
		stop := make(chan struct{})
		defer close(stop) // unblock workers even if a ceiling assertion fails
		tr := &rdsFleetTransport{t: t, stop: stop, targets: make(map[string]*rdsFleetTarget, len(hosts))}
		for _, host := range hosts {
			tr.targets[host] = &rdsFleetTarget{gate: make(chan struct{})}
		}
		var stdout, stderr bytes.Buffer
		done := make(chan int, 1)
		go func() { done <- runWith(tr, args, &stdout, &stderr) }()

		for completed := range hosts {
			// With every dispatched Exec gated, quiescence exposes the actual
			// worker ceiling, including targets which only reached staging.
			synctest.Wait()
			var staged, active int
			var next *rdsFleetTarget
			for _, host := range hosts {
				target := tr.targets[host]
				staged += target.puts
				if !target.released && target.execs != 0 {
					active += target.execs
					next = target // release the latest argv position, not the earliest
				}
			}
			wantActive := min(2, len(hosts)-completed)
			if active != wantActive || staged != completed+wantActive {
				t.Fatalf("after %d completions: %d active and %d staged, want %d active and %d staged", completed, active, staged, wantActive, completed+wantActive)
			}
			// Advance virtual time so late targets must get their own 90s
			// budget rather than inherit the invocation's elapsed time.
			time.Sleep(time.Second)
			next.released = true
			close(next.gate)
		}
		if rc := <-done; rc != 0 || stderr.Len() != 0 {
			t.Fatalf("runWith rc=%d; stdout=%s stderr=%s", rc, &stdout, &stderr)
		}
		for _, host := range hosts {
			target := tr.targets[host]
			if target.puts != 1 || target.execs != 1 {
				t.Errorf("%s: got %d uploads and %d executions, want one of each", host, target.puts, target.execs)
			}
		}
		result := decodeFleetWorkflowResult(t, stdout.Bytes())
		if len(result.Runs) != len(hosts) {
			t.Fatalf("got %d rows, want %d", len(result.Runs), len(hosts))
		}
		for i, row := range result.Runs {
			if row.Host != hosts[i] || row.Status != "success" || string(row.Exit) != "0" || row.ID == "" ||
				row.Interpreter != "windows-powershell" || row.ShellStateMode != "none" || row.Truncated || row.SHA256 != sha256Hex(rdsFleetReport(hosts[i])) {
				t.Errorf("row %d does not describe the completed inventory of %s: %+v", i, hosts[i], row)
			}
		}
	})
}

type fleetWorkflowRun struct {
	Host             string          `json:"host"`
	Status           string          `json:"status"`
	Exit             json.RawMessage `json:"exit"`
	RemoteCompletion string          `json:"remote_completion"`
	FailurePhase     string          `json:"failure_phase"`
	TransportError   string          `json:"transport_error"`
	ID               string          `json:"id"`
	ArtifactPath     string          `json:"artifact_path"`
	Bytes            int64           `json:"bytes"`
	SHA256           string          `json:"sha256"`
	Ts               string          `json:"ts"`
	Interpreter      string          `json:"interpreter"`
	ShellStateMode   string          `json:"shell_state_mode"`
	Truncated        bool            `json:"truncated"`
}

type fleetWorkflowResult struct {
	SchemaVersion string             `json:"schema_version"`
	BatchID       string             `json:"batch_id"`
	Summary       artifact.SummaryV2 `json:"summary"`
	Runs          []fleetWorkflowRun `json:"runs"`
}

func decodeFleetWorkflowResult(t *testing.T, data []byte) fleetWorkflowResult {
	t.Helper()
	var result fleetWorkflowResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("expected one v2 result envelope: %v; stdout=%q", err, data)
	}
	if result.SchemaVersion != "v2" || result.BatchID == "" {
		t.Errorf("schema_version=%q batch_id=%q, want v2 with a batch ID", result.SchemaVersion, result.BatchID)
	}
	return result
}

func TestRunMixedFleetV2ArtifactWorkflow(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SSHAI_ROOT", root)
	seedLinuxFacts(t, root, "good", "held", "broken", "lost", "bad")
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte("[hosts.held]\nreadonly = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A malformed cache fails before any dispatch, without poisoning the
	// shared artifact store used by the other hosts.
	if err := os.WriteFile(filepath.Join(root, "state", "broken", "facts.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	const reportLine = "synthetic inventory result"
	tr := &multiHostTr{
		rcs:          map[string]int{"bad": 23},
		transportErr: map[string]string{"lost": "ssh"},
		body:         map[string]string{"good": reportLine},
	}
	var stdout, stderr bytes.Buffer
	rc := runWith(tr, []string{"--ctx", "fleet-test", "--result-format=json-v2", "good", "held", "broken", "lost", "bad", "--", "printf", "inventory"}, &stdout, &stderr)
	if rc != exitUsage || !strings.Contains(stderr.String(), "run: load facts for broken:") {
		t.Errorf("runWith rc=%d, want %d with a load-facts error; stderr=%q", rc, exitUsage, stderr.String())
	}
	result := decodeFleetWorkflowResult(t, stdout.Bytes())
	wantSummary := artifact.SummaryV2{
		Summary:        artifact.Summary{Hosts: 5, OK: 1, Failed: 2, TransportErrors: 1, PolicyDenied: 1, WorstExit: 23},
		InternalErrors: 1,
	}
	if result.Summary != wantSummary {
		t.Errorf("summary=%+v, want %+v", result.Summary, wantSummary)
	}
	want := []struct {
		host, status, exit, completion string
		saved                          bool
	}{
		{"good", "success", "0", "", true},
		{"held", "policy_denied", "null", "not_started", false},
		{"broken", "internal_failure", "null", "unknown", false},
		{"lost", "transport_failure", "null", "unknown", true},
		{"bad", "remote_nonzero", "23", "", true},
	}
	if len(result.Runs) != len(want) {
		t.Errorf("got %d rows, want %d", len(result.Runs), len(want))
	}
	for i := range min(len(result.Runs), len(want)) {
		row, w := result.Runs[i], want[i]
		if row.Host != w.host || row.Status != w.status || string(row.Exit) != w.exit || row.RemoteCompletion != w.completion ||
			(row.ID != "") != w.saved || (row.ArtifactPath != "") != w.saved || row.Truncated {
			t.Errorf("row %d = %+v, want %+v", i, row, w)
		}
		if w.status == "transport_failure" && (row.FailurePhase != "exec" || row.TransportError != "ssh") {
			t.Errorf("%s: missing execution-phase transport failure evidence: %+v", row.Host, row)
		}
	}

	// Verify every saved host/ID pair; a failed assertion on one receipt
	// must not prevent the remaining pairs from being checked.
	var readable []string
	for _, row := range result.Runs {
		if row.ID == "" {
			continue
		}
		succeeded := row.Status == "success"
		verified := t.Run("verify/"+row.Host, func(t *testing.T) {
			code := 1
			if succeeded {
				code = 0
			}
			r := readVerifyTestReport(t, code, row.ID, "--host", row.Host, "--json")
			if r.SchemaVersion != "v1" || r.ID != row.ID || r.ExpectedHost != row.Host || !r.Valid || r.CommandSucceeded != succeeded ||
				r.Checks["host"] != "pass" || r.Checks["sha256"] != "pass" || r.Checks["not_truncated"] != "pass" {
				t.Errorf("unexpected verification for %s/%s: %+v", row.Host, row.ID, r)
			}
			if r.Receipt["id"] != row.ID || r.Receipt["host"] != row.Host || r.Receipt["ts"] != row.Ts ||
				r.Receipt["bytes"] != float64(row.Bytes) || r.Receipt["sha256"] != row.SHA256 {
				t.Errorf("receipt for %s/%s does not match the batch: %+v", row.Host, row.ID, r.Receipt)
			}
			var issues []string
			switch row.Status {
			case "transport_failure":
				issues = []string{"transport_error"}
			case "remote_nonzero":
				issues = []string{"command_exit"}
			}
			if !slices.Equal(r.Issues, issues) {
				t.Errorf("verify issues=%v, want %v", r.Issues, issues)
			}
		})
		if verified && succeeded {
			readable = append(readable, row.ID)
		}
	}
	reader := queryTestTool(t, "cat")
	for _, id := range readable {
		var out, diag bytes.Buffer
		if code := Q([]string{id, "--", reader}, &out, &diag); code != 0 || out.String() != reportLine+"\n" {
			t.Errorf("q %s: code=%d stdout=%q stderr=%q", id, code, out.String(), diag.String())
		}
	}
}
