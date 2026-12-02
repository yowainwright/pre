package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBrewVersionSuccess(t *testing.T) {
	orig := runCmd
	var requested []string
	runCmd = func(name string, args ...string) ([]byte, error) {
		requested = args
		return []byte(`{"formulae":[{"versions":{"stable":"1.25.0"}}]}`), nil
	}
	defer func() { runCmd = orig }()

	ver, err := brewVersion("nginx")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "1.25.0" {
		t.Errorf("expected '1.25.0', got %q", ver)
	}
	wantArgs := []string{"info", "--json=v2", "--", "nginx"}
	if !slices.Equal(requested, wantArgs) {
		t.Errorf("expected safe brew arguments %v, got %v", wantArgs, requested)
	}
}

func TestBrewVersionCask(t *testing.T) {
	orig := runCmd
	runCmd = func(string, ...string) ([]byte, error) {
		return []byte(`{"formulae":[],"casks":[{"version":"1.2.3"}]}`), nil
	}
	defer func() { runCmd = orig }()

	ver, err := brewVersion("example")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "1.2.3" {
		t.Errorf("expected cask version 1.2.3, got %q", ver)
	}
}

func TestBrewVersionExecError(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return nil, errors.New("command not found")
	}
	defer func() { runCmd = orig }()

	_, err := brewVersion("nginx")
	if err == nil {
		t.Error("expected error")
	}
}

func TestBrewVersionIncludesStderr(t *testing.T) {
	const diagnostic = "Error: Refusing to load formula openai/tools/orchard from untrusted tap openai/tools."
	path := writeBrewVersionFixture(t, "1.0.0")
	script := "#!/bin/sh\nprintf '%s\\n' '" + diagnostic + "' >&2\nexit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRE_EXEC_MANAGER", "brew")
	t.Setenv("PRE_EXEC_PATH", path)
	_, err := brewVersion("orchard")
	if err == nil {
		t.Fatal("expected the failed metadata lookup to return an error")
	}
	if !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("expected Homebrew diagnostic %q in error, got %q", diagnostic, err)
	}
}

func TestBrewVersionInvalidJSON(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return []byte("not json"), nil
	}
	defer func() { runCmd = orig }()

	_, err := brewVersion("nginx")
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestBrewVersionEmptyFormulae(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return []byte(`{"formulae":[]}`), nil
	}
	defer func() { runCmd = orig }()

	_, err := brewVersion("nginx")
	if err == nil {
		t.Error("expected error for empty formulae")
	}
}

func TestBrewUpgradePackages(t *testing.T) {
	const wantError = false
	body := `{"formulae":[{"name":"openssl@3","current_version":"3.5.9_1"},{"name":"pinned","pinned":true}],"casks":[{"name":"firefox","current_version":"143.0"}]}`
	want := []string{"openssl@3@@3.5.9_1", "firefox@@143.0"}
	assertBrewUpgradePackages(t, body, want, wantError)
}

func TestBrewUpgradePackagesEmpty(t *testing.T) {
	const wantError = false
	assertBrewUpgradePackages(t, `{"formulae":[],"casks":[]}`, nil, wantError)
}

func TestBrewUpgradePackagesRejectIncompleteTargets(t *testing.T) {
	const wantError = true
	bodies := []string{
		`invalid`, `null`, `{}`, `{"formulae":[]}`, `{"formulae":[],"casks":null}`,
		`{"formulae":[{}],"casks":[]}`,
		`{"formulae":[{"name":"wget"}],"casks":[]}`,
		`{"formulae":[{"current_version":"1.0"}],"casks":[]}`,
		`{"formulae":[{"name":"wget","current_version":"HEAD-123"}],"casks":[]}`,
		`{"formulae":[],"casks":[{"name":"firefox","current_version":"latest"}]}`,
	}
	for _, body := range bodies {
		t.Run(body, func(t *testing.T) { assertBrewUpgradePackages(t, body, nil, wantError) })
	}
}

func assertBrewUpgradePackages(t *testing.T, body string, want []string, wantError bool) {
	t.Helper()
	original := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		if name != "brew" {
			t.Fatalf("unexpected executable: %s", name)
		}
		return brewUpgradeFixtureResponse(t, body, args)
	}
	t.Cleanup(func() { runCmd = original })
	got, err := BrewUpgradePackages(nil)
	if (err != nil) != wantError {
		t.Fatalf("unexpected discovery error: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("upgrade packages = %v, want %v", got, want)
	}
}

