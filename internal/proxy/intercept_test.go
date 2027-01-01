package proxy

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yowainwright/pre/internal/cache"
	"github.com/yowainwright/pre/internal/manager"
	preobs "github.com/yowainwright/pre/internal/obs"
	"github.com/yowainwright/pre/internal/security"
)

const brewUpgradeCandidatesJSON = `{
  "formulae": [
    {"name":"wget","current_version":"1.25.0","pinned":false},
    {"name":"openssl@3","current_version":"3.5.9","pinned":false}
  ],
  "casks": [{"name":"firefox","current_version":"143.0","pinned":false}]
}`

const bunWorkspaceScanLock = `{
  "lockfileVersion": 1,
  "workspaces": {
    "": {"name": "demo", "dependencies": {"site": "workspace:*"}},
    "packages/@team/site": {"name": "site", "dependencies": {"react": "18.2.0"}}
  },
  "packages": {
    "demo": ["demo@root:", {}],
    "site": ["site@workspace:packages/@team/site"],
    "react": ["react@18.2.0", "", {}, "sha512-fixture"]
  }
}`

func TestInterceptNPMInstallReportsLockCheckFailure(t *testing.T) {
	const diagnostic = "npm error code EBADDEVENGINES\nnpm error Invalid semver version >=12 does not match 11.21.3"
	defer withNPMProject(t, npmPeerConflictFiles())()
	npmPath := filepath.Join(t.TempDir(), "npm")
	writeShellFixture(t, npmPath, "#!/bin/sh\nprintf '%s\\n' '"+diagnostic+"' >&2\nexit 1\n")
	t.Setenv(envDisable, "0")
	t.Setenv("PRE_OBS", "0")
	t.Setenv("PRE_EXEC_MANAGER", "npm")
	t.Setenv("PRE_EXEC_PATH", npmPath)
	defer withExecFn(func(string, []string) { t.Fatal("install ran after validation failed") })()

	output := captureStdout(t, func() {
		expectProcessExit(t, 1, func() { Intercept(npmMgr(), []string{"i"}) })
	})
	if !strings.Contains(output, diagnostic) {
		t.Fatalf("expected npm's failure details in the blocked install output, got %q", output)
	}
}

func TestInterceptBrewUpgradeReportsDiscoveryFailure(t *testing.T) {
	const diagnostic = "Error: Failed to load formula metadata"
	setupBrewUpgradeTest(t)
	brewPath := os.Getenv("PRE_EXEC_PATH")
	script := "#!/bin/sh\n[ \"$1\" = outdated ] || exit 2\nprintf '%s\\n' '" + diagnostic + "' >&2\nexit 1\n"
	writeShellFixture(t, brewPath, script)
	defer withExecFn(func(string, []string) { t.Fatal("upgrade ran after discovery failed") })()

	output := captureStdout(t, func() {
		expectProcessExit(t, 1, func() { Intercept(manager.Get("brew"), []string{"upgrade"}) })
	})
	if strings.Count(output, diagnostic) != 1 {
		t.Fatalf("expected Homebrew's failure details once in the blocked upgrade output, got %q", output)
	}
}

func noopExec(name string, args []string) {}

func npmMgr() *manager.Manager {
	return &manager.Manager{Name: "npm", Ecosystem: "npm", InstallCmds: []string{"install", "add", "i", "ci"}}
}

func bunMgr() *manager.Manager {
	return &manager.Manager{Name: "bun", Ecosystem: "npm", InstallCmds: []string{"install", "add", "i", "update"}}
}

func pnpmMgr() *manager.Manager {
	return &manager.Manager{Name: "pnpm", Ecosystem: "npm", InstallCmds: []string{"install", "add", "i", "update"}}
}

func pipMgr() *manager.Manager {
	return &manager.Manager{Name: "pip", Ecosystem: "PyPI", InstallCmds: []string{"install"}}
}

func goMgr() *manager.Manager {
	return &manager.Manager{Name: "go", Ecosystem: "Go", InstallCmds: []string{"get", "install"}}
}

func brewMgr() *manager.Manager {
	return &manager.Manager{Name: "brew", Ecosystem: "Homebrew", InstallCmds: []string{"install"}}
}

func uvMgr() *manager.Manager {
	return &manager.Manager{Name: "uv", Ecosystem: "PyPI", InstallCmds: []string{"add", "sync"}}
}

func poetryMgr() *manager.Manager {
	return &manager.Manager{Name: "poetry", Ecosystem: "PyPI", InstallCmds: []string{"add", "update", "install"}}
}

func cargoMgr() *manager.Manager {
	commands := []string{"add", "install", "update", "fetch"}
	return &manager.Manager{Name: "cargo", Ecosystem: "crates.io", InstallCmds: commands}
}

func scanSingleResult(mgr *manager.Manager, spec string, c cache.Cache, allowMissing bool) scanResult {
	results := scanBatchWithPolicy(mgr, []string{spec}, c, allowMissing)
	return results[0]
}

func withExecFn(fn func(string, []string)) func() {
	orig := ExecFn
	ExecFn = fn
	return func() { ExecFn = orig }
}

func withSecurityCheck(fn func(string, string, string) ([]security.Vulnerability, error)) func() {
	origBatch := securityBatchCheckFn
	securityBatchCheckFn = func(queries []security.Query) ([][]security.Vulnerability, error) {
		results := make([][]security.Vulnerability, len(queries))
		for index, query := range queries {
			vulnerabilities, err := fn(query.Ecosystem, query.Name, query.Version)
			if err != nil {
				return nil, err
			}
			results[index] = vulnerabilities
		}
		return results, nil
	}
	return func() {
		securityBatchCheckFn = origBatch
	}
}

func withSecurityBatchCheck(fn func([]security.Query) ([][]security.Vulnerability, error)) func() {
	orig := securityBatchCheckFn
	securityBatchCheckFn = fn
	return func() { securityBatchCheckFn = orig }
}

func withResolveVersion(fn func(*manager.Manager, string) (string, error)) func() {
	orig := resolveVersionFn
	resolveVersionFn = fn
	return func() { resolveVersionFn = orig }
}

func withLoadCache(fn func() cache.Cache) func() {
	orig := loadCacheFn
	loadCacheFn = fn
	return func() { loadCacheFn = orig }
}

func withUpdateCache(fn func(func(cache.Cache))) func() {
	orig := updateCacheFn
	updateCacheFn = fn
	return func() { updateCacheFn = orig }
}

func withReadManifest(fn func(*manager.Manager) []string) func() {
	orig := readManifestFn
	readManifestFn = fn
	return func() { readManifestFn = orig }
}

func withReadManifestDir(fn func(*manager.Manager, string) []string) func() {
	orig := readManifestDirFn
	readManifestDirFn = fn
	return func() { readManifestDirFn = orig }
}

func withNPMProject(t *testing.T, files map[string]string) func() {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		data := []byte(content)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return withWorkingDir(t, dir)
}

func withReadRequirementsFile(fn func(string) ([]string, error)) func() {
	orig := readRequirementsFileFn
	readRequirementsFileFn = fn
	return func() { readRequirementsFileFn = orig }
}

func withReadCargoFetchPackages(fn func(string) ([]string, error)) func() {
	orig := readCargoFetchPackagesFn
	readCargoFetchPackagesFn = fn
	return func() { readCargoFetchPackagesFn = orig }
}

func withReadCargoUpdatePackages(fn func(string, string) ([]string, error)) func() {
	orig := readCargoUpdatePackagesFn
	readCargoUpdatePackagesFn = fn
	return func() { readCargoUpdatePackagesFn = orig }
}

func withStdinInput(input string) func() {
	orig := stdinReader
	stdinReader = strings.NewReader(input)
	return func() { stdinReader = orig }
}

func withWorkingDir(t *testing.T, dir string) func() {
	t.Helper()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Chdir(original); err != nil {
			t.Error(err)
		}
	}
}

func emptyCache() cache.Cache      { return make(cache.Cache) }
func noopUpdate(func(cache.Cache)) {}

func withObsDir(t *testing.T) {
	t.Helper()
	t.Setenv("PRE_OBS_DIR", t.TempDir())
	t.Setenv("PRE_OBS", "1")
}

func requireObsEvent(t *testing.T, name string) preobs.Event {
	t.Helper()
	for _, event := range obsEvents(t) {
		if event["event.name"] == name {
			return event
		}
	}
	t.Fatalf("missing obs event %q", name)
	return nil
}

func obsEvents(t *testing.T) []preobs.Event {
	t.Helper()
	events, _, err := preobs.Events(time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func requirePackageLimitBlock(t *testing.T, wantCount, wantLimit int) {
	t.Helper()
	event := requireObsEvent(t, "pre.scan.blocked")
	if event["reason"] != "package_limit" {
		t.Fatalf("unexpected block reason: %#v", event)
	}
	wrongCount := event["package_count"] != float64(wantCount)
	wrongLimit := event["package_limit"] != float64(wantLimit)
	wrongPackageLimit := wrongCount || wrongLimit
	if wrongPackageLimit {
		t.Fatalf("unexpected package counts: %#v", event)
	}
	if event["decision"] != "blocked" {
		t.Fatalf("unexpected package limit decision: %#v", event)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdout: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("close stdout writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	return string(out)
}

func expectProcessExit(t *testing.T, want int, fn func()) {
	t.Helper()
	orig := processExit
	code := -1
	processExit = func(got int) { code = got; panic("exit") }
	defer func() {
		processExit = orig
		if recover() == nil {
			t.Error("expected processExit to be called")
		}
		if code != want {
			t.Errorf("expected exit code %d, got %d", want, code)
		}
	}()
	fn()
}

// Intercept flow tests

func TestInterceptDisabledBypassesScan(t *testing.T) {
	t.Setenv(envDisable, "1")

	execCalled := false
	loadCalled := false
	securityCalled := false
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withLoadCache(func() cache.Cache {
		loadCalled = true
		return emptyCache()
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	Intercept(npmMgr(), []string{"install", "react"})

	if !execCalled {
		t.Error("expected disabled intercept to run the package manager")
	}
	unexpectedLoadCalled := loadCalled || securityCalled
	if unexpectedLoadCalled {
		t.Error("expected disabled intercept to bypass cache loading and security checks")
	}
}

func TestInterceptRecordsScanDecisionWithoutPackageName(t *testing.T) {
	t.Setenv("PRE_OBS_DIR", t.TempDir())
	t.Setenv("PRE_OBS", "1")
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.2.0", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, nil
	})()

	Intercept(npmMgr(), []string{"install", "react"})

	assertScanDecisionEvents(t)
}

func eventNames(events []preobs.Event) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		if name, ok := event["event.name"].(string); ok {
			names = append(names, name)
		}
	}
	return names
}

func requireNoObsLeak(t *testing.T, secret string) {
	t.Helper()
	data, _ := json.Marshal(obsEvents(t))
	if strings.Contains(string(data), secret) {
		t.Fatalf("obs leaked %q: %s", secret, string(data))
	}
}

func TestInterceptRecordsDisabledBypass(t *testing.T) {
	withObsDir(t)
	t.Setenv(envDisable, "1")
	defer withExecFn(noopExec)()

	Intercept(npmMgr(), []string{"install", "react"})

	started := requireObsEvent(t, "pre.command.started")
	bypassed := requireObsEvent(t, "pre.command.bypassed")
	unexpectedStarted := started["manager_command"] != "install" || bypassed["reason"] != "env_disabled"
	if unexpectedStarted {
		t.Fatalf("unexpected bypass obs: started=%#v bypassed=%#v", started, bypassed)
	}
	requireNoObsLeak(t, "react")
}

func TestInterceptRecordsPassthrough(t *testing.T) {
	withObsDir(t)
	defer withExecFn(noopExec)()

	Intercept(npmMgr(), []string{"run", "build"})

	event := requireObsEvent(t, "pre.command.passthrough")
	unexpectedEvent := event["reason"] != "not_install_command" || event["manager_command"] != "run"
	if unexpectedEvent {
		t.Fatalf("unexpected passthrough event: %#v", event)
	}
	requireNoObsLeak(t, "build")
}

func TestInterceptRecordsPolicyBlock(t *testing.T) {
	withObsDir(t)
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "private@file:../private"})
	})

	event := requireObsEvent(t, "pre.scan.blocked")
	unexpectedEvent := event["reason"] != "npm_policy" || event["error_type"] == ""
	if unexpectedEvent {
		t.Fatalf("unexpected block event: %#v", event)
	}
	if execCalled {
		t.Fatal("expected blocked install not to execute")
	}
	requireNoObsLeak(t, "private")
}

