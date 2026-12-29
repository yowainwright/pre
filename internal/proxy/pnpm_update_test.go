package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yowainwright/pre/internal/manager"
	"github.com/yowainwright/pre/internal/security"
)

type pnpmUpdateTest struct {
	dir      string
	log      string
	original map[string]string
	queries  []security.Query
	executed []string
}

const pnpmOriginalManifest = `{"name":"app","version":"1.0.0","dependencies":{"direct":"^1.0.0"}}`
const pnpmStandaloneProject = false
const pnpmWorkspaceProject = true
const pnpmCandidateManifest = `{"name":"app","version":"1.0.0","dependencies":{"direct":"^2.0.0"}}`
const pnpmCandidateLock = "lockfileVersion: '9.0'\npackages:\n  direct@2.0.0:\n    resolution: {integrity: sha512-fixture}\n  transitive@3.0.0:\n    resolution: {integrity: sha512-fixture}\nsnapshots:\n  direct@2.0.0:\n    dependencies:\n      transitive: 3.0.0\n  transitive@3.0.0: {}\n"
const pnpmDependencyPatch = "--- a/index.js\n+++ b/index.js\n@@ -1 +1 @@\n-module.exports = 1;\n+module.exports = 2;\n"

func TestInterceptPNPMUpdateScansCandidate(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	Intercept(manager.Get("pnpm"), []string{"update", "--latest"})
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFrozenInstall(t, fixture)
	assertPNPMFile(t, fixture.dir, "package.json", pnpmCandidateManifest)
	assertPNPMFile(t, fixture.dir, "pnpm-lock.yaml", pnpmCandidateLock)
}

func TestInterceptPNPMUpdateScansCandidateWhenPNPMWarns(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	t.Setenv("PRE_TEST_PNPM_MODE", "graph-warning")
	Intercept(manager.Get("pnpm"), []string{"update", "--latest"})
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFrozenInstall(t, fixture)
}

func TestPNPMUpdateStagesDependencyPatches(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	setupPNPMDependencyPatch(t, fixture)
	assertPNPMStagedPatch(t, fixture)
}

func TestPNPMUpdateStagesPatchesWithoutRootManifest(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	setupPNPMDependencyPatch(t, fixture)
	removePNPMRootManifest(t, fixture)
	assertPNPMStagedPatch(t, fixture)
}

func TestPNPMUpdateStagesManifestPatches(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	manifest := `{"name":"app","pnpm":{"patchedDependencies":{"direct@2.0.0":"patches/direct.patch"}}}`
	writePNPMTestFile(t, fixture.dir, "package.json", manifest)
	writePNPMTestFile(t, fixture.dir, "patches/direct.patch", pnpmDependencyPatch)
	assertPNPMStagedPatch(t, fixture)
}

func TestPNPMUpdateRejectsOutsidePatchPaths(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writePNPMTestFile(t, outside, "outside.patch", pnpmDependencyPatch)
	paths := []string{"", "../outside.patch", filepath.Join(outside, "outside.patch")}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			update := &pnpmUpdate{root: root, files: make(map[string]pnpmProjectFile)}
			if err := update.snapshotPatch(path); err == nil {
				t.Fatalf("expected unsafe patch path %q to be rejected", path)
			}
		})
	}
}

func TestPNPMUpdateRejectsPatchDirectoryEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writePNPMTestFile(t, outside, "direct.patch", pnpmDependencyPatch)
	if err := os.Symlink(outside, filepath.Join(root, "patches")); err != nil {
		t.Fatal(err)
	}
	update := &pnpmUpdate{root: root, files: make(map[string]pnpmProjectFile)}
	if err := update.snapshotPatch("patches/direct.patch"); err == nil {
		t.Fatal("expected a symlinked patch directory outside the project to be rejected")
	}
}

