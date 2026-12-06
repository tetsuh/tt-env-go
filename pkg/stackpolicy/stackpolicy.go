// Package stackpolicy holds the Tenstorrent stack package policy shared by the
// install and capture engines. The ordered virtual-package list, the pinned and
// optional subsets, and the pip-package list are domain knowledge tied to the
// stack (mirroring proto1's lib/package_manager.sh), so they live in one place
// to avoid drift between the engines that consume them.
package stackpolicy

// SystemVirtualPackages is the ordered list of virtual system packages the
// installer resolves against the OS manifest.
var SystemVirtualPackages = []string{
	"cmake",
	"ninja",
	"zlib",
	"kmd",
	"topology",
	"metalium",
}

// PinnedVirtualPackages are versioned when a pin is present; an absent pin
// resolves to the current package-manager candidate. Present pins are checked
// against configured repositories before any system mutation.
var PinnedVirtualPackages = map[string]bool{
	"kmd":      true,
	"topology": true,
}

// OptionalVirtualPackages are skipped when the OS manifest does not define them
// or the stack manifest does not declare them.
var OptionalVirtualPackages = map[string]bool{
	"metalium": true,
}

// CaptureVirtualPackages is the ordered list of virtual packages whose installed
// versions capture probes: the pinned set followed by the optional set. It omits
// the unpinned build dependencies (cmake/ninja/zlib), mirroring proto1's
// _capture_system_packages.
var CaptureVirtualPackages = []string{
	"kmd",
	"topology",
	"metalium",
}

// PipPackages is the ordered list of Python packages installed into the release
// virtualenv. Missing versions resolve to current pip candidates and are recorded
// in the install lock. tt-smi and tt-flash come from PyPI rather than the
// Tenstorrent APT repository because PyPI tracks their upstream releases while
// the APT packages lag behind (#95).
var PipPackages = []string{
	"tt-smi",
	"tt-flash",
	"tt-umd",
	"textual",
	"elasticsearch",
	"tt-burnin",
}

// OptionalPipPackages are installed only when the stack manifest declares them
// in python_packages, and capture omits them when they are not installed.
// tt-burnin is optional because its latest release pins an older pyluwen than
// tt-smi and tt-flash, which would hold those back in the shared release
// virtualenv (#97).
var OptionalPipPackages = map[string]bool{
	"tt-burnin": true,
}

// IsOptionalPipPackage reports whether the named pip package is optional.
func IsOptionalPipPackage(name string) bool {
	return OptionalPipPackages[name]
}

// IsOptionalVirtualPackage reports whether the named virtual package is optional.
func IsOptionalVirtualPackage(virtual string) bool {
	return OptionalVirtualPackages[virtual]
}