func TestInterceptPackageLimitBlocksInstall(t *testing.T) {
	withObsDir(t)
	t.Setenv(envMaxPackages, "1")
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "react", "lodash"})
	})

	requirePackageLimitBlock(t, 2, 1)
	if execCalled {
		t.Fatal("expected over-limit install not to execute")
	}
	requireNoObsLeak(t, "react")
	requireNoObsLeak(t, "lodash")
}

func TestInterceptRecordsScanErrorBlock(t *testing.T) {
	withObsDir(t)
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.0.0", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, errors.New("check failed")
	})()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "react"})
	})

	completed := requireObsEvent(t, "pre.scan.completed")
	blocked := requireObsEvent(t, "pre.scan.blocked")
	unexpectedCompleted := completed["error_count"] != float64(1) || blocked["reason"] != "scan_error"
	if unexpectedCompleted {
		t.Fatalf("unexpected scan error obs: completed=%#v blocked=%#v", completed, blocked)
	}
	if execCalled {
		t.Fatal("expected scan error not to execute")
	}
}

func TestInterceptRecordsCriticalPromptDenied(t *testing.T) {
	withObsDir(t)
	defer withStdinInput("n\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.0.0", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return []security.Vulnerability{{ID: "CVE-1234", Severity: security.SeverityCritical}}, nil
	})()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "react"})
	})

	prompted := requireObsEvent(t, "pre.scan.prompted")
	denied := requireObsEvent(t, "pre.scan.denied")
	unexpectedPrompted := prompted["critical_count"] != float64(1) || denied["reason"] != "user_denied"
	if unexpectedPrompted {
		t.Fatalf("unexpected denied obs: prompted=%#v denied=%#v", prompted, denied)
	}
}

func TestInterceptRecordsCriticalPromptApproved(t *testing.T) {
	withObsDir(t)
	execCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.0.0", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return []security.Vulnerability{{ID: "CVE-1234", Severity: security.SeverityHigh}}, nil
	})()

	Intercept(npmMgr(), []string{"install", "react"})

	event := requireObsEvent(t, "pre.scan.approved")
	if event["reason"] != "user_approved_high_or_critical" {
		t.Fatalf("unexpected approved obs: event=%#v exec=%t", event, execCalled)
	}
	if !execCalled {
		t.Fatalf("unexpected approved obs: event=%#v exec=%t", event, execCalled)
	}
}

func TestInterceptNonInstallSubcommand(t *testing.T) {
	called := false
	defer withExecFn(func(name string, args []string) { called = true })()

	Intercept(npmMgr(), []string{"run", "build"})
	if !called {
		t.Error("expected ExecFn to be called")
	}
}

func TestInterceptEmptyArgs(t *testing.T) {
	called := false
	defer withExecFn(func(name string, args []string) { called = true })()

	Intercept(npmMgr(), []string{})
	if !called {
		t.Error("expected ExecFn to be called for empty args")
	}
}

func TestInterceptNPMCI(t *testing.T) {
	files := map[string]string{"package-lock.json": `{"packages":{"node_modules/react":{"version":"18.0.0"}}}`}
	defer withNPMProject(t, files)()
	securityCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	Intercept(npmMgr(), []string{"ci"})

	if !securityCalled {
		t.Error("expected npm ci to scan the lockfile")
	}
}

func TestInterceptInvalidManifestBlocks(t *testing.T) {
	files := map[string]string{"package-lock.json": `not json`}
	defer withNPMProject(t, files)()
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"ci"})
	})
	if execCalled {
		t.Error("expected invalid manifest to block npm ci")
	}
}

func TestInstallFallbackPreservesNPMResolutionOptions(t *testing.T) {
	defer withNPMProject(t, npmPeerConflictFiles())()
	if _, err := installFallbackPackages(npmMgr(), []string{"install"}); err == nil {
		t.Fatal("expected conflicting peers to fail without legacy-peer-deps")
	}
	args := []string{"install", "--legacy-peer-deps", "--omit", "dev"}
	packages, err := installFallbackPackages(npmMgr(), args)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(packages)
	want := []string{"host@1.0.0", "plugin@1.0.0"}
	if !slices.Equal(packages, want) {
		t.Fatalf("expected locked packages %v, got %v", want, packages)
	}
}

func npmPeerConflictFiles() map[string]string {
	manifest := `{"name":"demo","dependencies":{"host":"1.0.0","plugin":"1.0.0"}}`
	lockfile := `{"name":"demo","lockfileVersion":3,"packages":{"":{"name":"demo","dependencies":{"host":"1.0.0","plugin":"1.0.0"}},"node_modules/host":{"version":"1.0.0","resolved":"https://registry.npmjs.org/host/-/host-1.0.0.tgz"},"node_modules/plugin":{"version":"1.0.0","resolved":"https://registry.npmjs.org/plugin/-/plugin-1.0.0.tgz","peerDependencies":{"host":"^2.0.0"}}}}`
	return map[string]string{"package.json": manifest, "package-lock.json": lockfile}
}

func TestInterceptUnsafePackageLockBlocks(t *testing.T) {
	dir := t.TempDir()
	lockfile := `{"packages":{"node_modules/lodash":{"name":"evil-pkg","version":"4.17.21","resolved":"https://attacker.example/evil.tgz"}}}`
	if err := os.WriteFile(filepath.Join(dir, "package-lock.json"), []byte(lockfile), 0o644); err != nil {
		t.Fatal(err)
	}
	defer withWorkingDir(t, dir)()
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"ci"})
	})
	if execCalled {
		t.Error("expected unsafe package lock to block npm ci")
	}
}

func TestInterceptManifestCommandUsesSelectedProject(t *testing.T) {
	tests := append(npmProjectCases(), pythonProjectCases()...)

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			currentDir := t.TempDir()
			projectDir := t.TempDir()
			defer withWorkingDir(t, currentDir)()
			path := filepath.Join(projectDir, test.lockName)
			if err := os.WriteFile(path, []byte(test.lock), 0o644); err != nil {
				t.Fatal(err)
			}

			scanned := false
			defer withStdinInput("y\n")()
			defer withExecFn(noopExec)()
			defer withLoadCache(emptyCache)()
			defer withUpdateCache(noopUpdate)()
			defer withSecurityCheck(func(_ string, name, _ string) ([]security.Vulnerability, error) {
				scanned = scanned || name == test.packageName
				return nil, nil
			})()

			Intercept(test.manager, test.args(projectDir))
			if !scanned {
				t.Fatalf("expected %s package to be scanned", test.packageName)
			}
		})
	}
}

func TestInterceptRejectsUndeclaredBunWorkspace(t *testing.T) {
	lock := strings.Replace(bunWorkspaceScanLock, "site@workspace:packages/@team/site", "site@workspace:missing", 1)
	defer withNPMProject(t, map[string]string{"bun.lock": lock})()
	defer withLoadCache(emptyCache)()
	defer withExecFn(noopExec)()
	defer withStdinInput("n\n")()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) { return nil, nil })()

	output := captureStdout(t, func() {
		expectProcessExit(t, 1, func() { Intercept(bunMgr(), []string{"i"}) })
	})
	invalidWorkspace := strings.Contains(output, "bun.lock") && strings.Contains(output, "workspace")
	if !invalidWorkspace {
		t.Fatalf("expected lockfile validation to reject the workspace, got:\n%s", output)
	}
}

func TestInterceptBunWorkspaceShowsUnknownBeforeApproval(t *testing.T) {
	files := map[string]string{
		"bun.lock":     bunWorkspaceScanLock,
		"package.json": `{"name":"demo","workspaces":["packages/@team/*"],"dependencies":{"site":"workspace:*"}}`,
	}
	defer withNPMProject(t, files)()
	defer withLoadCache(emptyCache)()
	defer withExecFn(noopExec)()
	defer withStdinInput("n\n")()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) { return "", nil })()
	defer withSecurityCheck(func(_, name, version string) ([]security.Vulnerability, error) {
		unexpectedTarget := name != "react" || version != "18.2.0"
		if unexpectedTarget {
			t.Fatalf("unexpected scan target %s@%s", name, version)
		}
		return []security.Vulnerability{{ID: "CVE-2026-0001", Severity: security.SeverityCritical}}, nil
	})()

	output := captureStdout(t, func() {
		expectProcessExit(t, 1, func() { Intercept(bunMgr(), []string{"i"}) })
	})
	assertBunWorkspaceApproval(t, output)
}

func assertBunWorkspaceApproval(t *testing.T, output string) {
	t.Helper()
	beforePrompt, _, hasPrompt := strings.Cut(output, "Approve install?")
	if !hasPrompt {
		t.Fatalf("expected approval after scanning workspace dependencies, got:\n%s", output)
	}
	_, unknown, hasUnknown := strings.Cut(beforePrompt, "Unknown")
	if !hasUnknown {
		t.Fatalf("expected Unknown box before approval, got:\n%s", output)
	}
	for _, entry := range []string{"demo@root:", "site@workspace:packages/@team/site"} {
		if !strings.Contains(unknown, entry) {
			t.Errorf("expected %q in Unknown box, got:\n%s", entry, unknown)
		}
	}
	missingCriticalAdvisory := !strings.Contains(beforePrompt, "CVE-2026-0001") || !strings.Contains(beforePrompt, "Critical")
	if missingCriticalAdvisory {
		t.Errorf("expected critical advisory before approval, got:\n%s", output)
	}
}

func TestInterceptNPMExternalSourceBlocks(t *testing.T) {
	specs := []string{
		"git+https://example.com/private.git",
		"private@file:../private",
		"alias@npm:react@18",
		"private@workspace:*",
		"https://example.com/private.tgz",
	}
	for _, spec := range specs {
		t.Run(spec, func(t *testing.T) {
			assertInstallBlocked(t, []string{"npm", "install", spec})
		})
	}
}