func TestPNPMUpdateNativePatchedResolution(t *testing.T) {
	if os.Getenv("PRE_TEST_PNPM_NATIVE") != "1" {
		t.Skip("set PRE_TEST_PNPM_NATIVE=1 for native patched project resolution")
	}
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	setupPNPMNative(t, fixture, pnpmWorkspaceProject)
	setupPNPMDependencyPatch(t, fixture)
	Intercept(manager.Get("pnpm"), []string{"update", "--latest", "--recursive"})
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFrozenInstall(t, fixture)
	assertPNPMFile(t, fixture.dir, "patches/direct.patch", pnpmDependencyPatch)
}

func TestPNPMUpdateNativeWithoutRootManifest(t *testing.T) {
	if os.Getenv("PRE_TEST_PNPM_NATIVE") != "1" {
		t.Skip("set PRE_TEST_PNPM_NATIVE=1 for native workspace resolution")
	}
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	setupPNPMNative(t, fixture, pnpmWorkspaceProject)
	setupPNPMDependencyPatch(t, fixture)
	removePNPMRootManifest(t, fixture)
	Intercept(manager.Get("pnpm"), []string{"update", "--latest", "--recursive"})
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFrozenInstall(t, fixture)
	assertPNPMFile(t, fixture.dir, "patches/direct.patch", pnpmDependencyPatch)
}

func TestPNPMUpdateRejectsConcurrentPatchEdits(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	setupPNPMDependencyPatch(t, fixture)
	t.Cleanup(withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		fixture.queries = append(fixture.queries, queries...)
		writePNPMTestFile(t, fixture.dir, "patches/direct.patch", "concurrent edit")
		return make([][]security.Vulnerability, len(queries)), nil
	}))
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFile(t, fixture.dir, "patches/direct.patch", "concurrent edit")
	assertPNPMFile(t, fixture.dir, "pnpm-lock.yaml", fixture.original["pnpm-lock.yaml"])
	if fixture.executed != nil {
		t.Fatalf("patch changed during scanning but installation ran: %v", fixture.executed)
	}
}

func TestInterceptPNPMUpdateNativeResolution(t *testing.T) {
	if os.Getenv("PRE_TEST_PNPM_NATIVE") != "1" {
		t.Skip("set PRE_TEST_PNPM_NATIVE=1 to verify the installed pnpm against a local metadata registry")
	}
	for _, workspace := range []bool{false, true} {
		t.Run(fmt.Sprintf("workspace=%v", workspace), func(t *testing.T) {
			fixture := setupPNPMUpdate(t, workspace)
			setupPNPMNative(t, fixture, workspace)
			args := []string{"update", "--latest"}
			if workspace {
				args = append(args, "--recursive")
			}
			Intercept(manager.Get("pnpm"), args)
			assertPNPMCandidateScan(t, fixture)
			assertPNPMFrozenInstall(t, fixture)
		})
	}
}

func TestPNPMUpdateNativeFrozenInstall(t *testing.T) {
	if os.Getenv("PRE_TEST_PNPM_NATIVE") != "1" {
		t.Skip("set PRE_TEST_PNPM_NATIVE=1 for the native install test")
	}
	fixture, store := setupPNPMRealInstall(t)
	args := []string{"update", "is-odd@3.0.1", "--store-dir", store, "--ignore-scripts"}
	Intercept(manager.Get("pnpm"), args)
	want := []security.Query{{Ecosystem: "npm", Name: "is-number", Version: "6.0.0"}, {Ecosystem: "npm", Name: "is-odd", Version: "3.0.1"}}
	if !slices.Equal(fixture.queries, want) {
		t.Fatalf("scanned %v, want %v", fixture.queries, want)
	}
	assertPNPMFrozenInstall(t, fixture)
	direct, err := filepath.EvalSymlinks(filepath.Join(fixture.dir, "node_modules/is-odd"))
	if err != nil {
		t.Fatal(err)
	}
	assertPNPMInstalledVersion(t, filepath.Join(direct, "package.json"), "3.0.1")
	transitive := filepath.Join(filepath.Dir(direct), "is-number/package.json")
	assertPNPMInstalledVersion(t, transitive, "6.0.0")
}

