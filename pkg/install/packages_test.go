package install

import (
	"testing"

	"github.com/tetsuh/tt-env-go/pkg/manifest"
)

// TestResolvePipPackagesOptionalTtBurnin checks that tt-burnin is installed
// only when the stack manifest declares it, in pinned and upgrade modes (#97).
func TestResolvePipPackagesOptionalTtBurnin(t *testing.T) {
	tests := []struct {
		name     string
		python   map[string]string
		upgrade  bool
		want     bool
		wantVers string
	}{
		{name: "undeclared pinned", python: map[string]string{"tt-smi": "6.8.1"}, want: false},
		{name: "undeclared upgrade", python: nil, upgrade: true, want: false},
		{name: "declared pinned", python: map[string]string{"tt-burnin": "0.4.5"}, want: true, wantVers: "0.4.5"},
		{name: "declared upgrade", python: map[string]string{"tt-burnin": "0.4.5"}, upgrade: true, want: true, wantVers: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePipPackages(&manifest.Manifest{PythonPackages: tc.python}, tc.upgrade)
			if err != nil {
				t.Fatalf("resolvePipPackages: %v", err)
			}
			ver, ok := got["tt-burnin"]
			if ok != tc.want {
				t.Fatalf("tt-burnin included = %v, want %v (got %v)", ok, tc.want, got)
			}
			if ok && ver != tc.wantVers {
				t.Errorf("tt-burnin version = %q, want %q", ver, tc.wantVers)
			}
			// Required pip packages are always resolved.
			for _, name := range []string{"tt-smi", "tt-flash", "tt-umd", "textual", "elasticsearch"} {
				if _, ok := got[name]; !ok {
					t.Errorf("required pip package %s missing (got %v)", name, got)
				}
			}
		})
	}
}