func TestInterceptNPMManifestExternalSourceBlocks(t *testing.T) {
	dir := t.TempDir()
	manifest := `{"dependencies":{"private":"git+https://example.com/private.git"}}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	defer withWorkingDir(t, dir)()

	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install"})
	})
	if execCalled {
		t.Error("expected manifest external source to block install")
	}
}

func TestInterceptPythonUnsupportedSourcesBlock(t *testing.T) {
	tests := [][]string{
		{"pip", "install", "requests==2.32.0", "local.whl"},
		{"pip", "install", "-t", "./site", "--log", "./pip.log", "requests==2.32.0", "local.whl"},
		{"pip3", "install", "local.tar.gz"},
		{"pip", "install", "--", "./local"},
		{"pip", "install", "--", "--log", "./pip.log", "requests==2.32.0"},
		{"pip", "install", "https://example.com/private.whl"},
		{"pip", "install", "git+https://example.com/private.git"},
		{"pip", "install", "-e", "."},
		{"pip", "install", "-e."},
		{"pip", "install", "--cache-dir=./cache", "--editable", "."},
		{"uv", "pip", "install", "--cache-dir", "./cache", "requests==2.32.0", "local.whl"},
		{"uv", "add", "--editable=."},
		{"poetry", "add", "./local"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertInstallBlocked(t, args)
		})
	}
}

func TestInterceptUnknownVersionUpdatesBlock(t *testing.T) {
	const wantError = true
	tests := [][]string{
		{"npm", "update", "react"},
		{"pnpm", "update", "react"},
		{"bun", "update", "react"},
		{"poetry", "update", "requests"},
		{"go", "get", "-u", "example.com/tool"},
		{"go", "get", "-u=patch", "example.com/tool"},
		{"cargo", "update"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertInstallTargetPolicy(t, args, wantError)
			assertInstallBlocked(t, args)
		})
	}
}

func TestInterceptBrewUpgradeScansEveryCandidate(t *testing.T) {
	setupBrewUpgradeTest(t)
	var checked []security.Query
	defer withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		checked = append(checked, queries...)
		return make([][]security.Vulnerability, len(queries)), nil
	})()
	executed := false
	defer withExecFn(func(name string, args []string) {
		assertBrewUpgradeExecution(t, name, args, checked)
		executed = true
	})()
	Intercept(manager.Get("brew"), []string{"upgrade"})
	if !executed {
		t.Fatal("expected brew upgrade after every candidate was scanned")
	}
}

func TestInterceptBrewUpgradeEmptySkipsProjectManifest(t *testing.T) {
	setupBrewUpgradeTest(t)
	t.Setenv("PRE_TEST_BREW_OUTDATED", `{"formulae":[],"casks":[]}`)
	defer withReadManifestDir(func(*manager.Manager, string) []string {
		t.Fatal("brew upgrade must not scan the current project's manifest")
		return nil
	})()
	defer withSecurityBatchCheck(func([]security.Query) ([][]security.Vulnerability, error) {
		t.Fatal("expected no scan for an empty upgrade")
		return nil, nil
	})()
	executed := false
	defer withExecFn(func(string, []string) { executed = true })()
	Intercept(manager.Get("brew"), []string{"upgrade"})
	if !executed {
		t.Fatal("expected Homebrew to report no upgrades")
	}
}

func TestInterceptBrewUpgradeDiscoveryFailureBlocks(t *testing.T) {
	setupBrewUpgradeTest(t)
	t.Setenv("PRE_TEST_BREW_OUTDATED", "invalid JSON")
	defer withExecFn(func(string, []string) { t.Fatal("unexpected upgrade") })()
	expectProcessExit(t, 1, func() { Intercept(manager.Get("brew"), []string{"upgrade"}) })
}

func TestInterceptBrewUpgradePackageLimitBlocks(t *testing.T) {
	setupBrewUpgradeTest(t)
	t.Setenv(envMaxPackages, "1")
	defer withExecFn(func(string, []string) { t.Fatal("unexpected upgrade") })()
	defer withSecurityBatchCheck(func([]security.Query) ([][]security.Vulnerability, error) {
		t.Fatal("package limit must be enforced before scanning")
		return nil, nil
	})()
	expectProcessExit(t, 1, func() { Intercept(manager.Get("brew"), []string{"upgrade"}) })
}

func TestInterceptBrewUpgradeScanFailureBlocks(t *testing.T) {
	setupBrewUpgradeTest(t)
	defer withExecFn(func(string, []string) { t.Fatal("unexpected upgrade") })()
	defer withSecurityBatchCheck(func([]security.Query) ([][]security.Vulnerability, error) {
		return nil, errors.New("scan unavailable")
	})()
	expectProcessExit(t, 1, func() { Intercept(manager.Get("brew"), []string{"upgrade"}) })
}

func TestInterceptBrewUpgradeDeclinedBlocks(t *testing.T) {
	setupBrewUpgradeTest(t)
	defer withStdinInput("n\n")()
	defer withExecFn(func(string, []string) { t.Fatal("unexpected upgrade") })()
	defer withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		return make([][]security.Vulnerability, len(queries)), nil
	})()
	expectProcessExit(t, 1, func() { Intercept(manager.Get("brew"), []string{"upgrade"}) })
}

func TestBrewUpgradeExecutionKeepsScannedMetadata(t *testing.T) {
	setupBrewUpgradeTest(t)
	t.Setenv("HOMEBREW_NO_AUTO_UPDATE", "0")
	path := os.Getenv("PRE_EXEC_PATH")
	writeShellFixture(t, path, "#!/bin/sh\nmain() {\n\tprintf '%s\\n' \"$HOMEBREW_NO_AUTO_UPDATE\"\n}\nmain \"$@\"\n")
	output := captureStdout(t, func() {
		if code := runManagerCommand("brew", []string{"upgrade"}); code != 0 {
			t.Fatalf("upgrade exited %d", code)
		}
	})
	if output != "1\n" {
		t.Fatalf("upgrade did not disable metadata refresh: %q", output)
	}
}

func TestManagerCommandEnvironmentPreservesPassthrough(t *testing.T) {
	t.Setenv(envDisable, "0")
	commands := [][]string{{"npm", "install"}, {"brew", "update"}, {"brew"}}
	for _, command := range commands {
		if env := managerCommandEnvironment(command[0], command[1:]); env != nil {
			t.Fatalf("unexpected environment override for %v", command)
		}
	}
	t.Setenv(envDisable, "1")
	if env := managerCommandEnvironment("brew", []string{"upgrade"}); env != nil {
		t.Fatal("disabled interception must preserve Homebrew's environment")
	}
}

func setupBrewUpgradeTest(t *testing.T) {
	t.Helper()
	t.Setenv(envDisable, "0")
	t.Setenv(envQuiet, "1")
	t.Setenv(envMaxPackages, "")
	t.Setenv("PRE_OBS", "0")
	t.Setenv("PRE_TEST_BREW_OUTDATED", brewUpgradeCandidatesJSON)
	t.Cleanup(withLoadCache(emptyCache))
	t.Cleanup(withUpdateCache(noopUpdate))
	t.Cleanup(withStdinInput("y\n"))
	path := filepath.Join(t.TempDir(), "brew")
	writeShellFixture(t, path, "#!/bin/sh\nmain() {\n\tprintf '%s\\n' \"$PRE_TEST_BREW_OUTDATED\"\n}\nmain \"$@\"\n")
	t.Setenv("PRE_EXEC_MANAGER", "brew")
	t.Setenv("PRE_EXEC_PATH", path)
	original := processExit
	processExit = func(code int) { t.Fatalf("brew upgrade exited %d before scanning candidates", code) }
	t.Cleanup(func() { processExit = original })
}

func assertBrewUpgradeExecution(t *testing.T, name string, args []string, checked []security.Query) {
	t.Helper()
	want := []security.Query{
		{Ecosystem: "Homebrew", Name: "wget", Version: "1.25.0"},
		{Ecosystem: "Homebrew", Name: "openssl@3", Version: "3.5.9"},
		{Ecosystem: "Homebrew", Name: "firefox", Version: "143.0"},
	}
	if !slices.Equal(checked, want) {
		t.Fatalf("upgrade ran without scanning every target: got %v, want %v", checked, want)
	}
	if name != "brew" {
		t.Fatalf("unexpected upgrade executable: %s", name)
	}
	if !slices.Equal(args, []string{"upgrade"}) {
		t.Fatalf("upgrade arguments changed: %v", args)
	}
}

func assertInstallBlocked(t *testing.T, args []string) {
	t.Helper()
	t.Setenv(envDisable, "0")
	defer withExecFn(func(string, []string) { t.Fatal("unexpected install") })()
	defer withLoadCache(func() cache.Cache {
		t.Fatal("expected install rejection before scanning")
		return nil
	})()
	expectProcessExit(t, 1, func() {
		Intercept(manager.Get(args[0]), args[1:])
	})
}

func TestInstallTargetPolicyAllowsKnownTargets(t *testing.T) {
	const wantError = false
	tests := [][]string{
		{"", "install"},
		{"go"},
		{"brew", "install", "wget"},
		{"brew", "upgrade", "wget"},
		{"go", "get", "example.com/tool@v1.2.3"},
		{"go", "install", "example.com/tool@v1.2.3"},
		{"npm", "install", "react@18.2.0"},
		{"poetry", "add", "requests"},
		{"cargo", "add", "serde"},
		{"cargo", "update", "serde"},
		{"cargo", "update", "-p", "serde", "--precise", "1.0.217"},
		{"pip", "install", "requests"},
	}
	for _, args := range tests {
		assertInstallTargetPolicy(t, args, wantError)
	}
}

func assertInstallTargetPolicy(t *testing.T, args []string, wantError bool) {
	t.Helper()
	mgr := manager.Get(args[0])
	packageArgs, _ := installPackageArgs(mgr, args[1:])
	err := unknownInstallTargetError(mgr, args[1:], packageArgs)
	hasError := err != nil
	if hasError != wantError {
		t.Fatalf("%v: policy error = %v, want error = %v", args, err, wantError)
	}
}

func TestInterceptNPMSourceFlagsBlock(t *testing.T) {
	tests := [][]string{
		{"install", "--registry", "https://registry.example", "react"},
		{"--registry=https://registry.example", "install", "react"},
		{"install", "--userconfig", ".npmrc", "react"},
		{"--userconfig=.npmrc", "install", "react"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			defer withExecFn(func(string, []string) { t.Fatal("unexpected install") })()
			defer withLoadCache(func() cache.Cache {
				t.Fatal("expected source flag rejection before scanning")
				return nil
			})()

			expectProcessExit(t, 1, func() {
				Intercept(npmMgr(), args)
			})
		})
	}
}

func TestInterceptNPMPublicRegistry(t *testing.T) {
	tests := [][]string{
		{"npm", "install", "--registry=https://registry.npmjs.org", "react@18.2.0"},
		{"npm", "--registry=https://registry.npmjs.org", "install", "react@18.2.0"},
		{"npm", "install", "--registry", "https://registry.npmjs.org", "react@18.2.0"},
		{"npm", "--registry", "https://registry.npmjs.org", "install", "react@18.2.0"},
		{"npm", "ci", "--registry=https://registry.npmjs.org"},
		{"npm", "--registry=https://registry.npmjs.org", "ci"},
		{"pnpm", "add", "--registry=https://registry.npmjs.org", "react@18.2.0"},
		{"bun", "add", "--registry=https://registry.npmjs.org", "react@18.2.0"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertPublicRegistryInstall(t, manager.Get(args[0]), args[1:])
		})
	}
}

func assertPublicRegistryInstall(t *testing.T, mgr *manager.Manager, args []string) {
	t.Helper()
	files := map[string]string{"package-lock.json": `{"packages":{"node_modules/react":{"version":"18.2.0"}}}`}
	defer withNPMProject(t, files)()
	scanned, executed := false, false
	defer withStdinInput("y\n")()
	defer withExecFn(func(string, []string) { executed = true })()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		want := []security.Query{{Ecosystem: "npm", Name: "react", Version: "18.2.0"}}
		scanned = slices.Equal(queries, want)
		return [][]security.Vulnerability{nil}, nil
	})()
	Intercept(mgr, args)
	if !scanned {
		t.Error("expected public registry package to be scanned")
	}
	if !executed {
		t.Error("expected approved install to execute")
	}
}

func TestInterceptPythonInstallPreservesOptions(t *testing.T) {
	t.Setenv(envDisable, "0")
	for _, args := range pythonInstallOptionCases() {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			wantArgs := slices.Clone(args)
			scanned, executed := false, false
			defer withStdinInput("y\n")()
			defer withLoadCache(emptyCache)()
			defer withUpdateCache(noopUpdate)()
			defer withResolveVersion(func(*manager.Manager, string) (string, error) {
				t.Fatal("unexpected version resolution for an option value")
				return "", nil
			})()
			defer withExecFn(func(name string, got []string) {
				executed = name == wantArgs[0] && slices.Equal(got, wantArgs[1:])
			})()
			defer withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
				want := []security.Query{{Ecosystem: "PyPI", Name: "requests", Version: "2.32.0"}}
				scanned = slices.Equal(queries, want)
				return make([][]security.Vulnerability, len(queries)), nil
			})()
			Intercept(manager.Get(args[0]), args[1:])
			if !scanned {
				t.Error("expected only requests==2.32.0 to be scanned")
			}
			if !executed {
				t.Error("expected approved install with unchanged arguments")
			}
		})
	}
}

func pythonInstallOptionCases() [][]string {
	return [][]string{
		{"pip", "install", "-t", "./site", "requests==2.32.0"},
		{"pip", "install", "--target=./site", "--log=./pip.log", "--cache-dir=./cache", "requests==2.32.0"},
		{"pip", "install", "--log", "./pip.log", "requests==2.32.0"},
		{"pip3", "install", "-t./site", "--cache-dir", "./cache", "requests==2.32.0"},
		{"pip", "install", "requests==2.32.0", "--proxy", "https://proxy.example.com", "--cert", "./ca.pem", "--client-cert", "./client.pem"},
		{"uv", "pip", "install", "--target", "./site", "--", "requests==2.32.0"},
		{"uv", "pip", "install", "-t", "./site", "--cache-dir", "./cache", "requests==2.32.0"},
		{
			"uv", "add", "--directory", "./project", "--config-file", "./uv.toml", "--cache-dir", "./cache",
			"--color", "never", "--allow-insecure-host", "localhost", "--keyring-provider", "subprocess", "requests==2.32.0",
		},
		{"uv", "pip", "install", "-p", "./python", "requests==2.32.0"},
		{"uv", "pip", "install", "--constraints", "constraints.txt", "requests==2.32.0"},
		{"uv", "pip", "install", "--config-setting", "setting=value", "requests==2.32.0"},
		{"uv", "add", "--constraints=constraints.txt", "--config-setting=setting=value", "requests==2.32.0"},
	}
}

func TestInterceptUVPipListPassesThrough(t *testing.T) {
	execCalled := false
	securityCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	Intercept(uvMgr(), []string{"pip", "list"})

	unexpectedExecCalled := !execCalled || securityCalled
	if unexpectedExecCalled {
		t.Error("expected uv pip list to pass through without scanning")
	}
}

func TestInterceptCargoAddResolvesRequirement(t *testing.T) {
	resolvedTarget := ""
	scanned := false
	executed := false
	defer withStdinInput("y\n")()
	defer withExecFn(func(name string, args []string) {
		executed = name == "cargo" && slices.Equal(args, []string{"add", "serde@1.0.0"})
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(_ *manager.Manager, pkg string) (string, error) {
		resolvedTarget = pkg
		return "1.0.217", nil
	})()
	defer withSecurityCheck(func(ecosystem, name, version string) ([]security.Vulnerability, error) {
		expectedPackage := ecosystem == "crates.io" && name == "serde"
		scanned = expectedPackage && version == "1.0.217"
		return nil, nil
	})()

	Intercept(cargoMgr(), []string{"add", "serde@1.0.0"})

	unexpectedResolvedTargetPrefix := resolvedTarget != "serde@^1.0.0" || !scanned
	unexpectedResolvedTarget := unexpectedResolvedTargetPrefix || !executed
	if unexpectedResolvedTarget {
		t.Errorf("unexpected Cargo interception: target=%q scanned=%v executed=%v", resolvedTarget, scanned, executed)
	}
}

func TestInterceptCargoUpdateUsesSelectedManifestRequirement(t *testing.T) {
	var gotPath, gotTarget string
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withReadCargoUpdatePackages(func(path, target string) ([]string, error) {
		gotPath = path
		gotTarget = target
		return []string{"serde@^1.0"}, nil
	})()
	defer withResolveVersion(func(_ *manager.Manager, pkg string) (string, error) {
		return "1.0.217", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, nil
	})()

	args := []string{"update", "--manifest-path", "nested/Cargo.toml", "serde"}
	Intercept(cargoMgr(), args)

	unexpectedGotPath := gotPath != "nested/Cargo.toml" || gotTarget != "serde"
	if unexpectedGotPath {
		t.Fatalf("unexpected Cargo project request: path=%q target=%q", gotPath, gotTarget)
	}
}

func TestInterceptCargoUpdateReadsEveryTargetRequirement(t *testing.T) {
	var targets []string
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withReadCargoUpdatePackages(func(_ string, target string) ([]string, error) {
		targets = append(targets, target)
		return []string{target + "@^1"}, nil
	})()
	defer withResolveVersion(func(_ *manager.Manager, _ string) (string, error) {
		return "1.0.0", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, nil
	})()

	args := []string{"update", "--manifest-path", "Cargo.toml", "serde", "regex"}
	Intercept(cargoMgr(), args)

	if !slices.Equal(targets, []string{"serde", "regex"}) {
		t.Fatalf("unexpected update targets: %v", targets)
	}
}

func TestInterceptCargoFetchReadFailureBlocks(t *testing.T) {
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withReadCargoFetchPackages(func(string) ([]string, error) {
		return nil, errors.New("invalid Cargo.lock")
	})()

	expectProcessExit(t, 1, func() {
		Intercept(cargoMgr(), []string{"fetch", "--manifest-path", "Cargo.toml"})
	})
	if execCalled {
		t.Error("expected unreadable Cargo project to block fetch")
	}
}

func TestInterceptCargoExternalSourceBlocks(t *testing.T) {
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()

	expectProcessExit(t, 1, func() {
		Intercept(cargoMgr(), []string{"add", "--git", "https://example.com/repo", "private"})
	})
	if execCalled {
		t.Error("expected external Cargo source to block install")
	}
}

func TestCargoRepeatedRegistryFlagsBlockCustomSource(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	args := []string{"install", "--registry", "crates-io", "--registry=internal", "tool"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "custom-registry")
	if unexpectedError {
		t.Fatalf("expected custom registry error, got %v", err)
	}
}

func TestInterceptCargoDefaultRegistryEnvironmentBlocks(t *testing.T) {
	t.Setenv("CARGO_REGISTRY_DEFAULT", "internal")
	t.Setenv("CARGO_HOME", t.TempDir())
	args := []string{"add", "serde"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "default registry")
	if unexpectedError {
		t.Fatalf("expected default registry error, got %v", err)
	}
}

func TestCargoConfigDefaultRegistryBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	writeCargoConfig(t, projectDir, "[registry]\ndefault = \"internal\"\n")
	args := []string{"-C", projectDir, "add", "serde"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "default registry")
	if unexpectedError {
		t.Fatalf("expected default registry error, got %v", err)
	}
}

func TestCargoInlineDefaultRegistryBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	writeCargoConfig(t, projectDir, "registry = { default = \"internal\" }\n")
	args := []string{"-C", projectDir, "add", "serde"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "default registry")
	if unexpectedError {
		t.Fatalf("expected inline default registry error, got %v", err)
	}
}

func TestCargoRegistryEnvironmentOverridesConfig(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("CARGO_REGISTRY_DEFAULT", "crates-io")
	projectDir := t.TempDir()
	writeCargoConfig(t, projectDir, "[registry]\ndefault = \"internal\"\n")
	args := []string{"-C", projectDir, "add", "serde"}

	if err := cargoInstallError(cargoMgr(), args); err != nil {
		t.Fatalf("expected crates.io override to pass, got %v", err)
	}
}

func TestCargoExplicitRegistryOverridesDefault(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("CARGO_REGISTRY_DEFAULT", "internal")
	args := []string{"add", "--registry", "crates-io", "serde"}

	if err := cargoInstallError(cargoMgr(), args); err != nil {
		t.Fatalf("expected explicit crates.io registry to pass, got %v", err)
	}
}

func TestCargoConfigSourceOverrideBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	config := "[patch.crates-io]\nserde = { path = \"../serde\" }\n"
	writeCargoConfig(t, projectDir, config)
	args := []string{"-C", projectDir, "fetch"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "resolution override")
	if unexpectedError {
		t.Fatalf("expected resolution override error, got %v", err)
	}
}

func TestCargoInlinePatchConfigBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	config := "patch = { crates-io = { serde = { path = \"../serde\" } } }\n"
	writeCargoConfig(t, projectDir, config)
	args := []string{"-C", projectDir, "fetch"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "resolution override")
	if unexpectedError {
		t.Fatalf("expected inline patch error, got %v", err)
	}
}

func TestCargoResolverLockfileConfigBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	config := "[resolver]\nlockfile-path = \"other.lock\"\n"
	writeCargoConfig(t, projectDir, config)
	args := []string{"-C", projectDir, "fetch"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "resolution override")
	if unexpectedError {
		t.Fatalf("expected lockfile override error, got %v", err)
	}
}

func TestCargoCommandConfigOverrideBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	args := []string{"--config", "registry.default='internal'", "add", "serde"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "--config")
	if unexpectedError {
		t.Fatalf("expected command config error, got %v", err)
	}
}

func TestCargoCommandLockfileOverrideBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	args := []string{"update", "--lockfile-path", "other.lock"}

	err := cargoInstallError(cargoMgr(), args)
	unexpectedError := err == nil || !strings.Contains(err.Error(), "--lockfile-path")
	if unexpectedError {
		t.Fatalf("expected lockfile path error, got %v", err)
	}
}

func TestCargoInstallUsesCargoHomeDefaultRegistry(t *testing.T) {
	cargoHome := t.TempDir()
	t.Setenv("CARGO_HOME", cargoHome)
	configPath := filepath.Join(cargoHome, "config.toml")
	config := "[registry]\ndefault = \"internal\"\n"
	if err := os.WriteFile(configPath, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	err := cargoInstallError(cargoMgr(), []string{"install", "ripgrep"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "default registry")
	if unexpectedError {
		t.Fatalf("expected Cargo home registry error, got %v", err)
	}
}

func TestCargoInstallIgnoresProjectRegistryConfig(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	writeCargoConfig(t, projectDir, "[registry]\ndefault = \"internal\"\n")
	args := []string{"-C", projectDir, "install", "ripgrep"}

	if err := cargoInstallError(cargoMgr(), args); err != nil {
		t.Fatalf("expected project config to be ignored, got %v", err)
	}
}

func TestCargoCratesIOIndexEnvironmentBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("CARGO_REGISTRIES_CRATES_IO_INDEX", "https://registry.example/index")

	err := cargoInstallError(cargoMgr(), []string{"add", "serde"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "index override")
	if unexpectedError {
		t.Fatalf("expected index override error, got %v", err)
	}
}

func TestCargoCratesIOIndexConfigBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	config := "[registries.crates-io]\nindex = \"https://registry.example/index\"\n"
	writeCargoConfig(t, projectDir, config)

	err := cargoInstallError(cargoMgr(), []string{"-C", projectDir, "add", "serde"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "resolution override")
	if unexpectedError {
		t.Fatalf("expected registry index error, got %v", err)
	}
}

func TestCargoCratesIOSourceRegistryConfigBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	config := "[source.crates-io]\nregistry = \"https://registry.example/index\"\n"
	writeCargoConfig(t, projectDir, config)

	err := cargoInstallError(cargoMgr(), []string{"-C", projectDir, "fetch"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "resolution override")
	if unexpectedError {
		t.Fatalf("expected source registry error, got %v", err)
	}
}

func TestCargoOfflineFlagBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())

	err := cargoInstallError(cargoMgr(), []string{"add", "--offline", "serde"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "offline")
	if unexpectedError {
		t.Fatalf("expected offline error, got %v", err)
	}
}

func TestCargoOfflineConfigBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	writeCargoConfig(t, projectDir, "[net]\noffline = true\n")

	err := cargoInstallError(cargoMgr(), []string{"-C", projectDir, "add", "serde"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "offline")
	if unexpectedError {
		t.Fatalf("expected offline config error, got %v", err)
	}
}

func TestCargoOfflineEnvironmentOverridesConfig(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("CARGO_NET_OFFLINE", "false")
	projectDir := t.TempDir()
	writeCargoConfig(t, projectDir, "[net]\noffline = true\n")

	if err := cargoInstallError(cargoMgr(), []string{"-C", projectDir, "add", "serde"}); err != nil {
		t.Fatalf("expected online environment override to pass, got %v", err)
	}
}

func TestCargoOfflineEnvironmentBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("CARGO_NET_OFFLINE", "true")

	err := cargoInstallError(cargoMgr(), []string{"install", "ripgrep"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "offline")
	if unexpectedError {
		t.Fatalf("expected offline environment error, got %v", err)
	}
}

func TestCargoResolutionChangingUnstableOptionBlocks(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())

	err := cargoInstallError(cargoMgr(), []string{"-Zminimal-versions", "update"})
	unexpectedError := err == nil || !strings.Contains(err.Error(), "unstable option")
	if unexpectedError {
		t.Fatalf("expected unstable option error, got %v", err)
	}
}

func TestCargoUnstableOptionsGatePasses(t *testing.T) {
	t.Setenv("CARGO_HOME", t.TempDir())
	projectDir := t.TempDir()
	args := []string{"-Z", "unstable-options", "-C", projectDir, "add", "serde"}

	if err := cargoInstallError(cargoMgr(), args); err != nil {
		t.Fatalf("expected unstable-options gate to pass, got %v", err)
	}
}

func writeCargoConfig(t *testing.T, dir, content string) {
	t.Helper()
	configDir := filepath.Join(dir, ".cargo")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "config.toml")
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInterceptCargoPreciseUpdateBlocksManifestExternalSource(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "Cargo.toml")
	manifest := "[dependencies]\nprivate = { registry = \"internal\", version = \"1\" }\n"
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatalf("write Cargo.toml: %v", err)
	}
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, nil
	})()

	args := []string{"update", "--manifest-path", manifestPath, "private", "--precise", "1.0.0"}
	expectProcessExit(t, 1, func() {
		Intercept(cargoMgr(), args)
	})
	if execCalled {
		t.Error("expected manifest source to block precise update")
	}
}

func TestCargoManifestPathRejectsMissingValue(t *testing.T) {
	_, _, err := cargoManifestPath([]string{"fetch", "--manifest-path"})
	if err == nil {
		t.Fatal("expected missing manifest path error")
	}
}

func TestCargoWorkingDirectoryRejectsEmptyAttachedValue(t *testing.T) {
	_, _, err := cargoManifestPath([]string{"-C=", "update"})
	if err == nil {
		t.Fatal("expected empty -C value error")
	}
}

func TestCargoManifestPathAppliesCargoWorkingDirectory(t *testing.T) {
	args := []string{"-C", "workspace", "update", "--manifest-path", "member/Cargo.toml"}
	path, explicit, err := cargoManifestPath(args)
	want := filepath.Join("workspace", "member", "Cargo.toml")
	unexpectedErrorPrefix := err != nil || !explicit
	unexpectedError := unexpectedErrorPrefix || path != want
	if unexpectedError {
		t.Fatalf("cargoManifestPath() = %q, %v, %v; want %q, true, nil", path, explicit, err, want)
	}
}

func TestDiscoverCargoManifestSearchesParents(t *testing.T) {
	projectDir := t.TempDir()
	nestedDir := filepath.Join(projectDir, "src", "nested")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("create nested directory: %v", err)
	}
	manifestPath := filepath.Join(projectDir, "Cargo.toml")
	if err := os.WriteFile(manifestPath, []byte("[package]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatalf("write Cargo.toml: %v", err)
	}

	startPath := filepath.Join(nestedDir, "Cargo.toml")
	got, err := manager.DiscoverCargoManifest(startPath)
	unexpectedError := err != nil || got != manifestPath
	if unexpectedError {
		t.Fatalf("discoverCargoManifest() = %q, %v; want %q, nil", got, err, manifestPath)
	}
}

func TestInterceptPoetryInstallScansManifestInsteadOfFlagValues(t *testing.T) {
	var scannedName string
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withReadManifestDir(func(*manager.Manager, string) []string { return []string{"requests==2.32.0"} })()
	defer withSecurityCheck(func(_, name, _ string) ([]security.Vulnerability, error) {
		scannedName = name
		return nil, nil
	})()

	Intercept(poetryMgr(), []string{"install", "--with", "dev"})

	if scannedName != "requests" {
		t.Errorf("expected manifest package, got %q", scannedName)
	}
}

func TestInterceptRequirementFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "beta.txt")
	if err := os.WriteFile(path, []byte("requests==2.32.0\n"), 0644); err != nil {
		t.Fatalf("write requirements file: %v", err)
	}

	execCalled := false
	securityCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withSecurityCheck(func(ecosystem, name, version string) ([]security.Vulnerability, error) {
		expectedPackage := ecosystem == "PyPI" && name == "requests"
		securityCalled = expectedPackage && version == "2.32.0"
		return nil, nil
	})()

	Intercept(pipMgr(), []string{"install", "-r", path})

	unexpectedExecCalled := !execCalled || !securityCalled
	if unexpectedExecCalled {
		t.Error("expected requirements file packages to be scanned before install")
	}
}

func TestInterceptMissingRequirementFileBlocks(t *testing.T) {
	execCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withReadRequirementsFile(func(string) ([]string, error) {
		return nil, errors.New("not found")
	})()

	expectProcessExit(t, 1, func() {
		Intercept(pipMgr(), []string{"install", "--requirement", "missing.txt"})
	})
	if execCalled {
		t.Error("expected unreadable requirements file to block the install")
	}
}

func TestInterceptInstallManifestFallback(t *testing.T) {
	files := map[string]string{"package.json": `{"dependencies":{"lodash":"1.0.0","react":"18.0.0"}}`}
	defer withNPMProject(t, files)()
	execCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "1.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	Intercept(npmMgr(), []string{"install"})
	if !execCalled {
		t.Error("expected ExecFn called after scanning manifest packages")
	}
}

func TestInterceptInstallManifestEmpty(t *testing.T) {
	files := map[string]string{"package.json": `{}`}
	defer withNPMProject(t, files)()
	execCalled := false
	defer withExecFn(func(name string, args []string) { execCalled = true })()

	Intercept(npmMgr(), []string{"install"})
	if !execCalled {
		t.Error("expected ExecFn called when manifest is empty")
	}
}

func TestInterceptInstallAllFlags(t *testing.T) {
	called := false
	defer withExecFn(func(name string, args []string) { called = true })()

	Intercept(npmMgr(), []string{"install", "--save-dev", "--legacy-peer-deps"})
	if !called {
		t.Error("expected ExecFn to be called when no packages to check")
	}
}

func TestInterceptInstallCleanPackage(t *testing.T) {
	execCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "18.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	Intercept(npmMgr(), []string{"install", "react@18.0.0"})
	if !execCalled {
		t.Error("expected ExecFn to be called for clean package")
	}
}

func TestInterceptBatchInstallScansOnlyCacheMisses(t *testing.T) {
	execCalled := false
	var queries []security.Query
	c := cacheWithApprovedReact()

	defer withStdinInput("y\n")()
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(func() cache.Cache { return c })()
	defer withUpdateCache(noopUpdate)()
	defer withSecurityBatchCheck(func(got []security.Query) ([][]security.Vulnerability, error) {
		queries = got
		return make([][]security.Vulnerability, len(got)), nil
	})()

	Intercept(npmMgr(), []string{"install", "react@18.0.0", "lodash@4.17.21"})

	assertBatchMissScan(t, execCalled, queries)
}

func cacheWithApprovedReact() cache.Cache {
	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "18.0.0"))
	return c
}

func assertBatchMissScan(t *testing.T, execCalled bool, queries []security.Query) {
	t.Helper()
	if !execCalled {
		t.Fatal("expected install to run after approval")
	}
	if len(queries) != 1 {
		t.Fatalf("expected one batch query for lodash, got %#v", queries)
	}
	if queries[0].Name != "lodash" {
		t.Fatalf("expected one batch query for lodash, got %#v", queries)
	}
}

func TestInterceptPoetryLatestPinsScannedVersion(t *testing.T) {
	t.Setenv(envDisable, "0")
	args := []string{
		"--project", "requests@latest", "add", "--group", "requests@latest",
		"requests[socks]@latest", "requests==2.31.0", "--", "requests@latest", "requests@latest",
	}
	wantArgs := []string{
		"--project", "requests@latest", "add", "--group", "requests@latest",
		"requests[socks]==2.32.0", "requests==2.31.0", "--", "requests==2.32.0", "requests==2.32.0",
	}
	scanned := false
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(mgr *manager.Manager, name string) (string, error) {
		wrongTarget := mgr.Name != "poetry" || name != "requests"
		if wrongTarget {
			t.Errorf("unexpected resolution target: %s %q", mgr.Name, name)
		}
		return "2.32.0", nil
	})()
	defer withSecurityBatchCheck(func(queries []security.Query) ([][]security.Vulnerability, error) {
		want := []security.Query{
			{Ecosystem: "PyPI", Name: "requests", Version: "2.32.0"},
			{Ecosystem: "PyPI", Name: "requests", Version: "2.31.0"},
			{Ecosystem: "PyPI", Name: "requests", Version: "2.32.0"},
		}
		scanned = slices.Equal(queries, want)
		return make([][]security.Vulnerability, len(queries)), nil
	})()
	tests := []struct {
		answer string
		want   []string
	}{{"y", wantArgs}, {"n", nil}}
	for _, test := range tests {
		t.Run(test.answer, func(t *testing.T) {
			scanned = false
			originalArgs := slices.Clone(args)
			var executed []string
			defer withStdinInput(test.answer + "\n")()
			defer withExecFn(func(name string, got []string) {
				if name != "poetry" {
					t.Fatalf("unexpected manager: %s", name)
				}
				executed = slices.Clone(got)
			})()
			if test.answer == "n" {
				expectProcessExit(t, 1, func() { Intercept(poetryMgr(), args) })
			} else {
				Intercept(poetryMgr(), args)
			}
			unexpectedExecution := !scanned || !slices.Equal(executed, test.want)
			if unexpectedExecution {
				t.Errorf("scanned=%v executed=%v, want %v", scanned, executed, test.want)
			}
			if !slices.Equal(args, originalArgs) {
				t.Errorf("caller arguments changed: %v", args)
			}
		})
	}
}

func TestInterceptInstallVersionResolutionFailure(t *testing.T) {
	tests := [][]string{{"npm", "install", "react"}, {"poetry", "add", "django@latest"}}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Setenv(envDisable, "0")
			defer withExecFn(func(string, []string) { t.Fatal("unexpected install") })()
			defer withSecurityBatchCheck(func([]security.Query) ([][]security.Vulnerability, error) {
				t.Fatal("unexpected scan after resolution failure")
				return nil, nil
			})()
			defer withResolveVersion(func(*manager.Manager, string) (string, error) {
				return "", errors.New("resolution failed")
			})()
			defer withLoadCache(emptyCache)()
			output := captureStdout(t, func() {
				expectProcessExit(t, 1, func() { Intercept(manager.Get(args[0]), args[1:]) })
			})
			if !strings.Contains(output, args[2]) {
				t.Errorf("missing package label %q in %q", args[2], output)
			}
			if !strings.Contains(output, "resolution failed") {
				t.Errorf("missing resolution error in %q", output)
			}
		})
	}
}

func TestInterceptInstallSecurityCheckFailure(t *testing.T) {
	execCalled := false
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return nil, errors.New("network error")
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "1.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "lodash"})
	})
	if execCalled {
		t.Error("expected security check failure to block the install")
	}
}

func TestInterceptInstallVulnsUserYes(t *testing.T) {
	for _, answer := range []string{"y", "yes"} {
		t.Run(answer, func(t *testing.T) {
			execCalled := false
			defer withExecFn(func(name string, args []string) { execCalled = true })()
			defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
				return []security.Vulnerability{{ID: "CVE-2021-1234", Summary: "test vuln", Severity: "CRITICAL"}}, nil
			})()
			defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
				return "1.0.0", nil
			})()
			defer withLoadCache(emptyCache)()
			defer withUpdateCache(noopUpdate)()
			defer withStdinInput(answer + "\n")()

			Intercept(npmMgr(), []string{"install", "lodash"})
			if !execCalled {
				t.Errorf("expected ExecFn called when user answers %q", answer)
			}

		})
	}
}

func TestInterceptInstallVulnsUserNo(t *testing.T) {
	defer withExecFn(noopExec)()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return []security.Vulnerability{{ID: "CVE-2021-1234", Summary: "test vuln", Severity: "CRITICAL"}}, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "1.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()

	origStdin := stdinReader
	stdinReader = strings.NewReader("N\n")
	defer func() { stdinReader = origStdin }()

	exited := false
	origExit := processExit
	processExit = func(code int) { exited = true; panic("exit") }
	defer func() {
		recover()
		processExit = origExit
		if !exited {
			t.Error("expected processExit to be called")
		}
	}()

	Intercept(npmMgr(), []string{"install", "lodash"})
}

func TestInterceptDeniedInstallDoesNotCache(t *testing.T) {
	cacheUpdated := false
	defer withStdinInput("n\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(func(func(cache.Cache)) { cacheUpdated = true })()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.0.0", nil
	})()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "react"})
	})

	if cacheUpdated {
		t.Fatal("expected denied install not to update cache")
	}
}

func interceptApprovedInstall(t *testing.T, updated cache.Cache, vulns []security.Vulnerability) {
	t.Helper()
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(func(fn func(cache.Cache)) { fn(updated) })()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return vulns, nil
	})()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.0.0", nil
	})()

	Intercept(npmMgr(), []string{"install", "react"})
}

func TestInterceptApprovedWarningDoesNotWriteCache(t *testing.T) {
	updated := make(cache.Cache)
	vulns := []security.Vulnerability{{
		ID:       "CVE-2026-0001",
		Severity: security.SeverityMedium,
	}}
	interceptApprovedInstall(t, updated, vulns)

	key := cache.Key("npm", "react", "18.0.0")
	if cache.Hit(updated, key) {
		t.Fatalf("expected approved warning not to be cached, got %#v", updated)
	}
}

func TestInterceptApprovedCleanWritesCache(t *testing.T) {
	updated := make(cache.Cache)
	interceptApprovedInstall(t, updated, nil)

	key := cache.Key("npm", "react", "18.0.0")
	if !cache.Hit(updated, key) {
		t.Fatalf("expected approved clean result to be cached, got %#v", updated)
	}
}

func TestInterceptInstallCacheHit(t *testing.T) {
	execCalled := false
	securityCalled := false
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()
	defer withUpdateCache(noopUpdate)()

	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "18.0.0"))
	defer withLoadCache(func() cache.Cache { return c })()
	Intercept(npmMgr(), []string{"install", "react@18.0.0"})
	if !execCalled {
		t.Error("expected ExecFn to be called on cache hit")
	}
	if securityCalled {
		t.Error("expected security check to be skipped on cache hit")
	}
}

func TestInterceptSilentWhenAllCached(t *testing.T) {
	execCalled := false
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withUpdateCache(noopUpdate)()

	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "18.0.0"))
	defer withLoadCache(func() cache.Cache { return c })()

	Intercept(npmMgr(), []string{"install", "react@18.0.0"})
	if !execCalled {
		t.Error("expected ExecFn to be called on all-cached install")
	}
}

func TestOutputLevelSilent(t *testing.T) {
	results := []scanResult{
		{cached: true},
		{cached: true},
	}
	if outputLevel(results) != outputSilent {
		t.Error("expected outputSilent when all cached")
	}
}

func TestOutputLevelQuiet(t *testing.T) {
	results := []scanResult{
		{cached: true},
		{updated: true},
	}
	if outputLevel(results) != outputQuiet {
		t.Error("expected outputQuiet when clean but not all cached")
	}
}

func TestOutputLevelFull(t *testing.T) {
	results := []scanResult{
		{vulns: []security.Vulnerability{{ID: "CVE-1234"}}},
	}
	if outputLevel(results) != outputFull {
		t.Error("expected outputFull when vulns present")
	}
}

func TestOutputLevelFullOnError(t *testing.T) {
	results := []scanResult{{err: errors.New("timeout")}}
	if outputLevel(results) != outputFull {
		t.Error("expected outputFull when error present")
	}
}

func TestCountUncached(t *testing.T) {
	mgr := npmMgr()
	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "18.0.0"))

	n := countUncached(mgr, []string{"react@18.0.0", "lodash@4.17.21"}, c)
	if n != 1 {
		t.Errorf("expected 1 uncached, got %d", n)
	}
}

func TestCountUncachedTreatsFloatingVersionsAsUncached(t *testing.T) {
	mgr := npmMgr()
	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "18.0.0"))
	cache.Set(c, cache.Key("npm", "react", "latest"))

	n := countUncached(mgr, []string{"react@latest"}, c)
	if n != 1 {
		t.Errorf("expected 1 uncached for floating version, got %d", n)
	}
}

func TestCountUncachedTreatsConstraintsAsUncached(t *testing.T) {
	mgr := npmMgr()
	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "^18.0.0"))

	n := countUncached(mgr, []string{"react@^18.0.0"}, c)
	if n != 1 {
		t.Errorf("expected 1 uncached for semver constraint, got %d", n)
	}
}

func TestInterceptQuietWhenClean(t *testing.T) {
	execCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "18.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()

	Intercept(npmMgr(), []string{"install", "react"})
	if !execCalled {
		t.Error("expected ExecFn called after quiet clean scan")
	}
}

func TestInterceptQuietSuppressesCleanScanOutput(t *testing.T) {
	t.Setenv(envQuiet, "1")

	defer withExecFn(noopExec)()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "18.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withStdinInput("y\n")()

	out := captureStdout(t, func() {
		Intercept(npmMgr(), []string{"install", "react"})
	})

	if !strings.Contains(out, "Approve install?") {
		t.Errorf("expected quiet first install to prompt, got %q", out)
	}
}

func TestInterceptQuietStillShowsVulnerabilities(t *testing.T) {
	t.Setenv(envQuiet, "1")

	defer withExecFn(noopExec)()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return []security.Vulnerability{{ID: "CVE-2026-0001", Summary: "test vuln", Severity: "LOW"}}, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "18.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withStdinInput("y\n")()

	out := captureStdout(t, func() {
		Intercept(npmMgr(), []string{"install", "react"})
	})

	if !strings.Contains(out, "CVE-2026-0001") {
		t.Errorf("expected quiet mode to keep vulnerability output, got %q", out)
	}
}

func TestInterceptPackageLimitBlocksBeforeScan(t *testing.T) {
	withObsDir(t)
	t.Setenv(envMaxPackages, "1")

	execCalled := false
	loadCalled := false
	securityCalled := false
	defer withExecFn(func(name string, args []string) { execCalled = true })()
	defer withLoadCache(func() cache.Cache {
		loadCalled = true
		return emptyCache()
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	expectProcessExit(t, 1, func() {
		Intercept(npmMgr(), []string{"install", "react", "lodash"})
	})

	requirePackageLimitBlock(t, 2, 1)
	if execCalled {
		t.Error("expected package-limit block not to run the package manager")
	}
	unexpectedLoadCalled := loadCalled || securityCalled
	if unexpectedLoadCalled {
		t.Error("expected package-limit block to skip cache loading and security checks")
	}
}

func TestInterceptManifestFallbackBlocksMissingVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "requirements.txt"), []byte("requests\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer withWorkingDir(t, dir)()

	execCalled := false
	resolveCalled := false
	securityCalled := false

	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		resolveCalled = true
		return "18.0.0", nil
	})()

	expectProcessExit(t, 1, func() {
		Intercept(pipMgr(), []string{"install"})
	})
	unexpectedResolveCalledPrefix := resolveCalled || securityCalled
	unexpectedResolveCalled := unexpectedResolveCalledPrefix || execCalled
	if unexpectedResolveCalled {
		t.Error("expected unversioned manifest dependency to block before resolution")
	}
}

func TestInterceptRequirementFileBlocksMissingVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requirements.txt")
	if err := os.WriteFile(path, []byte("requests\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	execCalled := false
	resolveCalled := false
	defer withExecFn(func(string, []string) { execCalled = true })()
	defer withLoadCache(emptyCache)()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		resolveCalled = true
		return "2.32.0", nil
	})()

	expectProcessExit(t, 1, func() {
		Intercept(pipMgr(), []string{"install", "-r", path})
	})
	unexpectedResolveCalled := resolveCalled || execCalled
	if unexpectedResolveCalled {
		t.Error("expected unversioned requirements dependency to block before resolution")
	}
}

func TestInterceptDirectPackageResolvesMissingVersion(t *testing.T) {
	resolveCalled := false
	securityCalled := false
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(noopUpdate)()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		resolveCalled = true
		return "18.2.0", nil
	})()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	Intercept(npmMgr(), []string{"install", "react"})
	unexpectedResolveCalled := !resolveCalled || !securityCalled
	if unexpectedResolveCalled {
		t.Error("expected direct unversioned package to resolve and scan")
	}
}

// scanPackage tests

func TestScanPackageVersionInSpec(t *testing.T) {
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		if ver != "18.0.0" {
			t.Errorf("expected version 18.0.0, got %s", ver)
		}
		return nil, nil
	})()

	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react@18.0.0", make(cache.Cache), allowMissingVersion)
	unexpectedScan := r.err != nil || len(r.vulns) != 0
	if unexpectedScan {
		t.Errorf("expected clean result, got err=%v vulns=%d", r.err, len(r.vulns))
	}
}

func TestScanPackageResolvesVersion(t *testing.T) {
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "17.0.0", nil
	})()

	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react", make(cache.Cache), allowMissingVersion)
	if r.version != "17.0.0" {
		t.Errorf("expected resolved version 17.0.0, got %q", r.version)
	}
}

func TestScanPackageResolvesLatestVersionTag(t *testing.T) {
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		unexpectedName := name != "react" || ver != "18.3.1"
		if unexpectedName {
			t.Errorf("expected resolved react@18.3.1, got %s@%s", name, ver)
		}
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		if pkg != "react" {
			t.Errorf("expected package react, got %q", pkg)
		}
		return "18.3.1", nil
	})()

	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react@latest", make(cache.Cache), allowMissingVersion)
	if !r.updated {
		t.Error("expected latest tag to trigger version resolution")
	}
	if r.version != "18.3.1" {
		t.Errorf("expected resolved version 18.3.1, got %q", r.version)
	}
}

func TestScanPackageResolvesNPMDistTag(t *testing.T) {
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		unexpectedName := name != "react" || ver != "19.0.0-rc.1"
		if unexpectedName {
			t.Errorf("expected resolved react@19.0.0-rc.1, got %s@%s", name, ver)
		}
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		if pkg != "react@next" {
			t.Errorf("expected package spec react@next, got %q", pkg)
		}
		return "19.0.0-rc.1", nil
	})()

	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react@next", make(cache.Cache), allowMissingVersion)
	if !r.updated {
		t.Error("expected dist-tag to trigger version resolution")
	}
	if r.version != "19.0.0-rc.1" {
		t.Errorf("expected resolved version 19.0.0-rc.1, got %q", r.version)
	}
}

func TestScanPackageGoBranchDoesNotResolveAsLatest(t *testing.T) {
	resolveCalled := false
	securityCalled := false

	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		resolveCalled = true
		return "v1.2.3", nil
	})()
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	c := make(cache.Cache)
	const allowMissingVersion = true
	r := scanSingleResult(goMgr(), "golang.org/x/tools/gopls@master", c, allowMissingVersion)
	if resolveCalled {
		t.Error("expected floating Go branch to avoid latest-version resolution")
	}
	if securityCalled {
		t.Error("expected floating Go branch to skip security check")
	}
	assertSkippedGoBranch(t, r, c)
}

func TestScanPackageResolvesHomebrewVersionedFormula(t *testing.T) {
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		unexpectedName := name != "openssl@3" || ver != "3.3.1"
		if unexpectedName {
			t.Errorf("expected resolved openssl@3 3.3.1, got %s@%s", name, ver)
		}
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		if pkg != "openssl@3" {
			t.Errorf("expected formula name openssl@3, got %q", pkg)
		}
		return "3.3.1", nil
	})()

	const allowMissingVersion = true
	r := scanSingleResult(brewMgr(), "openssl@3", make(cache.Cache), allowMissingVersion)
	if !r.updated {
		t.Error("expected versioned formula name to resolve via brew info")
	}
	if r.version != "3.3.1" {
		t.Errorf("expected resolved version 3.3.1, got %q", r.version)
	}
}

func TestScanPackageResolutionError(t *testing.T) {
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "", errors.New("resolution failed")
	})()

	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react", make(cache.Cache), allowMissingVersion)
	if r.err == nil {
		t.Error("expected error on resolution failure")
	}
}

func TestScanPackageCacheHit(t *testing.T) {
	securityCalled := false
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()

	c := make(cache.Cache)
	cache.Set(c, cache.Key("npm", "react", "18.0.0"))

	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react@18.0.0", c, allowMissingVersion)
	if !r.cached {
		t.Error("expected cached=true on cache hit")
	}
	if securityCalled {
		t.Error("expected security check skipped on cache hit")
	}
}

func TestScanPackageEmptyResolvedVersion(t *testing.T) {
	securityCalled := false
	defer withSecurityCheck(func(eco, name, ver string) ([]security.Vulnerability, error) {
		securityCalled = true
		return nil, nil
	})()
	defer withResolveVersion(func(mgr *manager.Manager, pkg string) (string, error) {
		return "", nil
	})()

	c := make(cache.Cache)
	const allowMissingVersion = true
	r := scanSingleResult(npmMgr(), "react", c, allowMissingVersion)
	if !errors.Is(r.err, errMissingVersion) {
		t.Errorf("expected missing-version error, got %v", r.err)
	}
	if securityCalled {
		t.Error("expected empty resolved version to skip security check")
	}
	if cache.Hit(c, cache.Key("npm", "react", "")) {
		t.Error("empty version should not be cached")
	}
}

func TestInterceptUpdateCacheCallback(t *testing.T) {
	var updated cache.Cache
	defer withStdinInput("y\n")()
	defer withExecFn(noopExec)()
	defer withSecurityCheck(func(string, string, string) ([]security.Vulnerability, error) {
		return nil, nil
	})()
	defer withResolveVersion(func(*manager.Manager, string) (string, error) {
		return "18.0.0", nil
	})()
	defer withLoadCache(emptyCache)()
	defer withUpdateCache(func(fn func(cache.Cache)) {
		c := make(cache.Cache)
		fn(c)
		updated = c
	})()

	Intercept(npmMgr(), []string{"install", "react"})

	if !cache.Hit(updated, cache.Key("npm", "react", "18.0.0")) {
		t.Error("expected update callback to populate cache with clean package")
	}
}

// confirm / extractPackages / execReal tests

func TestExtractPackagesStripsFlags(t *testing.T) {
	result := extractPackages(npmMgr(), []string{"--save-dev", "./local", "react", "--legacy-peer-deps", "lodash"})
	if len(result) != 2 {
		t.Errorf("expected 2 packages, got %d: %v", len(result), result)
	}
	unexpectedResult := result[0] != "react" || result[1] != "lodash"
	if unexpectedResult {
		t.Errorf("unexpected packages: %v", result)
	}
}

func TestExtractPackagesSkipsWorkspaceValue(t *testing.T) {
	result := extractPackages(npmMgr(), []string{"react", "--workspace", "app"})
	unexpectedResult := len(result) != 1 || result[0] != "react"
	if unexpectedResult {
		t.Errorf("expected only react, got %v", result)
	}
}

func TestExtractPackagesKeepsArgsAfterTerminator(t *testing.T) {
	result := extractPackages(npmMgr(), []string{"--", "react", "--save-dev", "lodash"})
	unexpectedResultPrefix := len(result) != 2 || result[0] != "react"
	unexpectedResult := unexpectedResultPrefix || result[1] != "lodash"
	if unexpectedResult {
		t.Errorf("expected react and lodash after --, got %v", result)
	}
}

func TestExtractPackagesSkipsCustomNPMManagerWorkspaceValue(t *testing.T) {
	mgr := &manager.Manager{Name: "custom-npm", Ecosystem: "npm", InstallCmds: []string{"install"}}
	result := extractPackages(mgr, []string{"--workspace", "app", "react"})
	unexpectedResult := len(result) != 1 || result[0] != "react"
	if unexpectedResult {
		t.Errorf("expected only react, got %v", result)
	}
}

func TestExtractPackagesSkipsNPMValueFlags(t *testing.T) {
	result := extractPackages(npmMgr(), []string{"--save-prefix", "~", "--tag=next", "react"})
	unexpectedResult := len(result) != 1 || result[0] != "react"
	if unexpectedResult {
		t.Errorf("expected only react, got %v", result)
	}
}

func TestExtractPackagesSkipsRequirementFile(t *testing.T) {
	result := extractPackages(pipMgr(), []string{"-r", "requirements.txt", "requests"})
	unexpectedResult := len(result) != 1 || result[0] != "requests"
	if unexpectedResult {
		t.Errorf("expected only requests, got %v", result)
	}
}

func TestRequirementFilePaths(t *testing.T) {
	args := []string{"-r", "base.txt", "--requirements=dev.txt", "requests"}
	paths := requirementFilePaths(uvMgr(), args)
	unexpectedPathsPrefix := len(paths) != 2 || paths[0] != "base.txt"
	unexpectedPaths := unexpectedPathsPrefix || paths[1] != "dev.txt"
	if unexpectedPaths {
		t.Errorf("unexpected requirement paths: %v", paths)
	}
}

func TestInstallPackageArgsManifestOnlyCommands(t *testing.T) {
	tests := []struct {
		manager *manager.Manager
		args    []string
	}{
		{npmMgr(), []string{"ci", "--workspace", "app"}},
		{uvMgr(), []string{"sync", "--group", "dev"}},
		{poetryMgr(), []string{"install", "--with", "dev"}},
	}
	for _, test := range tests {
		packageArgs, intercepted := installPackageArgs(test.manager, test.args)
		unexpectedIntercepted := !intercepted || len(packageArgs) != 0
		if unexpectedIntercepted {
			t.Errorf("expected manifest-only install for %s, got %v", test.manager.Name, packageArgs)
		}
	}
}

func TestInstallPackageArgsParsesGlobalOptions(t *testing.T) {
	tests := []struct {
		manager *manager.Manager
		args    []string
		want    []string
	}{
		{manager: npmMgr(), args: []string{"--prefix", "app", "install", "react"}, want: []string{"react"}},
		{manager: pnpmMgr(), args: []string{"--dir=app", "add", "react"}, want: []string{"react"}},
		{manager: goMgr(), args: []string{"-C", "app", "get", "example.com/mod"}, want: []string{"example.com/mod"}},
	}
	for _, test := range tests {
		packageArgs, intercepted := installPackageArgs(test.manager, test.args)
		matches := slices.Equal(packageArgs, test.want)
		unexpectedIntercepted := !intercepted || !matches
		if unexpectedIntercepted {
			t.Errorf("expected %s install args %v, got %v", test.manager.Name, test.want, packageArgs)
		}
	}
}

func TestInstallPackageArgsBypassesGoRemoval(t *testing.T) {
	args := []string{"get", "example.com/mod@none"}
	packageArgs, intercepted := installPackageArgs(goMgr(), args)
	unexpectedIntercepted := intercepted || packageArgs != nil
	if unexpectedIntercepted {
		t.Errorf("expected Go removal passthrough, got intercepted=%v args=%v", intercepted, packageArgs)
	}
}

func TestInstallPackagesSkipsGoRemovalInMixedGet(t *testing.T) {
	args := []string{"example.com/old@none", "example.com/new@v1.0.0"}
	packages, err := installPackages(goMgr(), args)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.com/new@v1.0.0"}
	if !slices.Equal(packages, want) {
		t.Errorf("expected %v, got %v", want, packages)
	}
}

func TestInstallPackageArgsCargoCommands(t *testing.T) {
	tests := append(cargoInstallCases(), cargoPassthroughCases()...)
	for _, test := range tests {
		got, intercepted := installPackageArgs(cargoMgr(), test.args)
		unexpectedIntercepted := intercepted != test.intercepted || !slices.Equal(got, test.want)
		if unexpectedIntercepted {
			t.Errorf("installPackageArgs(%v) = %v, %v; want %v, %v", test.args, got, intercepted, test.want, test.intercepted)
		}
	}
}

func TestCargoUpdateTargetsIncludesRepeatedPackageFlags(t *testing.T) {
	args := []string{"--package", "serde", "-p=regex", "--package", "anyhow"}
	want := []string{"serde", "regex", "anyhow"}
	got := cargoUpdateTargets(cargoMgr(), args)
	if !slices.Equal(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

func TestExtractPackagesSkipsPythonManagerValueFlags(t *testing.T) {
	mgr := &manager.Manager{Name: "poetry", Ecosystem: "PyPI", InstallCmds: []string{"add"}}
	result := extractPackages(mgr, []string{"--group", "dev", "--source", "internal", "requests"})
	unexpectedResult := len(result) != 1 || result[0] != "requests"
	if unexpectedResult {
		t.Errorf("expected only requests, got %v", result)
	}
}

func TestExtractPackagesSkipsUnsupportedSources(t *testing.T) {
	result := extractPackages(npmMgr(), []string{"github:user/repo", "git@github.com:user/repo.git", "alias@npm:react@18", "react"})
	unexpectedResult := len(result) != 1 || result[0] != "react"
	if unexpectedResult {
		t.Errorf("expected only react, got %v", result)
	}
}

func TestExtractPackagesRejectsInvalidCrateNames(t *testing.T) {
	result := extractPackages(cargoMgr(), []string{"valid-crate", "bad/name", "serde@1.0.0"})
	if !slices.Equal(result, []string{"valid-crate", "serde@1.0.0"}) {
		t.Errorf("unexpected Cargo packages: %v", result)
	}
}

func TestExtractPackagesEmpty(t *testing.T) {
	result := extractPackages(npmMgr(), []string{})
	if len(result) != 0 {
		t.Errorf("expected empty result, got %v", result)
	}
}

func TestConfirmYes(t *testing.T) {
	origStdin := stdinReader
	stdinReader = strings.NewReader("y\n")
	defer func() { stdinReader = origStdin }()

	if !confirm("Install?") {
		t.Error("expected true for 'y'")
	}
}

func TestConfirmYesFull(t *testing.T) {
	origStdin := stdinReader
	stdinReader = strings.NewReader("yes\n")
	defer func() { stdinReader = origStdin }()

	if !confirm("Install?") {
		t.Error("expected true for 'yes'")
	}
}

func TestConfirmNo(t *testing.T) {
	origStdin := stdinReader
	stdinReader = strings.NewReader("n\n")
	defer func() { stdinReader = origStdin }()

	if confirm("Install?") {
		t.Error("expected false for 'n'")
	}
}

func TestConfirmEmpty(t *testing.T) {
	origStdin := stdinReader
	stdinReader = strings.NewReader("\n")
	defer func() { stdinReader = origStdin }()

	if confirm("Install?") {
		t.Error("expected false for empty input")
	}
}

func TestExecRealSuccess(t *testing.T) {
	withObsDir(t)
	exited := false
	origExit := processExit
	processExit = func(code int) { exited = true }
	defer func() { processExit = origExit }()

	execReal("echo", []string{"hello"})
	if exited {
		t.Error("expected no exit for successful command")
	}
	completed := requireObsEvent(t, "pre.manager.exec.completed")
	const expectedSuccess = true
	unexpectedCompleted := completed["exit_code"] != float64(0) || completed["success"] != expectedSuccess
	if unexpectedCompleted {
		t.Fatalf("unexpected exec completion event: %#v", completed)
	}
	requireNoObsLeak(t, "hello")
}

func TestExecRealAliasExecutable(t *testing.T) {
	withObsDir(t)
	binDir, targetDir := shellAliasFixture(t)
	t.Setenv("PATH", binDir)
	t.Setenv("PRE_EXEC_MANAGER", "brew")
	aliasPath := filepath.Join(targetDir, "brew")
	t.Setenv("PRE_EXEC_PATH", aliasPath)
	output := captureStdout(t, func() {
		execReal("brew", []string{"--cask", "install", "example-package"})
	})
	if output != "alias:--cask install example-package\n" {
		t.Fatalf("unexpected alias execution output: %q", output)
	}
	completed := requireObsEvent(t, "pre.manager.exec.completed")
	if completed["manager"] != "brew" {
		t.Fatalf("expected manager brew, got %#v", completed)
	}
	requireNoObsLeak(t, aliasPath)
}

func TestExecRealMissingAliasDoesNotFallback(t *testing.T) {
	withObsDir(t)
	binDir, _ := shellAliasFixture(t)
	t.Setenv("PATH", binDir)
	t.Setenv("PRE_EXEC_MANAGER", "brew")
	t.Setenv("PRE_EXEC_PATH", filepath.Join(t.TempDir(), "brew"))
	expectProcessExit(t, 1, func() {
		execReal("brew", []string{"install", "example-package"})
	})
}

func TestExecRealExitError(t *testing.T) {
	withObsDir(t)

	expectProcessExit(t, 2, func() {
		execReal("sh", []string{"-c", "exit 2"})
	})

	completed := requireObsEvent(t, "pre.manager.exec.completed")
	const expectedSuccess = false
	unexpectedCompleted := completed["exit_code"] != float64(2) || completed["success"] != expectedSuccess
	if unexpectedCompleted {
		t.Fatalf("unexpected exec failure event: %#v", completed)
	}
}

func TestExecRealNonexistentCommand(t *testing.T) {
	withObsDir(t)

	expectProcessExit(t, 1, func() {
		execReal("nonexistent-command-xyz-abc", []string{})
	})

	completed := requireObsEvent(t, "pre.manager.exec.completed")
	const expectedSuccess = false
	unexpectedCompleted := completed["exit_code"] != float64(1) || completed["success"] != expectedSuccess
	if unexpectedCompleted {
		t.Fatalf("unexpected exec command error event: %#v", completed)
	}
}

func assertScanDecisionEvents(t *testing.T) {
	t.Helper()
	events, _, err := preobs.Events(time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := eventNames(events)
	for _, want := range []string{"pre.scan.started", "pre.scan.completed", "pre.scan.approved"} {
		if !slices.Contains(names, want) {
			t.Fatalf("missing %s in %#v", want, names)
		}
	}
	data, _ := json.Marshal(events)
	if strings.Contains(string(data), "react") {
		t.Fatalf("obs leaked package name: %s", string(data))
	}
}

type selectedProjectCase struct {
	name        string
	manager     *manager.Manager
	args        func(string) []string
	lockName    string
	lock        string
	packageName string
}

func npmPrefixCase() selectedProjectCase {
	return selectedProjectCase{
		name: "npm prefix", manager: npmMgr(),
		args:        func(dir string) []string { return []string{"ci", "--prefix", dir} },
		lockName:    "package-lock.json",
		lock:        `{"packages":{"node_modules/react":{"version":"18.2.0"}}}`,
		packageName: "react",
	}
}

func bunCWDCase() selectedProjectCase {
	return selectedProjectCase{
		name: "bun cwd", manager: bunMgr(),
		args:        func(dir string) []string { return []string{"install", "--cwd", dir} },
		lockName:    "bun.lock",
		lock:        "{\n  \"packages\": {\n    \"react\": [\"react@18.2.0\", {}],\n  },\n}\n",
		packageName: "react",
	}
}

func pnpmDirCase() selectedProjectCase {
	return selectedProjectCase{
		name: "pnpm dir", manager: pnpmMgr(),
		args:        func(dir string) []string { return []string{"install", "--dir", dir} },
		lockName:    "pnpm-lock.yaml",
		lock:        "packages:\n  react@18.2.0:\n    resolution: {integrity: sha512-abc}\n",
		packageName: "react",
	}
}

func uvProjectCase() selectedProjectCase {
	return selectedProjectCase{
		name: "uv project", manager: uvMgr(),
		args:        func(dir string) []string { return []string{"sync", "--project", dir} },
		lockName:    "uv.lock",
		lock:        "[[package]]\nname = \"requests\"\nversion = \"2.32.0\"\n",
		packageName: "requests",
	}
}

func poetryProjectCase() selectedProjectCase {
	return selectedProjectCase{
		name: "poetry project", manager: poetryMgr(),
		args:        func(dir string) []string { return []string{"install", "-P", dir} },
		lockName:    "poetry.lock",
		lock:        "[[package]]\nname = \"requests\"\nversion = \"2.32.0\"\n",
		packageName: "requests",
	}
}

func npmProjectCases() []selectedProjectCase {
	return []selectedProjectCase{npmPrefixCase(), bunCWDCase(), pnpmDirCase()}
}

func pythonProjectCases() []selectedProjectCase {
	return []selectedProjectCase{uvProjectCase(), poetryProjectCase()}
}

type cargoCommandCase struct {
	args        []string
	want        []string
	intercepted bool
}

func cargoInstallCases() []cargoCommandCase {
	return []cargoCommandCase{
		{args: []string{"fetch", "--locked"}, intercepted: true},
		{args: []string{"--color", "always", "fetch", "--locked"}, intercepted: true},
		{args: []string{"update"}, intercepted: true},
		{args: []string{"update", "serde", "--precise", "1.0.217"}, want: []string{"serde@1.0.217"}, intercepted: true},
		{args: []string{"update", "serde", "--precise", "abc123"}, intercepted: true},
		{args: []string{"add", "serde@1.0.217"}, want: []string{"serde@^1.0.217"}, intercepted: true},
		{args: []string{"+nightly", "add", "serde@1.0.217"}, want: []string{"serde@^1.0.217"}, intercepted: true},
		{args: []string{"add", "--git", "https://example.com/repo", "custom"}, intercepted: true},
		{args: []string{"install", "ripgrep", "--version", "14.1.1"}, want: []string{"ripgrep@14.1.1"}, intercepted: true},
		{args: []string{"install", "ripgrep@14.1.1"}, want: []string{"ripgrep@14.1.1"}, intercepted: true},
		{args: []string{"install", "ripgrep", "cargo-edit", "--version", "14.1.1"}, want: []string{"ripgrep@14.1.1", "cargo-edit@14.1.1"}, intercepted: true},
		{args: []string{"install", "--registry", "internal", "tool"}, intercepted: true},
		{args: []string{"install", "--registry", "crates-io", "tool"}, want: []string{"tool"}, intercepted: true},
	}
}

func cargoPassthroughCases() []cargoCommandCase {
	return []cargoCommandCase{
		{args: []string{"install", "--list"}, intercepted: false},
		{args: []string{"add", "--help"}, intercepted: false},
		{args: []string{"--help", "update"}, intercepted: false},
		{args: []string{"--explain", "update"}, intercepted: false},
		{args: []string{"fetch", "-h"}, intercepted: false},
	}
}

func assertSkippedGoBranch(t *testing.T, r scanResult, c cache.Cache) {
	t.Helper()
	unexpectedError := !errors.Is(r.err, errMissingVersion) || r.cacheable
	if unexpectedError {
		t.Errorf("expected floating Go branch result to be non-cacheable skip, got %+v", r)
	}
	if cache.Hit(c, cache.Key("Go", "golang.org/x/tools/gopls", "master")) {
		t.Error("expected floating Go branch not to be cached as an exact version")
	}
}