func TestInterceptPNPMWorkspaceUpdate(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	args := []string{"--dir", filepath.Join(fixture.dir, "packages/app"), "update", "--latest"}
	Intercept(manager.Get("pnpm"), args)
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFrozenInstall(t, fixture)
	assertPNPMFile(t, fixture.dir, "packages/app/package.json", pnpmCandidateManifest)
	assertPNPMFile(t, fixture.dir, "pnpm-workspace.yaml", "packages:\n  - packages/*\ncatalog:\n  direct: ^2.0.0\n")
}

func TestInterceptPNPMWorkspaceFilterBeforeCommand(t *testing.T) {
	for _, flag := range []string{"-F", "--filter-prod"} {
		t.Run(flag, func(t *testing.T) {
			fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
			t.Cleanup(withExecFn(func(string, []string) { t.Fatal("workspace update bypassed scanning") }))
			args := []string{flag, "app", "--dir", fixture.dir, "update", "--latest"}
			Intercept(manager.Get("pnpm"), args)
			assertPNPMCandidateScan(t, fixture)
			assertPNPMFrozenInstall(t, fixture)
		})
	}
}

func TestInterceptPNPMUpdateFailuresPreserveProject(t *testing.T) {
	for _, mode := range []string{"resolve-error", "list-error", "bad-json", "missing-transitive", "private-source", "wrong-artifact", "empty-graph", "manager-update"} {
		t.Run(mode, func(t *testing.T) {
			fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
			t.Setenv("PRE_TEST_PNPM_MODE", mode)
			expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
			assertPNPMOriginals(t, fixture)
			assertPNPMResolved(t, fixture)
		})
	}
}

func TestInterceptPNPMUpdateScanFailurePreservesProject(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	t.Cleanup(withSecurityBatchCheck(func([]security.Query) ([][]security.Vulnerability, error) {
		return nil, errors.New("scanner unavailable")
	}))
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMOriginals(t, fixture)
	assertPNPMResolved(t, fixture)
}

func TestInterceptPNPMUpdateDeniedPreservesProject(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmWorkspaceProject)
	t.Cleanup(withStdinInput("n\n"))
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMCandidateScan(t, fixture)
	assertPNPMOriginals(t, fixture)
}

func TestInterceptPNPMUpdateLimitPreservesProject(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	t.Setenv(envMaxPackages, "1")
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMOriginals(t, fixture)
	assertPNPMResolved(t, fixture)
}

func TestInterceptPNPMUpdateLockfileOnly(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	Intercept(manager.Get("pnpm"), []string{"update", "--latest", "--lockfile-only"})
	assertPNPMCandidateScan(t, fixture)
	if fixture.executed != nil {
		t.Fatalf("lockfile-only update installed packages: %v", fixture.executed)
	}
	assertPNPMFile(t, fixture.dir, "pnpm-lock.yaml", pnpmCandidateLock)
}

func TestInterceptPNPMUpdateRejectsUnsafeOptions(t *testing.T) {
	for _, option := range []string{"--global", "--lockfile-dir=elsewhere", "--no-lockfile", "--config.ignore-scripts=false"} {
		t.Run(option, func(t *testing.T) {
			fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
			args := []string{"update", "--latest", option}
			expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), args) })
			assertPNPMOriginals(t, fixture)
		})
	}
}

func TestInterceptPNPMUpdateRejectsConcurrentChanges(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	t.Cleanup(withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		fixture.queries = append(fixture.queries, queries...)
		writePNPMTestFile(t, fixture.dir, "package.json", "concurrent edit")
		return make([][]security.Vulnerability, len(queries)), nil
	}))
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMCandidateScan(t, fixture)
	assertPNPMFile(t, fixture.dir, "package.json", "concurrent edit")
	assertPNPMFile(t, fixture.dir, "pnpm-lock.yaml", fixture.original["pnpm-lock.yaml"])
}

