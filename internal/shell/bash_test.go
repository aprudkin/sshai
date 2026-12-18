// internal/shell/bash_test.go
package shell

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBashWrapShape(t *testing.T) {
	w := string(BashWrap("make test", State{Cwd: "/opt/app", Env: nil},
		map[string]string{"FOO": "a'b"}, "__SSHAI_x__"))
	for _, want := range []string{
		"trap __sshai_epilogue EXIT",
		"cd '/opt/app'",
		`export FOO='a'\''b'`,
		"make test",
		"'__SSHAI_x__'",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("wrapper missing %q:\n%s", want, w)
		}
	}
	if strings.Index(w, "make test") < strings.Index(w, "export FOO") {
		t.Error("body must come after env restore")
	}
}

func TestBashWrapFollowCombinesBodyStderrOnlyInFollowMode(t *testing.T) {
	body := "echo out; echo err >&2"
	plain := BashWrap(body, State{}, nil, "S")
	if !bytes.Equal(plain, BashWrapFollow(body, State{}, nil, "S", "")) {
		t.Fatal("non-follow wrapper bytes changed")
	}
	follow := string(BashWrapFollow(body, State{}, nil, "S", "MARK"))
	if !strings.Contains(follow, "printf '%s\\n' 'MARK'\n{\n:\n"+body+"\n} 2>&1") {
		t.Fatalf("follow wrapper lacks body-only stderr redirect:\n%s", follow)
	}
}

func TestBashWrapFollowExecutesRedirectAndPreservesExit(t *testing.T) {
	cmd := exec.Command("bash")
	cmd.Stdin = bytes.NewReader(BashWrapFollow("printf out; printf err >&2; exit 5", State{}, nil, "S", "MARK"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if code := cmd.ProcessState.ExitCode(); err == nil || code != 5 {
		t.Fatalf("err=%v exit=%d", err, code)
	}
	if stderr.Len() != 0 {
		t.Fatalf("body stderr was not combined remotely: %q", stderr.String())
	}
	out, _, ok := BashParse(stdout.Bytes(), "S")
	if !ok || !strings.Contains(string(out), "MARK\nouterr") {
		t.Fatalf("parse=%q ok=%v", out, ok)
	}
}

func TestPOSIXShellInvocation(t *testing.T) {
	if got, want := POSIXShellInvocation("/bin/ash"), `'/bin/ash' -c 'exec '\''/bin/ash'\'' -s'`; got != want {
		t.Fatalf("POSIXShellInvocation()=%q, want %q", got, want)
	}

	path := `/opt/ash;$(id)'`
	got := POSIXShellInvocation(path)
	if !strings.HasPrefix(got, shq(path)+" -c ") {
		t.Fatalf("selected shell is not quoted as one executable word: %q", got)
	}
	if !strings.Contains(got, shq("exec "+shq(path)+" -s")) {
		t.Fatalf("bootstrap does not safely exec the selected shell with -s: %q", got)
	}
	if strings.Contains(got, "bash") {
		t.Fatalf("POSIX bootstrap must not invoke bash: %q", got)
	}
}

func TestBashParseRoundTrip(t *testing.T) {
	envDump := "PATH=/usr/bin\x00NEW=hello\x00"
	raw := []byte("real output\n\n__SSHAI_x__\n/var/tmp\n" +
		base64.StdEncoding.EncodeToString([]byte(envDump)) + "\n")
	out, st, ok := BashParse(raw, "__SSHAI_x__")
	if !ok || !bytes.Equal(out, []byte("real output\n")) {
		t.Fatalf("out=%q ok=%v", out, ok)
	}
	if st.Cwd != "/var/tmp" || st.Env["NEW"] != "hello" || st.Env["PATH"] != "/usr/bin" {
		t.Fatalf("state: %+v", st)
	}
}

func TestBashParseNoSentinel(t *testing.T) {
	out, _, ok := BashParse([]byte("killed before epilogue"), "__SSHAI_x__")
	if ok || string(out) != "killed before epilogue" {
		t.Fatalf("out=%q ok=%v", out, ok)
	}
}

func TestBashNoStateOnPOSIXWithoutUtilities(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell unavailable")
	}
	for _, tc := range []struct {
		name, marker, body, stdout, stderr string
		exit                               int
	}{
		{"normal", "", `printf '%s' "$SSHAI_INHERITED"; printf err >&2`, "inherited", "err", 0},
		{"follow", "MARK", "printf out; printf err >&2; exit 7", "MARK\nouterr", "", 7},
		{"comment-only follow", "MARK", "# no commands", "MARK\n", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(sh, "-s")
			cmd.Env = []string{"PATH=" + t.TempDir(), "SSHAI_INHERITED=inherited"}
			cmd.Stdin = bytes.NewReader(BashWrapNoState(tc.body, "END", tc.marker))
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit {
				t.Fatalf("exit: %v; stdout=%q stderr=%q", err, stdout.Bytes(), stderr.Bytes())
			}
			if !bytes.HasSuffix(stdout.Bytes(), []byte("\nEND\n")) {
				t.Fatalf("missing output frame: %q", stdout.Bytes())
			}
			if got := string(BashParseNoState(stdout.Bytes(), "END")); got != tc.stdout || stderr.String() != tc.stderr {
				t.Fatalf("stdout=%q stderr=%q, want %q and %q", got, stderr.String(), tc.stdout, tc.stderr)
			}
		})
	}
}

func TestBashParseNoStateRetainsDescendantOutput(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"END\nearly\r\n\nEND\nlater\x00\r\n", "END\nearly\r\nlater\x00\r\n"},
		{"partial\r\nEND suffix\n", "partial\r\nEND suffix\n"},
		{"\nEND\n", ""},
	} {
		if got := string(BashParseNoState([]byte(tc.raw), "END")); got != tc.want {
			t.Errorf("parse %q = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestBashRestoreFailureDoesNotRunBodyOrSaveState(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "missing'[dir]")
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = bytes.NewReader(BashWrapFollow("printf body-ran", State{Cwd: cwd}, nil, "END", "MARK"))
	raw, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("exit=%v, output=%q", err, raw)
	}
	out, _, ok := BashParse(raw, "END")
	if ok || strings.Contains(string(out), "body-ran") || strings.Contains(string(out), "MARK") ||
		!strings.Contains(string(out), "could not restore saved working directory: "+cwd) {
		t.Fatalf("output=%q snapshot=%t", out, ok)
	}
}

func TestBashCaptureFailureDiscardsPartialEnvironment(t *testing.T) {
	dir := t.TempDir()
	path := []string{dir}
	for _, program := range []string{"base64", "tr"} {
		executable, err := exec.LookPath(program)
		if err != nil {
			t.Skip(err)
		}
		path = append(path, filepath.Dir(executable))
	}
	if err := os.WriteFile(filepath.Join(dir, "env"), []byte("#!/bin/sh\nprintf 'PARTIAL=discard-me\\000'\nexit 19\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-s")
	cmd.Env = []string{"PATH=" + strings.Join(path, string(os.PathListSeparator))}
	cmd.Stdin = bytes.NewReader(BashWrap("printf body-ran; exit 7", State{}, nil, "END"))
	raw, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("exit=%v, output=%q", err, raw)
	}
	out, _, ok := BashParse(raw, "END")
	if ok || !strings.Contains(string(out), "body-ran\nsshai: could not capture shell state") {
		t.Fatalf("output=%q snapshot=%t", out, ok)
	}
}
