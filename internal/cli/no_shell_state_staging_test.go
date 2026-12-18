package cli

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aprudkin/sshai/internal/artifact"
	"github.com/aprudkin/sshai/internal/session"
	"github.com/aprudkin/sshai/internal/shell"
	"github.com/aprudkin/sshai/internal/transport"
)

// Force the exact upload/execute interleaving without scheduling or networking:
// upload outer -> upload and execute inner -> execute outer.
type interleavedStateTr struct {
	t               *testing.T
	files           map[string]string
	afterUpload     func()
	paths, executed []string
}

func (f *interleavedStateTr) Put(_, local, remote string, _ time.Duration) error {
	data, err := os.ReadFile(local)
	if err != nil {
		f.t.Fatal(err)
	}
	f.files[remote] = string(data)
	f.paths = append(f.paths, remote)
	if f.afterUpload != nil {
		call := f.afterUpload
		f.afterUpload = nil
		call()
	}
	return nil
}
func (f *interleavedStateTr) Exec(_ string, cmd string, _ []byte, _ time.Duration) (transport.Result, error) {
	_, path, ok := strings.Cut(cmd, "-File ")
	if !ok {
		f.t.Fatalf("unexpected invocation: %s", cmd)
	}
	script, ok := f.files[path]
	if !ok {
		f.t.Fatalf("unstaged invocation: %s", path)
	}
	f.executed = append(f.executed, script)
	sentinel := sentinelFromStdin([]byte(script))
	out := "permitted\n\n" + sentinel + "\n"
	if strings.Contains(script, "Get-ChildItem env:") {
		out += "C:\\synthetic\n" + base64.StdEncoding.EncodeToString([]byte("SYNTHETIC="+stateCanary)) + "\n"
	}
	return transport.Result{Output: []byte(out)}, nil
}

func TestPowerShellStagingIsolatesOverlappingRuns(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		outerNoState, innerNoState bool
	}{
		{"no-state and stateful", true, false},
		{"stateful and no-state", false, true},
		{"two stateful", false, false},
		{"two no-state", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			store, err := artifact.OpenStore(root)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := session.SaveFacts(root, "windows01", session.Facts{OS: "windows", Shell: shell.PwshDefaultShell, Form: "cmd"}); err != nil {
				t.Fatal(err)
			}
			if err := session.SaveState(root, "windows01", "test", shell.State{Cwd: `C:\synthetic`, Env: map[string]string{"SYNTHETIC": stateCanary}}); err != nil {
				t.Fatal(err)
			}
			if err := session.SaveBaseline(root, "windows01", map[string]string{}); err != nil {
				t.Fatal(err)
			}
			tr := &interleavedStateTr{t: t, files: map[string]string{}}
			deps := Deps{Tr: tr, Store: store}
			run := func(noState bool) {
				t.Helper()
				opts := Opts{Host: "windows01", Ctx: "test", Command: "Write-Output 'permitted'", Timeout: time.Second, Budget: 100, NoShellState: noState}
				var out, errOut bytes.Buffer
				result := runHost(deps, opts, &out, &errOut)
				meta, ok := result.Meta()
				wantMode := "stateful"
				if noState {
					wantMode = "none"
				}
				if !ok || meta.Exit != 0 || meta.ShellStateMode != wantMode {
					t.Fatalf("%s result=%+v %s", wantMode, result, &errOut)
				}
				body, err := os.ReadFile(root + "/art/" + meta.ID)
				if err != nil || string(body) != "permitted\n" {
					t.Fatalf("%s artifact=%q err=%v", wantMode, body, err)
				}
			}
			tr.afterUpload = func() { run(tc.innerNoState) }
			run(tc.outerNoState)
			if len(tr.paths) != 2 || tr.paths[0] == tr.paths[1] {
				t.Fatalf("overlapping invocations share staging path: %v", tr.paths)
			}
			if len(tr.executed) != 2 {
				t.Fatalf("executed %d scripts, want 2", len(tr.executed))
			}
			for i, noState := range []bool{tc.innerNoState, tc.outerNoState} {
				script := tr.executed[i]
				if strings.Contains(script, "Get-ChildItem env:") == noState || strings.Contains(script, stateCanary) == noState {
					t.Fatalf("invocation %d executed the wrong wrapper (no-state=%t)", i, noState)
				}
			}
		})
	}
}