func TestPNPMUpdateLocksPublicationThroughInstall(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	t.Cleanup(withPNPMInstall(func(string, []string) int {
		other := &pnpmUpdate{root: fixture.dir}
		if _, err := other.installCandidate(nil); err == nil {
			t.Fatal("concurrent publication was allowed")
		}
		return 0
	}))
	Intercept(manager.Get("pnpm"), []string{"update", "--latest"})
	other := &pnpmUpdate{root: fixture.dir, lockfileOnly: true}
	if _, err := other.installCandidate(nil); err != nil {
		t.Fatalf("project lock was not released: %v", err)
	}
}

func TestPNPMUpdateRecoversAfterAbruptExit(t *testing.T) {
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestPNPMUpdateAbruptExitProcess$")
	command.Env = append(os.Environ(), "PRE_TEST_PNPM_LOCK_ROOT="+root)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("install subprocess failed: %v\n%s", err, output)
	}
	update := &pnpmUpdate{root: root, lockfileOnly: true}
	if _, err := update.installCandidate(nil); err != nil {
		t.Fatalf("abandoned install blocked the next update: %v", err)
	}
}

func TestPNPMUpdateAbruptExitProcess(t *testing.T) {
	root := os.Getenv("PRE_TEST_PNPM_LOCK_ROOT")
	if root == "" {
		return
	}
	pnpmInstallFn = func(string, []string) int {
		os.Exit(0)
		return 0
	}
	update := &pnpmUpdate{root: root}
	if _, err := update.installCandidate(nil); err != nil {
		t.Fatal(err)
	}
	t.Fatal("subprocess did not exit during installation")
}

func TestInterceptPNPMUpdateRejectsProjectHooks(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	writePNPMTestFile(t, fixture.dir, ".pnpmfile.cjs", "throw new Error('hook must not execute');\n")
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMOriginals(t, fixture)
}

func TestInterceptPNPMUpdateRejectsDifferentPinnedManager(t *testing.T) {
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	manifest := strings.TrimSuffix(pnpmOriginalManifest, "}") + `,"packageManager":"pnpm@99.0.0"}`
	fixture.original["package.json"] = manifest
	writePNPMTestFile(t, fixture.dir, "package.json", manifest)
	expectProcessExit(t, 1, func() { Intercept(manager.Get("pnpm"), []string{"update", "--latest"}) })
	assertPNPMOriginals(t, fixture)
	if pnpmFixtureRan(t, fixture, "update") {
		t.Fatal("resolved with a different pnpm version than the project requested")
	}
}

func TestPNPMUpdateFixtureProcess(t *testing.T) {
	if os.Getenv("PRE_TEST_PNPM_ROOT") == "" {
		return
	}
	index := slices.Index(os.Args, "--")
	args := os.Args[index+1:]
	recordPNPMFixtureCommand(t, args)
	dir, err := installProjectDir(manager.Get("pnpm"), args)
	if err != nil {
		t.Fatal(err)
	}
	pnpmFixtureCommand(t, dir, args)
	os.Exit(0)
}

func setupPNPMRealInstall(t *testing.T) (*pnpmUpdateTest, string) {
	t.Helper()
	fixture := setupPNPMUpdate(t, pnpmStandaloneProject)
	path, err := exec.LookPath("pnpm")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRE_EXEC_PATH", path)
	store := t.TempDir()
	initializePNPMRealProject(t, fixture, store)
	t.Cleanup(withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		assertPNPMOriginals(t, fixture)
		fixture.queries = append(fixture.queries, queries...)
		return make([][]security.Vulnerability, len(queries)), nil
	}))
	t.Cleanup(withPNPMInstall(func(name string, args []string) int {
		fixture.executed = slices.Clone(args)
		return runManagerCommand(name, args)
	}))
	return fixture, store
}

