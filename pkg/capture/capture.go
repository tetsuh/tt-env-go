// Package capture implements `tt-env capture`: it probes an installed stack
// release and writes a local-only release manifest snapshotting the versions
// actually present on the machine.
//
// Unlike proto1's capture_release, which records the latest *available* versions
// (apt-cache madison, PyPI latest, git remote HEAD), this engine records the
// *installed* versions: dpkg-query for system packages, `pip show` within the
// base release virtualenv for python packages, and the local git HEAD of each
// cloned git component. The base release therefore must already be installed
// under Root/versions/<base>; its manifest supplies the component structure
// (which packages, repos, and containers exist) that the probed versions fill
// in. Container component digests are resolved from GHCR: each image-backed
// container component is pinned to the current digest of its `latest` tag,
// while ref-only components are copied from the base unchanged.
package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tetsuh/tt-env-go/pkg/catalog"
	"github.com/tetsuh/tt-env-go/pkg/manifest"
	packagemanager "github.com/tetsuh/tt-env-go/pkg/package_manager"
	"github.com/tetsuh/tt-env-go/pkg/stackpolicy"
	"github.com/tetsuh/tt-env-go/pkg/version"
)

// osManifestSuffix is the file extension of OS manifests under Root/manifests.
const osManifestSuffix = ".env"

// defaultRegistryBaseURL is the GHCR base URL used to resolve container image
// digests. It is overridable on the Capturer so tests can point at an httptest
// server.
const defaultRegistryBaseURL = "https://ghcr.io"

// ghcrLatestTag is the image reference whose digest capture pins, mirroring
// proto1's _capture_ghcr_latest_digest which always resolves "latest".
const ghcrLatestTag = "latest"