func brewUpgradeFixtureResponse(t *testing.T, body string, args []string) ([]byte, error) {
	t.Helper()
	if slices.Equal(args, []string{"outdated", "--json=v2"}) {
		return []byte(body), nil
	}
	if len(args) != 5 {
		t.Fatalf("unexpected resolution arguments: %v", args)
	}
	if !slices.Equal(args[:2], []string{"ruby", "-e"}) {
		t.Fatalf("expected native Homebrew formula resolution: %v", args)
	}
	var info brewUpgradeInfo
	if err := json.Unmarshal([]byte(body), &info); err != nil {
		t.Fatal(err)
	}
	info.Formulae = slices.DeleteFunc(info.Formulae, func(pkg brewUpgradePackage) bool { return pkg.Pinned })
	return json.Marshal(info)
}

func TestBrewUpgradePackagesResolvesAlias(t *testing.T) {
	output := `{"formulae":[{"name":"replacement@3","current_version":"3.0.0_1"}],"casks":[]}`
	stubBrewUpgradeResolver(t, output, nil)
	got, err := BrewUpgradePackages(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"replacement@3@@3.0.0_1"}) {
		t.Fatalf("expected resolved alias target, got %v", got)
	}
}

func TestBrewUpgradeFormulaResolutionFailsClosed(t *testing.T) {
	outputs := []string{
		`invalid`, `{}`, `{"formulae":[]}`,
		`{"formulae":[{"name":"replacement"}]}`,
		`{"formulae":[{"current_version":"3.0.0"}]}`,
		`{"formulae":[{"name":"replacement","current_version":"HEAD-123"}]}`,
		`{"formulae":[{"name":"replacement","current_version":"latest"}]}`,
		`{"formulae":[{"name":"replacement","current_version":"3.0.0","pinned":true}]}`,
		`{"formulae":[{},{}]}`,
	}
	for _, output := range outputs {
		t.Run(output, func(t *testing.T) {
			stubBrewUpgradeResolver(t, output, nil)
			if _, err := BrewUpgradePackages(nil); err == nil {
				t.Fatal("expected incomplete formula resolution to block upgrade")
			}
		})
	}
}

func TestBrewUpgradeFormulaResolverCommandFailure(t *testing.T) {
	want := errors.New("resolver unavailable")
	stubBrewUpgradeResolver(t, "", want)
	_, err := BrewUpgradePackages(nil)
	if !errors.Is(err, want) {
		t.Fatalf("resolution error = %v, want %v", err, want)
	}
}

func TestBrewUpgradeFormulaAmbiguousVersionsBlock(t *testing.T) {
	for _, version := range []string{"3.0@@1", "@3.0.0"} {
		t.Run(version, func(t *testing.T) {
			output := fmt.Sprintf(`{"formulae":[{"name":"replacement","current_version":%q}]}`, version)
			stubBrewUpgradeResolver(t, output, nil)
			if _, err := BrewUpgradePackages(nil); err == nil {
				t.Fatal("expected ambiguous formula identity to block upgrade")
			}
		})
	}
}

func TestBrewRubyEnvironmentIsScoped(t *testing.T) {
	t.Setenv("HOMEBREW_DEV_CMD_RUN", "0")
	t.Setenv("HOMEBREW_DEVELOPER", "0")
	env := versionCommandEnvironment("brew", []string{"ruby"})
	if !slices.Contains(env, "HOMEBREW_DEV_CMD_RUN=1") {
		t.Fatal("expected child-only suppression of persistent developer configuration")
	}
	if !slices.Contains(env, "HOMEBREW_DEVELOPER=0") {
		t.Fatal("expected developer mode to remain unchanged")
	}
	if os.Getenv("HOMEBREW_DEV_CMD_RUN") != "0" {
		t.Fatal("child environment override leaked into the parent")
	}
}

func TestVersionCommandEnvironmentPreservesOtherCommands(t *testing.T) {
	commands := [][]string{{"brew"}, {"brew", "outdated"}, {"npm", "ruby"}}
	for _, command := range commands {
		if env := versionCommandEnvironment(command[0], command[1:]); env != nil {
			t.Fatalf("unexpected environment override for %v", command)
		}
	}
}