func initializePNPMRealProject(t *testing.T, fixture *pnpmUpdateTest, store string) {
	t.Helper()
	preparePNPMRealProject(t, fixture)
	args := []string{"install", "--dir", fixture.dir, "--store-dir", store, "--ignore-scripts"}
	if _, err := pnpmMetadataCommand(args); err != nil {
		t.Fatal(err)
	}
	lockfile, err := os.ReadFile(filepath.Join(fixture.dir, "pnpm-lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	fixture.original["pnpm-lock.yaml"] = string(lockfile)
	assertPNPMInstalledVersion(t, filepath.Join(fixture.dir, "node_modules/is-odd/package.json"), "2.0.0")
}

func preparePNPMRealProject(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	manifest := `{"name":"app","version":"1.0.0","dependencies":{"is-odd":"2.0.0"}}`
	fixture.original["package.json"] = manifest
	fixture.original[".npmrc"] = "registry=https://registry.npmjs.org/\n"
	writePNPMTestFile(t, fixture.dir, "package.json", manifest)
	writePNPMTestFile(t, fixture.dir, ".npmrc", fixture.original[".npmrc"])
	if err := os.Remove(filepath.Join(fixture.dir, "pnpm-lock.yaml")); err != nil {
		t.Fatal(err)
	}
}

func assertPNPMInstalledVersion(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != want {
		t.Fatalf("installed %s version %q, want %q", path, manifest.Version, want)
	}
}

func setupPNPMNative(t *testing.T, fixture *pnpmUpdateTest, workspace bool) {
	t.Helper()
	path, err := exec.LookPath("pnpm")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRE_EXEC_PATH", path)
	if err := os.Remove(filepath.Join(fixture.dir, "pnpm-lock.yaml")); err != nil {
		t.Fatal(err)
	}
	delete(fixture.original, "pnpm-lock.yaml")
	if workspace {
		setupPNPMNativeWorkspace(t, fixture)
	}
	setupPNPMNativeRegistry(t, fixture)
}

func setupPNPMNativeWorkspace(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	manifest := `{"name":"app","version":"1.0.0","dependencies":{"direct":"catalog:","shared":"workspace:*"}}`
	fixture.original["packages/app/package.json"] = manifest
	writePNPMTestFile(t, fixture.dir, "packages/app/package.json", manifest)
	shared := `{"name":"shared","version":"1.0.0"}`
	fixture.original["packages/shared/package.json"] = shared
	writePNPMTestFile(t, fixture.dir, "packages/shared/package.json", shared)
}

func setupPNPMNativeRegistry(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	registry := httptest.NewServer(http.HandlerFunc(pnpmTestMetadata))
	t.Cleanup(registry.Close)
	configuration := "registry=" + registry.URL + "\n"
	fixture.original[".npmrc"] = configuration
	writePNPMTestFile(t, fixture.dir, ".npmrc", configuration)
	t.Setenv("npm_config_store_dir", filepath.Join(t.TempDir(), "store"))
}

func pnpmTestMetadata(response http.ResponseWriter, request *http.Request) {
	name := strings.TrimPrefix(request.URL.Path, "/")
	version := "2.0.0"
	if name == "transitive" {
		version = "3.0.0"
	}
	tarball := fmt.Sprintf("https://registry.npmjs.org/%s/-/%s-%s.tgz", name, name, version)
	dist := map[string]string{"tarball": tarball, "integrity": "sha512-fixture"}
	entry := map[string]any{"name": name, "version": version, "dist": dist}
	if name == "direct" {
		entry["dependencies"] = map[string]string{"transitive": "3.0.0"}
	}
	metadata := map[string]any{"name": name, "dist-tags": map[string]string{"latest": version}, "versions": map[string]any{version: entry}}
	response.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(response).Encode(metadata)
}

func setupPNPMUpdate(t *testing.T, workspace bool) *pnpmUpdateTest {
	t.Helper()
	fixture := newPNPMUpdateProject(t, workspace)
	setupPNPMUpdateProcess(t, fixture)
	originalExit := processExit
	processExit = func(code int) { t.Fatalf("pnpm update exited %d before installing the scanned candidate", code) }
	t.Cleanup(func() { processExit = originalExit })
	t.Cleanup(withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		assertPNPMOriginals(t, fixture)
		fixture.queries = append(fixture.queries, queries...)
		return make([][]security.Vulnerability, len(queries)), nil
	}))
	t.Cleanup(withPNPMInstall(func(name string, args []string) int {
		if name != "pnpm" {
			t.Fatalf("unexpected manager: %s", name)
		}
		fixture.executed = slices.Clone(args)
		return 0
	}))
	return fixture
}

