package capture

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	packagemanager "github.com/tetsuh/tt-env-go/pkg/package_manager"
)

// runExit returns a genuine *exec.ExitError with the given exit code, so probe
// tests can exercise the exit-code classification path.
func runExit(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	if err == nil {
		t.Fatalf("expected a non-nil exit error for code %d", code)
	}
	return err
}

func TestDefaultDpkgVersion(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte("ii  1.2.3-1\n"), nil
	}
	c := &Capturer{Runner: runner}
	v, ok, err := DpkgQuery(context.Background(), c.runner(), "pkg")
	if err != nil || !ok || v != "1.2.3-1" {
		t.Fatalf("got %q, %v, %v", v, ok, err)
	}
}

// dpkgStatusWarning is the stderr dpkg-query prints when another package's
// status database entry is malformed; the query itself still succeeds (#91).
const dpkgStatusWarning = "dpkg-query: warning: parsing file '/var/lib/dpkg/status' near line 73643 package 'python3-pyluwen':\n missing 'Description' field\n"

func TestDpkgQueryIgnoresStderrWarning(t *testing.T) {
	runner := &packagemanager.MockRunner{Responses: []packagemanager.CommandResponse{{
		Output: []byte("ii  2.12.0"),
		Stderr: []byte(dpkgStatusWarning),
	}}}
	v, ok, err := DpkgQuery(context.Background(), runner, "tenstorrent-dkms")
	if err != nil || !ok || v != "2.12.0" {
		t.Fatalf("DpkgQuery() = %q, %v, %v; want \"2.12.0\", true, nil", v, ok, err)
	}
}

func TestRpmQueryIgnoresStderrWarning(t *testing.T) {
	runner := &packagemanager.MockRunner{Responses: []packagemanager.CommandResponse{{
		Output: []byte("1.2.3-4.fc42\n"),
		Stderr: []byte("warning: Signature not supported. Hash algorithm SHA1 not available.\n"),
	}}}
	v, ok, err := RpmQuery(context.Background(), runner, "pkg")
	if err != nil || !ok || v != "1.2.3-4.fc42" {
		t.Fatalf("RpmQuery() = %q, %v, %v; want \"1.2.3-4.fc42\", true, nil", v, ok, err)
	}
}

func TestDefaultDpkgVersionResidualConfig(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		// "rc" = removed, residual config files remain: not installed.
		return []byte("rc  1.2.3-1\n"), nil
	}
	c := &Capturer{Runner: runner}
	if _, ok, err := DpkgQuery(context.Background(), c.runner(), "pkg"); err != nil || ok {
		t.Fatalf("residual-config package must be not-installed, got ok=%v err=%v", ok, err)
	}
}

func TestDefaultDpkgVersionNotInstalled(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return nil, runExit(t, 1) // dpkg-query exits 1 for unknown packages
	}
	c := &Capturer{Runner: runner}
	_, ok, err := DpkgQuery(context.Background(), c.runner(), "pkg")
	if err != nil || ok {
		t.Fatalf("expected not-installed, got ok=%v err=%v", ok, err)
	}
}

func TestDefaultDpkgVersionPropagatesTransientError(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return nil, context.Canceled // could not run the probe at all
	}
	c := &Capturer{Runner: runner}
	if _, _, err := DpkgQuery(context.Background(), c.runner(), "pkg"); err == nil {
		t.Fatal("expected transient runner error to propagate, got nil")
	}
}

func TestRpmQueryInstalledVersion(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "rpm" || strings.Join(args, " ") != "-q --qf %{VERSION}-%{RELEASE} -- pkg" {
			t.Fatalf("rpm query = %s %v", name, args)
		}
		return []byte("1.2.3-4.fc42\n"), nil
	}
	version, installed, err := RpmQuery(context.Background(), runner, "pkg")
	if err != nil || !installed || version != "1.2.3-4.fc42" {
		t.Fatalf("RpmQuery() = %q, %v, %v", version, installed, err)
	}
}

func TestRpmQueryNotInstalled(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte("package pkg is not installed\n"), runExit(t, 1)
	}
	version, installed, err := RpmQuery(context.Background(), runner, "pkg")
	if err != nil || installed || version != "" {
		t.Fatalf("RpmQuery() = %q, %v, %v; want absent", version, installed, err)
	}
}

func TestRpmQueryPropagatesTransientError(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return nil, context.Canceled
	}
	if _, _, err := RpmQuery(context.Background(), runner, "pkg"); err == nil {
		t.Fatal("expected transient runner error to propagate")
	}
}

func TestDefaultPipShowVersion(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte("Name: tt-smi\nVersion: 5.2.0\nSummary: x\n"), nil
	}
	c := &Capturer{Runner: runner}
	v, ok, err := PipShow(context.Background(), c.runner(), "/venv/python", "tt-smi")
	if err != nil || !ok || v != "5.2.0" {
		t.Fatalf("got %q, %v, %v", v, ok, err)
	}
}

func TestDefaultPipShowVersionRejectsMalformed(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte("Version: bad version!!\n"), nil
	}
	c := &Capturer{Runner: runner}
	if _, _, err := PipShow(context.Background(), c.runner(), "/venv/python", "tt-smi"); err == nil {
		t.Fatal("expected error for malformed pip version")
	}
}

func TestDefaultPipShowVersionNotInstalled(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return nil, runExit(t, 1) // pip show exits 1 when the package is absent
	}
	c := &Capturer{Runner: runner}
	_, ok, err := PipShow(context.Background(), c.runner(), "/venv/python", "tt-smi")
	if err != nil || ok {
		t.Fatalf("expected not-installed, got ok=%v err=%v", ok, err)
	}
}

func TestDefaultPipShowVersionPropagatesTransientError(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return nil, context.Canceled
	}
	c := &Capturer{Runner: runner}
	if _, _, err := PipShow(context.Background(), c.runner(), "/venv/python", "tt-smi"); err == nil {
		t.Fatal("expected transient runner error to propagate, got nil")
	}
}

func TestDefaultGitHead(t *testing.T) {
	sha := "a6d347af3980540bb16d10ec473a6b09ce6f2138"
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte(sha + "\n"), nil
	}
	c := &Capturer{Runner: runner}
	head, err := c.defaultGitHead(context.Background(), "/repo")
	if err != nil || head != sha {
		t.Fatalf("got %q, %v", head, err)
	}
}

func TestDefaultGitHeadRejectsNonSHA(t *testing.T) {
	runner := &packagemanager.MockRunner{}
	runner.RunFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		return []byte("not-a-sha\n"), nil
	}
	c := &Capturer{Runner: runner}
	if _, err := c.defaultGitHead(context.Background(), "/repo"); err == nil {
		t.Fatal("expected error for non-SHA git HEAD")
	}
}