func stubBrewUpgradeResolver(t *testing.T, output string, resolverError error) {
	t.Helper()
	original := runCmd
	runCmd = func(_ string, args ...string) ([]byte, error) {
		if args[0] == "outdated" {
			return []byte(`{"formulae":[{"name":"original","current_version":"1.0.0"}],"casks":[]}`), nil
		}
		return []byte(output), resolverError
	}
	t.Cleanup(func() { runCmd = original })
}

func TestBrewUpgradePackagesCommandFailure(t *testing.T) {
	original := runCmd
	want := errors.New("brew unavailable")
	runCmd = func(string, ...string) ([]byte, error) { return nil, want }
	t.Cleanup(func() { runCmd = original })
	_, err := BrewUpgradePackages(nil)
	if !errors.Is(err, want) {
		t.Fatalf("discovery error = %v, want %v", err, want)
	}
}

func TestBrewUpgradePackagesPreservesSelection(t *testing.T) {
	original := runCmd
	selection := []string{"--cask", "--greedy", "--greedy-latest", "--greedy-auto-updates", "--fetch-HEAD"}
	want := append([]string{"outdated", "--json=v2"}, selection...)
	runCmd = func(_ string, args ...string) ([]byte, error) {
		if !slices.Equal(args, want) {
			t.Fatalf("discovery arguments = %v, want %v", args, want)
		}
		return []byte(`{"formulae":[],"casks":[]}`), nil
	}
	t.Cleanup(func() { runCmd = original })
	args := append(selection, "--verbose", "--no-ask", "--dry-run")
	if _, err := BrewUpgradePackages(args); err != nil {
		t.Fatal(err)
	}
}

func TestBrewUpgradeOptionsRejectUnknownSelection(t *testing.T) {
	_, err := brewUpgradeOptions([]string{"--unknown-selection"})
	if err == nil {
		t.Fatal("expected unsupported selection to block discovery")
	}
}

func TestNpmVersionSuccess(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return []byte("18.0.0\n"), nil
	}
	defer func() { runCmd = orig }()

	ver, err := npmVersion("react")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "18.0.0" {
		t.Errorf("expected '18.0.0', got %q", ver)
	}
}

func TestNpmVersionSelectsHighestMatchingVersion(t *testing.T) {
	orig := runCmd
	var requested []string
	runCmd = func(_ string, args ...string) ([]byte, error) {
		requested = args
		return []byte(`["1.0.0","1.9.0"]`), nil
	}
	defer func() { runCmd = orig }()

	ver, err := npmVersion("example@^1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantArgs := []string{"view", "--json", "--", "example@^1", "version"}
	unexpectedVer := ver != "1.9.0" || !slices.Equal(requested, wantArgs)
	if unexpectedVer {
		t.Errorf("expected range query to resolve 1.9.0, got version=%q args=%v", ver, requested)
	}
}

func TestNpmVersionError(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return nil, errors.New("npm not found")
	}
	defer func() { runCmd = orig }()

	_, err := npmVersion("react")
	if err == nil {
		t.Error("expected error")
	}
}

func TestNpmVersionEmpty(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return []byte("\n"), nil
	}
	defer func() { runCmd = orig }()

	_, err := npmVersion("react")
	if err == nil {
		t.Error("expected error for empty version")
	}
}

func TestNpmVersionEmptyJSONList(t *testing.T) {
	orig := runCmd
	runCmd = func(string, ...string) ([]byte, error) {
		return []byte(`[]`), nil
	}
	defer func() { runCmd = orig }()

	if _, err := npmVersion("example@^1"); err == nil {
		t.Error("expected error for an empty version list")
	}
}

func TestGoVersionSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"Version":"v1.2.3"}`)
	}))
	defer srv.Close()

	origBase := goProxyBase
	goProxyBase = srv.URL
	defer func() { goProxyBase = origBase }()

	ver, err := goVersion("github.com/foo/bar")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "v1.2.3" {
		t.Errorf("expected 'v1.2.3', got %q", ver)
	}
}

func TestGoVersionEscapesUppercaseModulePath(t *testing.T) {
	requestedPath := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.Path
		fmt.Fprintln(w, `{"Version":"v1.2.3"}`)
	}))
	defer srv.Close()
	origBase := goProxyBase
	goProxyBase = srv.URL
	defer func() { goProxyBase = origBase }()

	_, err := goVersion("github.com/Azure/example")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantPath := "/github.com/!azure/example/@latest"
	if requestedPath != wantPath {
		t.Errorf("expected %q, got %q", wantPath, requestedPath)
	}
}

func TestGoVersionHTTPError(t *testing.T) {
	origBase := goProxyBase
	goProxyBase = "http://invalid.local.invalid"
	defer func() { goProxyBase = origBase }()

	_, err := goVersion("github.com/foo/bar")
	if err == nil {
		t.Error("expected error for invalid URL")
	}
}

func TestGoVersionInvalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "not json")
	}))
	defer srv.Close()

	origBase := goProxyBase
	goProxyBase = srv.URL
	defer func() { goProxyBase = origBase }()

	_, err := goVersion("github.com/foo/bar")
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestGoVersionStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer srv.Close()

	origBase := goProxyBase
	goProxyBase = srv.URL
	defer func() { goProxyBase = origBase }()

	_, err := goVersion("github.com/foo/bar")
	if err == nil {
		t.Error("expected error for non-2xx status")
	}
}

func TestGoVersionEmptyVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{}`)
	}))
	defer srv.Close()

	origBase := goProxyBase
	goProxyBase = srv.URL
	defer func() { goProxyBase = origBase }()

	_, err := goVersion("github.com/foo/bar")
	if err == nil {
		t.Error("expected error for empty version")
	}
}

func TestPypiVersionSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"info":{"version":"2.28.0"}}`)
	}))
	defer srv.Close()

	origBase := pypiBase
	pypiBase = srv.URL
	defer func() { pypiBase = origBase }()

	ver, err := pypiVersion("requests")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "2.28.0" {
		t.Errorf("expected '2.28.0', got %q", ver)
	}
}

func TestPypiVersionHTTPError(t *testing.T) {
	origBase := pypiBase
	pypiBase = "http://invalid.local.invalid"
	defer func() { pypiBase = origBase }()

	_, err := pypiVersion("requests")
	if err == nil {
		t.Error("expected error for invalid URL")
	}
}

func TestPypiVersionInvalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "not json")
	}))
	defer srv.Close()

	origBase := pypiBase
	pypiBase = srv.URL
	defer func() { pypiBase = origBase }()

	_, err := pypiVersion("requests")
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestPypiVersionStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	origBase := pypiBase
	pypiBase = srv.URL
	defer func() { pypiBase = origBase }()

	_, err := pypiVersion("requests")
	if err == nil {
		t.Error("expected error for non-2xx status")
	}
}

func TestPypiVersionEmptyVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"info":{}}`)
	}))
	defer srv.Close()

	origBase := pypiBase
	pypiBase = srv.URL
	defer func() { pypiBase = origBase }()

	_, err := pypiVersion("requests")
	if err == nil {
		t.Error("expected error for empty version")
	}
}

func TestCrateVersionSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/crates/serde" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("User-Agent") == "" {
			t.Error("expected User-Agent header")
		}
		fmt.Fprintln(w, `{
			"crate":{"max_stable_version":"1.0.218","max_version":"1.0.219-alpha.1"},
			"versions":[
				{"num":"1.0.218","yanked":true},
				{"num":"1.0.217","yanked":false},
				{"num":"1.0.219-alpha.1","yanked":false}
			]
		}`)
	}))
	defer srv.Close()

	origBase := cratesBase
	cratesBase = srv.URL
	defer func() { cratesBase = origBase }()

	ver, err := crateVersion("serde")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "1.0.217" {
		t.Errorf("expected '1.0.217', got %q", ver)
	}
}

func TestCrateVersionRequirement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `{
			"crate":{"max_stable_version":"2.0.0"},
			"versions":[
				{"num":"2.0.0","yanked":false},
				{"num":"1.8.0","yanked":false},
				{"num":"1.9.0","yanked":true}
			]
		}`)
	}))
	defer srv.Close()

	origBase := cratesBase
	cratesBase = srv.URL
	defer func() { cratesBase = origBase }()

	ver, err := crateVersion("example@^1.0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "1.8.0" {
		t.Errorf("expected '1.8.0', got %q", ver)
	}
}

func TestCrateVersionRejectsInvalidName(t *testing.T) {
	for _, name := range []string{"../serde", "1serde"} {
		if _, err := crateVersion(name); err == nil {
			t.Errorf("expected invalid crate name error for %q", name)
		}
	}
}

func TestCrateVersionNoMatchingRequirement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `{"crate":{"max_stable_version":"2.0.0"},"versions":[{"num":"2.0.0"}]}`)
	}))
	defer srv.Close()

	origBase := cratesBase
	cratesBase = srv.URL
	defer func() { cratesBase = origBase }()

	if _, err := crateVersion("example@^1.0"); err == nil {
		t.Error("expected no matching version error")
	}
}