func assertPNPMStagedPatch(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	update, err := newPNPMUpdate([]string{"update"})
	if err != nil {
		t.Fatal(err)
	}
	if err := update.snapshot(); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	if err := writePNPMProject(stage, update.files); err != nil {
		t.Fatal(err)
	}
	assertPNPMFile(t, stage, "patches/direct.patch", pnpmDependencyPatch)
}

func removePNPMRootManifest(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	if err := os.Remove(filepath.Join(fixture.dir, "package.json")); err != nil {
		t.Fatal(err)
	}
	delete(fixture.original, "package.json")
}

func setupPNPMDependencyPatch(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	configuration := fixture.original["pnpm-workspace.yaml"] + "patchedDependencies:\n  direct@2.0.0: patches/direct.patch\n"
	fixture.original["pnpm-workspace.yaml"] = configuration
	fixture.original["patches/direct.patch"] = pnpmDependencyPatch
	writePNPMTestFile(t, fixture.dir, "pnpm-workspace.yaml", configuration)
	writePNPMTestFile(t, fixture.dir, "patches/direct.patch", pnpmDependencyPatch)
	path := filepath.Join(fixture.dir, "patches/direct.patch")
	patches := map[string]string{"direct@2.0.0": path}
	encoded, err := json.Marshal(patches)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRE_TEST_PNPM_PATCHES", string(encoded))
}

func newPNPMUpdateProject(t *testing.T, workspace bool) *pnpmUpdateTest {
	t.Helper()
	files := map[string]string{"package.json": pnpmOriginalManifest, "pnpm-lock.yaml": "original lock\n"}
	if workspace {
		files["package.json"] = `{"name":"root","private":true}`
		files["packages/app/package.json"] = pnpmOriginalManifest
		files["pnpm-workspace.yaml"] = "packages:\n  - packages/*\ncatalog:\n  direct: ^1.0.0\n"
	}
	fixture := &pnpmUpdateTest{dir: t.TempDir(), log: filepath.Join(t.TempDir(), "commands"), original: files}
	for name, content := range files {
		writePNPMTestFile(t, fixture.dir, name, content)
	}
	t.Cleanup(withWorkingDir(t, fixture.dir))
	return fixture
}

func setupPNPMUpdateProcess(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pnpm")
	writeShellFixture(t, path, "#!/bin/sh\nexec \"$PRE_TEST_PNPM_EXE\" -test.run=^TestPNPMUpdateFixtureProcess$ -- \"$@\"\n")
	t.Setenv("PRE_TEST_PNPM_EXE", executable)
	t.Setenv("PRE_TEST_PNPM_ROOT", fixture.dir)
	t.Setenv("PRE_TEST_PNPM_LOG", fixture.log)
	t.Setenv("PRE_EXEC_MANAGER", "pnpm")
	t.Setenv("PRE_EXEC_PATH", path)
	t.Setenv(envDisable, "0")
	t.Setenv(envMaxPackages, "")
	t.Setenv("PRE_OBS", "0")
	t.Cleanup(withLoadCache(emptyCache))
	t.Cleanup(withUpdateCache(noopUpdate))
	t.Cleanup(withStdinInput("y\n"))
}

