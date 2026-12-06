package packagemanager

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// CommandRunner abstracts execution of external commands so that adapters can
// be tested without running real package-manager commands. Run returns the
// combined stdout/stderr output and any execution error.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// SplitRunner is implemented by CommandRunners that can return a command's
// stdout and stderr separately. Callers that parse machine-readable output
// (for example dpkg-query or rpm query formats) must parse stdout only, because
// tools may print warnings on stderr while still succeeding.
type SplitRunner interface {
	RunSplit(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)
}

// RunSplit executes name with args through runner and returns stdout and stderr
// separately when runner implements SplitRunner. For runners that only provide
// combined output, the combined output is returned as stdout and stderr is nil.
func RunSplit(ctx context.Context, runner CommandRunner, name string, args ...string) (stdout, stderr []byte, err error) {
	if s, ok := runner.(SplitRunner); ok {
		return s.RunSplit(ctx, name, args...)
	}
	out, err := runner.Run(ctx, name, args...)
	return out, nil, err
}

// CombineOutput joins stderr and stdout for diagnostics and message matching.
func CombineOutput(stdout, stderr []byte) []byte {
	if len(stderr) == 0 {
		return stdout
	}
	if len(stdout) == 0 {
		return stderr
	}
	out := make([]byte, 0, len(stderr)+1+len(stdout))
	out = append(out, stderr...)
	if stderr[len(stderr)-1] != '\n' {
		out = append(out, '\n')
	}
	return append(out, stdout...)
}

// ExecRunner is the production CommandRunner. It executes commands with
// os/exec and returns their combined output.
type ExecRunner struct{}

// Run executes name with args and returns the combined stdout/stderr output.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// RunSplit executes name with args and returns stdout and stderr separately.
func (ExecRunner) RunSplit(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// RecordedCommand is a single command captured by MockRunner.
type RecordedCommand struct {
	Name string
	Args []string
}

// String renders the command as a shell-like "name arg1 arg2" string.
func (c RecordedCommand) String() string {
	if len(c.Args) == 0 {
		return c.Name
	}
	return c.Name + " " + strings.Join(c.Args, " ")
}

// CommandResponse is a programmed result for a MockRunner invocation.
type CommandResponse struct {
	// Output is the command's stdout.
	Output []byte
	// Stderr is the command's stderr. Run returns it combined with Output;
	// RunSplit returns it separately.
	Stderr []byte
	Err    error
}

// MockRunner is a CommandRunner that records every invocation and returns
// programmed results, letting tests assert command sequences. Responses are
// consumed first-in-first-out. When they are exhausted, Run returns nil output
// and a nil error, unless Strict is set, in which case Run returns an error so
// that unexpected commands fail the test loudly. If RunFunc is set it overrides
// Responses entirely.
type MockRunner struct {
	Commands  []RecordedCommand
	Responses []CommandResponse
	RunFunc   func(ctx context.Context, name string, args ...string) ([]byte, error)
	Strict    bool
}

// Run records the command and returns the next programmed response, with any
// programmed stderr combined ahead of stdout as CombinedOutput would.
func (m *MockRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	stdout, stderr, err := m.RunSplit(ctx, name, args...)
	return CombineOutput(stdout, stderr), err
}

// RunSplit records the command and returns the next programmed response with
// stdout and stderr kept separate. RunFunc output is treated as stdout.
func (m *MockRunner) RunSplit(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	m.Commands = append(m.Commands, RecordedCommand{
		Name: name,
		Args: append([]string(nil), args...),
	})

	if m.RunFunc != nil {
		out, err := m.RunFunc(ctx, name, args...)
		return out, nil, err
	}

	if len(m.Responses) > 0 {
		resp := m.Responses[0]
		m.Responses = m.Responses[1:]
		return resp.Output, resp.Stderr, resp.Err
	}
	if m.Strict {
		return nil, nil, fmt.Errorf("unexpected command with no programmed response: %s", RecordedCommand{Name: name, Args: args})
	}
	return nil, nil, nil
}

// CommandStrings returns the recorded commands as shell-like strings, which is
// convenient for asserting command sequences in tests.
func (m *MockRunner) CommandStrings() []string {
	out := make([]string, len(m.Commands))
	for i, c := range m.Commands {
		out[i] = c.String()
	}
	return out
}