func TestCrateVersionRejectsUnverifiableMaximum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `{"crate":{"max_stable_version":"1.0.218"}}`)
	}))
	defer srv.Close()

	origBase := cratesBase
	cratesBase = srv.URL
	defer func() { cratesBase = origBase }()

	if _, err := crateVersion("serde"); err == nil {
		t.Error("expected unverifiable maximum version error")
	}
}

func TestResolveVersionHomebrew(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return []byte(`{"formulae":[{"versions":{"stable":"1.25.0"}}]}`), nil
	}
	defer func() { runCmd = orig }()

	mgr := &Manager{Name: "brew", Ecosystem: "Homebrew", InstallCmds: []string{"install"}}
	ver, err := ResolveVersion(mgr, "nginx")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "1.25.0" {
		t.Errorf("expected '1.25.0', got %q", ver)
	}
}

func TestResolveVersionNpm(t *testing.T) {
	orig := runCmd
	runCmd = func(name string, args ...string) ([]byte, error) {
		return []byte("18.0.0\n"), nil
	}
	defer func() { runCmd = orig }()

	mgr := &Manager{Name: "npm", Ecosystem: "npm", InstallCmds: []string{"install"}}
	ver, err := ResolveVersion(mgr, "react")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "18.0.0" {
		t.Errorf("expected '18.0.0', got %q", ver)
	}
}

func TestResolveVersionGo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"Version":"v1.2.3"}`)
	}))
	defer srv.Close()

	origBase := goProxyBase
	goProxyBase = srv.URL
	defer func() { goProxyBase = origBase }()

	mgr := &Manager{Name: "go", Ecosystem: "Go", InstallCmds: []string{"get"}}
	ver, err := ResolveVersion(mgr, "github.com/foo/bar")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "v1.2.3" {
		t.Errorf("expected 'v1.2.3', got %q", ver)
	}
}

func TestResolveVersionPyPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"info":{"version":"2.28.0"}}`)
	}))
	defer srv.Close()

	origBase := pypiBase
	pypiBase = srv.URL
	defer func() { pypiBase = origBase }()

	mgr := &Manager{Name: "pip", Ecosystem: "PyPI", InstallCmds: []string{"install"}}
	ver, err := ResolveVersion(mgr, "requests")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "2.28.0" {
		t.Errorf("expected '2.28.0', got %q", ver)
	}
}

func TestRunCmdDefault(t *testing.T) {
	out, err := runCmd("echo", "hello")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) == 0 {
		t.Error("expected non-empty output from echo")
	}
}

func TestBrewVersionAliasExecutable(t *testing.T) {
	defaultPath := writeBrewVersionFixture(t, "1.0.0")
	aliasPath := writeBrewVersionFixture(t, "2.0.0")
	t.Setenv("PATH", filepath.Dir(defaultPath))
	tests := []struct{ name, manager, path, want string }{
		{"default", "", "", "1.0.0"},
		{"alias", "brew", aliasPath, "2.0.0"},
		{"other manager", "npm", aliasPath, "1.0.0"},
		{"empty alias path", "brew", "", ""},
		{"different executable", "brew", defaultPath + "-other", ""},
		{"missing executable", "brew", filepath.Join(t.TempDir(), "brew"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkBrewAliasVersion(t, tt.manager, tt.path, tt.want)
		})
	}
}

func checkBrewAliasVersion(t *testing.T, managerName, path, want string) {
	t.Helper()
	t.Setenv("PRE_EXEC_MANAGER", managerName)
	t.Setenv("PRE_EXEC_PATH", path)
	version, err := brewVersion("example-package")
	if want == "" {
		if err == nil {
			t.Fatalf("expected alias target error, got version %q", version)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if version != want {
		t.Fatalf("expected version %q, got %q", want, version)
	}
}

func writeBrewVersionFixture(t *testing.T, version string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin with spaces")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "brew")
	data := fmt.Sprintf(`{"formulae":[{"versions":{"stable":%q}}]}`, version)
	content := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '%s'\n", data)
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveVersionUnknownEcosystem(t *testing.T) {
	mgr := &Manager{Name: "custom", Ecosystem: "Custom", InstallCmds: []string{"install"}}
	ver, err := ResolveVersion(mgr, "somepkg")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ver != "" {
		t.Errorf("expected empty version, got %q", ver)
	}
}