func assertPNPMCandidateScan(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	want := []security.Query{{Ecosystem: "npm", Name: "direct", Version: "2.0.0"}, {Ecosystem: "npm", Name: "transitive", Version: "3.0.0"}}
	if !slices.Equal(fixture.queries, want) {
		t.Fatalf("candidate graph not scanned: got %v, want %v", fixture.queries, want)
	}
}

func assertPNPMFrozenInstall(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	for _, arg := range []string{"install", "--frozen-lockfile"} {
		if !slices.Contains(fixture.executed, arg) {
			t.Fatalf("expected frozen install, got %v", fixture.executed)
		}
	}
	for _, arg := range []string{"update", "--latest", "--no-frozen-lockfile"} {
		if slices.Contains(fixture.executed, arg) {
			t.Fatalf("installation can resolve again: %v", fixture.executed)
		}
	}
}

func assertPNPMOriginals(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	for name, content := range fixture.original {
		assertPNPMFile(t, fixture.dir, name, content)
	}
	if fixture.executed != nil {
		t.Fatalf("unexpected install: %v", fixture.executed)
	}
}

func assertPNPMFile(t *testing.T, dir, name, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("%s changed: got %q, want %q", name, data, want)
	}
}

func assertPNPMResolved(t *testing.T, fixture *pnpmUpdateTest) {
	t.Helper()
	if !pnpmFixtureRan(t, fixture, "update") {
		t.Fatal("resolver did not run")
	}
}

func pnpmFixtureRan(t *testing.T, fixture *pnpmUpdateTest, command string) bool {
	t.Helper()
	file, err := os.Open(fixture.log)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	return pnpmFixtureContainsCommand(t, json.NewDecoder(file), command)
}

func pnpmFixtureContainsCommand(t *testing.T, decoder *json.Decoder, command string) bool {
	t.Helper()
	for {
		var args []string
		err := decoder.Decode(&args)
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(args, command) {
			return true
		}
	}
}

