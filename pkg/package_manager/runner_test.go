package packagemanager

import (
	"context"
	"errors"
	"os/exec"
	"testing"
)

func TestExecRunnerRunSplitSeparatesStreams(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	stdout, stderr, err := ExecRunner{}.RunSplit(context.Background(), "sh", "-c", "echo warn >&2; echo out")
	if err != nil {
		t.Fatalf("RunSplit: %v", err)
	}
	if got := string(stdout); got != "out\n" {
		t.Errorf("stdout = %q, want %q", got, "out\n")
	}
	if got := string(stderr); got != "warn\n" {
		t.Errorf("stderr = %q, want %q", got, "warn\n")
	}
}

func TestExecRunnerRunSplitExitCode(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	_, stderr, err := ExecRunner{}.RunSplit(context.Background(), "sh", "-c", "echo missing >&2; exit 1")
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("err = %v, want exit status 1", err)
	}
	if got := string(stderr); got != "missing\n" {
		t.Errorf("stderr = %q, want %q", got, "missing\n")
	}
}

// combinedOnlyRunner implements CommandRunner but not SplitRunner.
type combinedOnlyRunner struct{ out []byte }

func (r combinedOnlyRunner) Run(context.Context, string, ...string) ([]byte, error) {
	return r.out, nil
}

func TestRunSplitFallsBackToCombinedOutput(t *testing.T) {
	stdout, stderr, err := RunSplit(context.Background(), combinedOnlyRunner{out: []byte("combined")}, "x")
	if err != nil || string(stdout) != "combined" || stderr != nil {
		t.Fatalf("RunSplit = %q, %q, %v; want combined output as stdout", stdout, stderr, err)
	}
}

func TestMockRunnerCombinesStderrInRun(t *testing.T) {
	m := &MockRunner{Responses: []CommandResponse{{Output: []byte("out"), Stderr: []byte("warn")}}}
	out, err := m.Run(context.Background(), "x")
	if err != nil || string(out) != "warn\nout" {
		t.Fatalf("Run = %q, %v; want %q", out, err, "warn\nout")
	}
}

func TestCombineOutput(t *testing.T) {
	tests := []struct {
		stdout, stderr, want string
	}{
		{"out", "", "out"},
		{"", "warn", "warn"},
		{"out", "warn\n", "warn\nout"},
		{"out", "warn", "warn\nout"},
	}
	for _, tc := range tests {
		if got := string(CombineOutput([]byte(tc.stdout), []byte(tc.stderr))); got != tc.want {
			t.Errorf("CombineOutput(%q, %q) = %q, want %q", tc.stdout, tc.stderr, got, tc.want)
		}
	}
}