// digestRe matches a registry content digest (sha256:<64 hex>).
var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// datedReleaseRe matches the YYYY.MM.DD release names that are eligible to be a
// default capture base.
var datedReleaseRe = regexp.MustCompile(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}$`)

// Capturer captures local-only release manifests under a TT_HOME root.
type Capturer struct {
	// Root is the TT_HOME directory under which releases/, manifests/, and
	// versions/ live.
	Root string
	// Runner executes the dpkg/pip/git probe commands. When nil, an exec runner
	// is used.
	Runner packagemanager.CommandRunner
	// OSReleasePath overrides the os-release path used for OS detection. When
	// empty, manifest.DetectOS uses its default.
	OSReleasePath string
	// Logf logs informational progress. When nil, slog.Info is used.
	Logf func(format string, args ...any)

	// RegistryBaseURL is the base URL used to resolve GHCR container digests.
	// When empty, defaultRegistryBaseURL is used. It exists primarily to make
	// digest resolution testable against an httptest server.
	RegistryBaseURL string
	// HTTPClient performs the GHCR token and manifest requests. When nil, a
	// client with a sane timeout is used.
	HTTPClient *http.Client

	// The probe functions below are injectable for testing; when nil the
	// runner-backed defaults are used.
	DpkgVersion    func(ctx context.Context, name string) (string, bool, error)
	PipShowVersion func(ctx context.Context, venvPython, pkg string) (string, bool, error)
	GitHead        func(ctx context.Context, repoDir string) (string, error)
	// GHCRDigest resolves the content digest of imageURL at the given tag. When
	// nil, the default net/http-based resolver is used.
	GHCRDigest func(ctx context.Context, imageURL, tag string) (string, error)
}

// Options modifies a capture.
type Options struct {
	// Base is the release whose manifest structure (system/pip package lists,
	// git and container components) seeds the capture. When empty, the latest
	// installed dated release is used.
	Base string
	// ProbeRelease is the installed release tree whose versions are probed
	// (virtualenv pip versions and git clone HEADs). When empty, the base
	// release tree is probed. It lets "install --latest --base B R" stage the
	// latest versions into versions/R and then "capture R --base B --from R"
	// record them without requiring B itself to be installed.
	ProbeRelease string
	// DryRun renders the manifest without writing it.
	DryRun bool
	// Force overwrites an existing target manifest.
	Force bool
}

// Result reports the outcome of a capture.
type Result struct {
	Release      string
	BaseRelease  string
	ProbeRelease string
	Path         string
	Written      bool
	// ManifestJSON is the rendered manifest, always populated.
	ManifestJSON []byte
}

func (c *Capturer) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
		return
	}
	slog.Info(fmt.Sprintf(format, args...))
}

func (c *Capturer) runner() packagemanager.CommandRunner {
	if c.Runner != nil {
		return c.Runner
	}
	return packagemanager.ExecRunner{}
}

func (c *Capturer) dpkgVersion(ctx context.Context, name string) (string, bool, error) {
	if c.DpkgVersion != nil {
		return c.DpkgVersion(ctx, name)
	}
	return DpkgQuery(ctx, c.runner(), name)
}

func (c *Capturer) pipShowVersion(ctx context.Context, venvPython, pkg string) (string, bool, error) {
	if c.PipShowVersion != nil {
		return c.PipShowVersion(ctx, venvPython, pkg)
	}
	return PipShow(ctx, c.runner(), venvPython, pkg)
}

func (c *Capturer) gitHead(ctx context.Context, repoDir string) (string, error) {
	if c.GitHead != nil {
		return c.GitHead(ctx, repoDir)
	}
	return c.defaultGitHead(ctx, repoDir)
}

func (c *Capturer) ghcrDigest(ctx context.Context, imageURL, tag string) (string, error) {
	if c.GHCRDigest != nil {
		return c.GHCRDigest(ctx, imageURL, tag)
	}
	return c.defaultGHCRDigest(ctx, imageURL, tag)
}

// Capture probes the installed base release and renders (and, unless DryRun,
// writes) a local-only manifest for release.
func (c *Capturer) Capture(ctx context.Context, release string, opts Options) (Result, error) {
	if err := version.ValidateRelease(release); err != nil {
		return Result{}, err
	}

	inst := &version.Installer{Root: c.Root}
	// Local-only manifests live outside the catalog cache so "tt-env update"
	// cannot delete them; capture refuses to shadow an existing manifest
	// (local or catalog) without --force, and non-forced publication never
	// replaces a target created after this check.
	target := filepath.Join(catalog.LocalDir(c.Root), release+".json")
	var catalogShadowed bool
	if existing, local, err := catalog.Path(c.Root, release); err == nil {
		catalogShadowed = !local
		if !opts.DryRun && !opts.Force {
			if local {
				return Result{}, fmt.Errorf("capture: local release manifest already exists: %s (use --force to overwrite)", existing)
			}
			return Result{}, fmt.Errorf("capture: catalog already defines release %s (%s); a local manifest would shadow it (use --force to capture anyway)", release, existing)
		}
	}

	baseRelease, probeRelease, baseManifest, err := c.resolveBase(release, opts.Base, opts.ProbeRelease, inst)
	if err != nil {
		return Result{}, err
	}

	osm, err := c.resolveOSManifest()
	if err != nil {
		return Result{}, err
	}

	systemPackages, err := c.captureSystemPackages(ctx, osm, baseManifest)
	if err != nil {
		return Result{}, err
	}
	pythonPackages, err := c.capturePythonPackages(ctx, inst, probeRelease)
	if err != nil {
		return Result{}, err
	}
	gitComponents, err := c.captureGitComponents(ctx, inst, probeRelease, baseManifest)
	if err != nil {
		return Result{}, err
	}

	// Resolve container component digests from GHCR. Ref-only components are
	// carried over unchanged; image-backed components are pinned to the current
	// digest of their latest tag.
	containerComponents, err := c.captureContainerComponents(ctx, baseManifest)
	if err != nil {
		return Result{}, err
	}

	captured := &manifest.Manifest{
		Release:             release,
		Description:         captureDescription(release, baseRelease, probeRelease),
		Components:          BuildComponents(baseManifest, systemPackages, pythonPackages),
		SystemPackages:      systemPackages,
		PythonPackages:      pythonPackages,
		GitComponents:       gitComponents,
		ContainerComponents: containerComponents,
	}
	if err := captured.Validate(); err != nil {
		return Result{}, fmt.Errorf("capture: captured manifest is invalid: %w", err)
	}

	rendered, err := json.MarshalIndent(captured, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("capture: render manifest: %w", err)
	}
	rendered = append(rendered, '\n')

	result := Result{Release: release, BaseRelease: baseRelease, ProbeRelease: probeRelease, Path: target, ManifestJSON: rendered}
	if opts.DryRun {
		return result, nil
	}

	if err := writeManifestAtomically(target, rendered, opts.Force); err != nil {
		return Result{}, err
	}
	result.Written = true
	c.logf("Captured local release manifest: %s", target)
	if catalogShadowed {
		c.logf("Local manifest %s overrides the catalog manifest for release %s", target, release)
	}
	return result, nil
}

// captureDescription renders the manifest description, noting the structure
// (base) release and, when it differs, the release tree the versions were
// probed from.
func captureDescription(release, baseRelease, probeRelease string) string {
	if probeRelease != "" && probeRelease != baseRelease {
		return fmt.Sprintf("Local-only Tenstorrent stack snapshot %s, structured from %s, versions probed from %s", release, baseRelease, probeRelease)
	}
	return fmt.Sprintf("Local-only Tenstorrent stack snapshot %s, captured from %s", release, baseRelease)
}

// resolveBase determines the base release (whose manifest structure seeds the
// capture) and the probe release (whose installed tree is read), and loads the
// base manifest. The probe release must be installed so its virtualenv and git
// clones can be read. When probeRelease is empty it defaults to the base, in
// which case the base must itself be installed; when it is given explicitly the
// base manifest only needs to load (it need not be installed).
func (c *Capturer) resolveBase(release, requested, requestedProbe string, inst *version.Installer) (string, string, *manifest.Manifest, error) {
	base := requested
	if base == "" {
		latest, err := c.latestInstalledBase(release, inst)
		if err != nil {
			return "", "", nil, err
		}
		base = latest
	} else if err := version.ValidateRelease(base); err != nil {
		return "", "", nil, err
	}

	probe := requestedProbe
	if probe == "" {
		probe = base
	} else if err := version.ValidateRelease(probe); err != nil {
		return "", "", nil, err
	}

	if !inst.IsInstalled(probe) {
		return "", "", nil, fmt.Errorf("capture: probe release %s is not installed at %s; capture reads installed versions", probe, inst.ReleaseDir(probe))
	}

	basePath, _, err := catalog.Path(c.Root, base)
	if err != nil {
		return "", "", nil, fmt.Errorf("capture: load base manifest: %w", err)
	}
	baseManifest, err := manifest.Load(basePath)
	if err != nil {
		return "", "", nil, fmt.Errorf("capture: load base manifest: %w", err)
	}
	return base, probe, baseManifest, nil
}

// latestInstalledBase returns the lexicographically latest dated release that is
// installed and is not the capture target, searching both the local manifest
// directory and the catalog cache. Dated names sort chronologically.
func (c *Capturer) latestInstalledBase(release string, inst *version.Installer) (string, error) {
	entries, _ := catalog.Available(c.Root)
	var candidates []string
	for _, e := range entries {
		if e.Release == release || !datedReleaseRe.MatchString(e.Release) {
			continue
		}
		if inst.IsInstalled(e.Release) {
			candidates = append(candidates, e.Release)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("capture: no installed dated base release found; install one or pass --base")
	}
	sort.Strings(candidates)
	return candidates[len(candidates)-1], nil
}

// resolveOSManifest detects the host OS, loads the matching OS manifest, and
// requires an apt-based manager (the only manager capture supports).
func (c *Capturer) resolveOSManifest() (*manifest.OSManifest, error) {
	osInfo, err := manifest.DetectOS(c.OSReleasePath)
	if err != nil {
		return nil, err
	}
	manifestsDir := filepath.Join(c.Root, "manifests")
	entries, err := os.ReadDir(manifestsDir)
	if err != nil {
		return nil, fmt.Errorf("capture: read OS manifests directory: %w", err)
	}
	var available []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), osManifestSuffix) {
			available = append(available, strings.TrimSuffix(entry.Name(), osManifestSuffix))
		}
	}
	key, err := osInfo.ResolveManifestKey(available)
	if err != nil {
		return nil, err
	}
	osm, err := manifest.LoadOSManifest(filepath.Join(manifestsDir, key+osManifestSuffix))
	if err != nil {
		return nil, err
	}
	if osm.PackageManager() != "apt" {
		return nil, fmt.Errorf("capture: only apt OS manifests are supported, got %q", osm.PackageManager())
	}
	return osm, nil
}

// captureSystemPackages probes the installed version of each pinned and optional
// virtual package. A missing pinned package is a hard error; a missing optional
// package is omitted (not inherited from the base, which would misrepresent the
// installed state).
func (c *Capturer) captureSystemPackages(ctx context.Context, osm *manifest.OSManifest, base *manifest.Manifest) (map[string]string, error) {
	out := make(map[string]string)
	for _, virtual := range stackpolicy.CaptureVirtualPackages {
		name, ok := osm.ResolvePackage(virtual)
		if !ok {
			if stackpolicy.IsOptionalVirtualPackage(virtual) {
				continue
			}
			return nil, fmt.Errorf("capture: failed to resolve system package from OS manifest: %q", virtual)
		}
		ver, installed, err := c.dpkgVersion(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("capture: probe system package %q: %w", name, err)
		}
		if !installed {
			if stackpolicy.IsOptionalVirtualPackage(virtual) {
				c.logf("Optional system package %s (%s) is not installed; omitting from capture", virtual, name)
				continue
			}
			return nil, fmt.Errorf("capture: required system package %q (%s) is not installed", virtual, name)
		}
		out[virtual] = ver
	}
	return out, nil
}

// capturePythonPackages probes the installed version of each pip package within
// the base release virtualenv. Every required pip package must be installed;
// a missing optional one is omitted.
func (c *Capturer) capturePythonPackages(ctx context.Context, inst *version.Installer, probeRelease string) (map[string]string, error) {
	venvPython := filepath.Join(inst.ReleaseDir(probeRelease), "venv", "bin", "python")
	if _, err := os.Stat(venvPython); err != nil {
		return nil, fmt.Errorf("capture: probe release %s has no virtualenv python at %s: %w", probeRelease, venvPython, err)
	}
	out := make(map[string]string, len(stackpolicy.PipPackages))
	for _, pkg := range stackpolicy.PipPackages {
		ver, installed, err := c.pipShowVersion(ctx, venvPython, pkg)
		if err != nil {
			return nil, fmt.Errorf("capture: probe python package %q: %w", pkg, err)
		}
		if !installed {
			if stackpolicy.IsOptionalPipPackage(pkg) {
				c.logf("Optional python package %s is not installed; omitting from capture", pkg)
				continue
			}
			return nil, fmt.Errorf("capture: required python package %q is not installed in %s", pkg, venvPython)
		}
		out[pkg] = ver
	}
	return out, nil
}

// captureGitComponents records each base git component's URL and the local HEAD
// of its installed clone.
func (c *Capturer) captureGitComponents(ctx context.Context, inst *version.Installer, probeRelease string, base *manifest.Manifest) (map[string]manifest.GitComponent, error) {
	out := make(map[string]manifest.GitComponent, len(base.GitComponents))
	if len(base.GitComponents) == 0 {
		return out, nil
	}
	srcRoot := filepath.Join(inst.ReleaseDir(probeRelease), "src")
	names := make([]string, 0, len(base.GitComponents))
	for name := range base.GitComponents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		repoDir := filepath.Join(srcRoot, name)
		if _, err := os.Stat(repoDir); err != nil {
			return nil, fmt.Errorf("capture: git component %q is not installed at %s: %w", name, repoDir, err)
		}
		head, err := c.gitHead(ctx, repoDir)
		if err != nil {
			return nil, err
		}
		out[name] = manifest.GitComponent{URL: base.GitComponents[name].URL, Version: head}
	}
	return out, nil
}

// captureContainerComponents resolves the base release's container components.
// Ref-only components (those that alias another component) are carried over
// unchanged; image-backed components are pinned to the current GHCR digest of
// their latest tag, mirroring proto1's _capture_container_components. The
// returned map is always non-nil so the rendered manifest emits an object
// rather than a JSON null.
func (c *Capturer) captureContainerComponents(ctx context.Context, base *manifest.Manifest) (map[string]manifest.ContainerComponent, error) {
	out := make(map[string]manifest.ContainerComponent, len(base.ContainerComponents))
	names := make([]string, 0, len(base.ContainerComponents))
	for name := range base.ContainerComponents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cc := base.ContainerComponents[name]
		// Ref-only components alias another component; copy them unchanged.
		// A ref takes precedence over an image URL, matching proto1.
		if cc.Ref != "" || cc.ImageURL == "" {
			out[name] = cc
			continue
		}
		digest, err := c.ghcrDigest(ctx, cc.ImageURL, ghcrLatestTag)
		if err != nil {
			return nil, fmt.Errorf("capture: resolve container component %q (%s): %w", name, cc.ImageURL, err)
		}
		out[name] = manifest.ContainerComponent{ImageURL: cc.ImageURL, ImageTag: digest}
		c.logf("Pinned container component %s to %s@%s", name, cc.ImageURL, digest)
	}
	return out, nil
}

// defaultGHCRDigest resolves the content digest of a GHCR image at the given tag
// using an anonymous pull token followed by a manifest HEAD request, reading the
// Docker-Content-Digest response header. It mirrors proto1's
// _capture_ghcr_latest_digest but is implemented natively with net/http.
func (c *Capturer) defaultGHCRDigest(ctx context.Context, imageURL, tag string) (string, error) {
	const ghcrPrefix = "ghcr.io/"
	if !strings.HasPrefix(imageURL, ghcrPrefix) {
		return "", fmt.Errorf("unsupported container registry (only %s is supported): %q", ghcrPrefix, imageURL)
	}
	repo := strings.TrimPrefix(imageURL, ghcrPrefix)
	if repo == "" {
		return "", fmt.Errorf("container image URL is missing a repository path: %q", imageURL)
	}

	base := c.RegistryBaseURL
	if base == "" {
		base = defaultRegistryBaseURL
	}
	base = strings.TrimRight(base, "/")

	token, err := c.ghcrPullToken(ctx, base, repo)
	if err != nil {
		return "", err
	}

	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", base, repo, tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, manifestURL, nil)
	if err != nil {
		return "", fmt.Errorf("build manifest request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", strings.Join([]string{
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.v2+json",
	}, ", "))

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch manifest digest: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("fetch manifest digest: unexpected status %s", resp.Status)
	}

	digest := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest"))
	if !digestRe.MatchString(digest) {
		return "", fmt.Errorf("manifest digest not found or malformed (Docker-Content-Digest=%q)", digest)
	}
	return digest, nil
}

// ghcrPullToken fetches an anonymous pull token for repo from the registry's
// token endpoint.
func (c *Capturer) ghcrPullToken(ctx context.Context, base, repo string) (string, error) {
	tokenURL := fmt.Sprintf("%s/token?service=ghcr.io&scope=repository:%s:pull", base, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", fmt.Errorf("build token request: %w", err)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch registry token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("fetch registry token: unexpected status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read registry token: %w", err)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("parse registry token: %w", err)
	}
	if payload.Token == "" {
		return "", fmt.Errorf("registry token response did not include a token")
	}
	return payload.Token, nil
}

func (c *Capturer) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// BuildComponents seeds the components map from the base manifest and
// overrides the kmd/smi entries with the freshly resolved versions, mirroring
// proto1's _capture_components while keeping the base tt-metal and firmware
// entries. It is shared with the install engine, which resolves the same
// overrides when writing install-time locks.
func BuildComponents(base *manifest.Manifest, systemPackages, pythonPackages map[string]string) map[string]manifest.Component {
	out := make(map[string]manifest.Component, len(base.Components)+2)
	for name, comp := range base.Components {
		out[name] = comp
	}
	if kmd := systemPackages["kmd"]; kmd != "" {
		out["tt-kmd"] = manifest.Component{Version: "ttkmd-" + kmd}
	}
	if smi := pythonPackages["tt-smi"]; smi != "" {
		out["tt-smi"] = manifest.Component{Version: "v" + smi}
	}
	return out
}

// writeManifestAtomically writes data to target via a temp file in the same
// directory followed by a rename, so a reader never sees a partial manifest.
// When replace is false the target is created with link(2), which fails
// atomically if the target already exists, so a manifest created after the
// caller's preflight check is never overwritten without --force.
func writeManifestAtomically(target string, data []byte, replace bool) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("capture: create releases directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".capture-*.json")
	if err != nil {
		return fmt.Errorf("capture: create temp manifest: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("capture: write temp manifest: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fmt.Errorf("capture: chmod temp manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("capture: close temp manifest: %w", err)
	}
	if replace {
		if err := os.Rename(tmpName, target); err != nil {
			return fmt.Errorf("capture: write manifest %s: %w", target, err)
		}
		return nil
	}
	// link(2) fails atomically when the target exists, unlike rename(2),
	// which would replace it.
	if err := os.Link(tmpName, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("capture: release manifest already exists: %s (use --force to overwrite)", target)
		}
		return fmt.Errorf("capture: write manifest %s: %w", target, err)
	}
	return nil
}