func recordPNPMFixtureCommand(t *testing.T, args []string) {
	t.Helper()
	log, err := os.OpenFile(os.Getenv("PRE_TEST_PNPM_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if err := json.NewEncoder(log).Encode(args); err != nil {
		t.Fatal(err)
	}
}

func pnpmFixtureCommand(t *testing.T, dir string, args []string) {
	pnpmFixtureGraphWarning(args)
	switch {
	case slices.Contains(args, "config"):
		pnpmFixtureConfig(args)
	case slices.Contains(args, "--version"):
		fmt.Print("12.3.4")
	case slices.Contains(args, "update"):
		pnpmFixtureResolve(t, dir, args)
	case slices.Contains(args, "-1"):
		pnpmFixtureProjectList(t, dir)
	default:
		pnpmFixtureList(t, dir)
	}
}

func pnpmFixtureGraphWarning(args []string) {
	warnOnList := os.Getenv("PRE_TEST_PNPM_MODE") == "graph-warning" && slices.Contains(args, "list")
	if !warnOnList {
		return
	}
	output := os.Stdout
	if slices.Contains(args, "--use-stderr") {
		output = os.Stderr
	}
	fmt.Fprintln(output, "WARN pnpm project warning")
}

func pnpmFixtureConfig(args []string) {
	patches := os.Getenv("PRE_TEST_PNPM_PATCHES")
	configured := patches != "" && slices.Contains(args, "patchedDependencies")
	if configured {
		fmt.Print(patches)
		return
	}
	fmt.Print("null")
}

func pnpmFixtureProjectList(t *testing.T, dir string) {
	t.Helper()
	projects := []map[string]string{{"path": dir}}
	if _, err := os.Stat(filepath.Join(dir, "packages/app/package.json")); err == nil {
		projects = append(projects, map[string]string{"path": filepath.Join(dir, "packages/app")})
	}
	if err := json.NewEncoder(os.Stdout).Encode(projects); err != nil {
		t.Fatal(err)
	}
}

func pnpmFixtureResolve(t *testing.T, dir string, args []string) {
	for _, required := range []string{"--lockfile-only", "--ignore-scripts"} {
		if !slices.Contains(args, required) {
			t.Fatalf("unsafe resolution args: %v", args)
		}
	}
	root := dir
	if _, err := os.Stat(filepath.Join(dir, "../../pnpm-workspace.yaml")); err == nil {
		root = filepath.Clean(filepath.Join(dir, "../.."))
	}
	pnpmFixtureCandidate(t, root)
	if os.Getenv("PRE_TEST_PNPM_MODE") == "resolve-error" {
		os.Exit(1)
	}
}

func pnpmFixtureCandidate(t *testing.T, root string) {
	t.Helper()
	manifest := "package.json"
	if _, err := os.Stat(filepath.Join(root, "packages/app/package.json")); err == nil {
		manifest = "packages/app/package.json"
		pnpmFixtureUpdateWorkspace(t, root)
	}
	writePNPMTestFile(t, root, manifest, pnpmCandidateManifest)
	writePNPMTestFile(t, root, "pnpm-lock.yaml", pnpmCandidateLock)
	mode := os.Getenv("PRE_TEST_PNPM_MODE")
	if mode == "empty-graph" {
		writePNPMTestFile(t, root, "pnpm-lock.yaml", "lockfileVersion: '9.0'\npackages: {}\n")
	}
	if mode == "manager-update" {
		updated := strings.TrimSuffix(pnpmCandidateManifest, "}") + `,"packageManager":"pnpm@99.0.0"}`
		writePNPMTestFile(t, root, manifest, updated)
	}
}

func pnpmFixtureUpdateWorkspace(t *testing.T, root string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "pnpm-workspace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.ReplaceAll(string(data), "direct: ^1.0.0", "direct: ^2.0.0")
	writePNPMTestFile(t, root, "pnpm-workspace.yaml", updated)
}

func pnpmFixtureList(t *testing.T, dir string) {
	mode := os.Getenv("PRE_TEST_PNPM_MODE")
	if mode == "list-error" {
		os.Exit(1)
	}
	if mode == "bad-json" {
		fmt.Print("not json")
		return
	}
	if mode == "empty-graph" {
		fmt.Printf("[{\"path\":%q}]", dir)
		return
	}
	pnpmFixtureGraph(t, dir, mode)
}

func pnpmFixtureGraph(t *testing.T, dir, mode string) {
	t.Helper()
	transitive := map[string]any{"from": "transitive", "version": "3.0.0", "resolved": "https://registry.npmjs.org/transitive/-/transitive-3.0.0.tgz"}
	direct := map[string]any{"from": "direct", "version": "2.0.0", "resolved": "https://registry.npmjs.org/direct/-/direct-2.0.0.tgz"}
	if mode != "missing-transitive" {
		direct["dependencies"] = map[string]any{"transitive": transitive}
	}
	if mode == "private-source" {
		direct["resolved"] = "https://example.com/direct.tgz"
	}
	if mode == "wrong-artifact" {
		direct["resolved"] = "https://registry.npmjs.org/another-package/-/another-package-9.0.0.tgz"
	}
	projects := pnpmFixtureProjects(dir, direct)
	if err := json.NewEncoder(os.Stdout).Encode(projects); err != nil {
		t.Fatal(err)
	}
}

func pnpmFixtureProjects(dir string, direct map[string]any) []any {
	projects := []any{map[string]any{"path": dir, "dependencies": map[string]any{"direct": direct}}}
	if _, err := os.Stat(filepath.Join(dir, "packages/app/package.json")); err == nil {
		projects[0] = map[string]any{"path": dir}
		project := map[string]any{"path": filepath.Join(dir, "packages/app"), "dependencies": map[string]any{"direct": direct}}
		projects = append(projects, project)
	}
	return projects
}

func writePNPMTestFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func withPNPMInstall(fn func(string, []string) int) func() {
	original := pnpmInstallFn
	pnpmInstallFn = fn
	return func() { pnpmInstallFn = original }
}
