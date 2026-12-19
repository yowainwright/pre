package manager

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const npmRegistryHost = "registry.npmjs.org"

var npmLockedVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

func ValidateManifest(mgr *Manager, dir string, args ...string) error {
	if mgr == nil {
		return errors.New("package manager is required")
	}
	switch mgr.Ecosystem {
	case "npm":
		return validateNPMProject(mgr.Name, dir, args)
	case "Go":
		return validateTextFiles(dir, "go.sum", "go.mod")
	case "PyPI":
		return validatePythonProject(mgr.Name, dir)
	case "Homebrew":
		return validateHomebrewProject(dir)
	case "crates.io":
		return validateCargoProject(dir)
	default:
		return nil
	}
}

func validateNPMProject(name, dir string, args []string) error {
	err := validateNPMProjectFiles(name, dir)
	if err != nil {
		return err
	}
	if name != "npm" {
		return nil
	}
	return validateNPMLockConsistency(dir, args)
}

func validateNPMProjectFiles(name, dir string) error {
	var err error
	switch name {
	case "npm":
		err = validatePackageLock(filepath.Join(dir, npmPackageLockFilename))
	case "bun":
		return validateBunProject(dir)
	case "pnpm":
		err = validateTextFiles(dir, "pnpm-lock.yaml")
	default:
		err = validateAllNPMLocks(dir)
	}
	if err != nil {
		return err
	}
	return validatePackageJSON(filepath.Join(dir, "package.json"), nil)
}

func validateNPMLockConsistency(dir string, args []string) error {
	_, shrinkwrap, err := readOptionalProjectFile(filepath.Join(dir, "npm-shrinkwrap.json"))
	if err != nil {
		return err
	}
	if shrinkwrap {
		return errors.New("npm-shrinkwrap.json overrides package-lock.json and cannot be scanned")
	}
	for _, name := range []string{"package.json", npmPackageLockFilename} {
		_, exists, err := readOptionalProjectFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
	}
	return checkNPMLockConsistency(dir, args)
}

func checkNPMLockConsistency(dir string, args []string) error {
	if err := validateNPMOptionalLock(dir); err != nil {
		return err
	}
	return runNPMLockCheck(dir, args)
}

func validateNPMOptionalLock(dir string) error {
	manifestData, _, err := readOptionalProjectFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return err
	}
	lockfile, _, err := readOptionalProjectFile(filepath.Join(dir, npmPackageLockFilename))
	if err != nil {
		return err
	}
	var manifest npmPackageManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return fmt.Errorf("parse package.json optional dependencies: %w", err)
	}
	return validateNPMOptionalDeclarations(dir, manifest, lockfile)
}

func validateNPMOptionalDeclarations(dir string, manifest npmPackageManifest, lockData []byte) error {
	var lockfile struct {
		LockfileVersion int                           `json:"lockfileVersion"`
		Packages        map[string]npmPackageManifest `json:"packages"`
	}
	if err := json.Unmarshal(lockData, &lockfile); err != nil {
		return fmt.Errorf("parse package-lock.json optional dependencies: %w", err)
	}
	if lockfile.LockfileVersion == 1 {
		return validateNPMLegacyOptionalLock(dir, manifest.OptionalDependencies)
	}
	locked := lockfile.Packages[""].OptionalDependencies
	// Offline npm ci can silently drop unresolved optional dependencies.
	matches := maps.Equal(manifest.OptionalDependencies, locked)
	if !matches {
		return errors.New("package.json optionalDependencies differ from package-lock.json; refresh the lockfile before installing")
	}
	return nil
}

func validateNPMLegacyOptionalLock(dir string, requirements map[string]string) error {
	if len(requirements) == 0 {
		return nil
	}
	names := make([]string, 0, len(requirements))
	for name := range requirements {
		names = append(names, name)
	}
	slices.Sort(names)
	projectDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	args := []string{"ls", "--prefix", projectDir, "--package-lock-only", "--json", "--all", "--depth=Infinity", "--include=prod", "--include=dev", "--include=optional", "--omit=peer", "--global=false", "--link=false", "--ignore-scripts", "--offline"}
	output, err := runCmd("npm", args...)
	if err != nil {
		return fmt.Errorf("validate legacy package-lock.json optional dependencies: %w", err)
	}
	return validateNPMLegacyOptionalResult(output, names)
}

func validateNPMLegacyOptionalResult(output []byte, names []string) error {
	var result struct {
		Dependencies map[string]struct {
			Version string `json:"version"`
			Invalid string `json:"invalid"`
			Missing bool   `json:"missing"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return fmt.Errorf("read legacy package-lock.json validation: %w", err)
	}
	for _, name := range names {
		entry := result.Dependencies[name]
		invalid := entry.Version == "" || entry.Invalid != "" || entry.Missing
		if invalid {
			return fmt.Errorf("cannot validate optional dependency %s in legacy package-lock.json; refresh the lockfile before installing", name)
		}
	}
	return nil
}

func runNPMLockCheck(dir string, args []string) error {
	projectDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	options, err := npmLockOptions(args)
	if err != nil {
		return err
	}
	command := append([]string{"ci"}, options...)
	command = append(command, "--prefix", projectDir, "--dry-run", "--ignore-scripts", "--no-audit", "--no-fund", "--offline")
	_, err = runCmd("npm", command...)
	if err != nil {
		return fmt.Errorf("validate package-lock.json against package.json with npm ci: %w", err)
	}
	return nil
}

func npmLockOptions(args []string) ([]string, error) {
	var options []string
	for index := 0; index < len(args); index++ {
		isTerminator := strings.HasPrefix(args[index], "--") && strings.Trim(args[index], "-") == ""
		if isTerminator {
			break
		}
		option, consumed, err := npmLockOption(args, index)
		if err != nil {
			return nil, err
		}
		if option != "" {
			options = append(options, option)
		}
		if consumed {
			index++
		}
	}
	return options, nil
}

func npmLockOption(args []string, index int) (string, bool, error) {
	flag, value, inline := strings.Cut(args[index], "=")
	flag = npmLockOptionName(flag)
	known, needsValue := npmLockOptionKind(flag)
	if !known {
		return "", false, nil
	}
	if inline {
		consumed := false
		return npmLockOptionResult(flag, value, consumed, needsValue)
	}
	value, consumed, err := npmLockOptionValue(args, index, needsValue)
	if err != nil {
		return "", false, err
	}
	return npmLockOptionResult(flag, value, consumed, needsValue)
}

func npmLockOptionResult(flag, value string, consumed, needsValue bool) (string, bool, error) {
	valid := value != "" && !strings.HasPrefix(value, "-")
	if !needsValue {
		valid = value == "true" || value == "false"
	}
	if !valid {
		return "", false, fmt.Errorf("%s has an invalid value for lockfile validation", flag)
	}
	option := flag + "=" + value
	return option, consumed, nil
}

func npmLockOptionName(flag string) string {
	switch flag {
	case "-f":
		return "--force"
	case "-w":
		return "--workspace"
	default:
		return flag
	}
}

func npmLockOptionValue(args []string, index int, needsValue bool) (string, bool, error) {
	if index+1 < len(args) {
		value := args[index+1]
		isBoolean := value == "true" || value == "false"
		isValue := !strings.HasPrefix(value, "-") && (needsValue || isBoolean)
		if isValue {
			return value, true, nil
		}
	}
	if needsValue {
		return "", false, fmt.Errorf("%s requires a value for lockfile validation", args[index])
	}
	return "true", false, nil
}

func npmLockOptionKind(flag string) (bool, bool) {
	valueFlags := []string{"--install-strategy", "--omit", "--include", "--only", "--also", "--cpu", "--os", "--libc", "--before", "--workspace"}
	if slices.Contains(valueFlags, flag) {
		return true, true
	}
	positive := "--" + strings.TrimPrefix(flag, "--no-")
	if strings.HasPrefix(flag, "--no-") {
		flag = positive
	}
	booleanFlags := []string{
		"--legacy-peer-deps", "--strict-peer-deps", "--install-links", "--legacy-bundling", "--global-style",
		"--prefer-dedupe", "--force", "--engine-strict", "--production", "--prod", "--workspaces", "--include-workspace-root",
	}
	return slices.Contains(booleanFlags, flag), false
}

func validateAllNPMLocks(dir string) error {
	if err := validatePackageLock(filepath.Join(dir, npmPackageLockFilename)); err != nil {
		return err
	}
	if _, err := validateBunLock(filepath.Join(dir, "bun.lock")); err != nil {
		return err
	}
	return validateTextFiles(dir, "pnpm-lock.yaml")
}

func validatePackageLock(path string) error {
	lockfile, err := readPackageLock(path)
	lockUnavailable := err != nil || lockfile == nil
	if lockUnavailable {
		return err
	}
	if err := lockfile.validatePackages(path); err != nil {
		return err
	}
	return lockfile.validateDependencies(lockfile.Dependencies, "", path, 0)
}

func readPackageLock(path string) (*packageLock, error) {
	data, exists, err := readOptionalProjectFile(path)
	fileUnavailable := err != nil || !exists
	if fileUnavailable {
		return nil, err
	}
	var lockfile *packageLock
	if err := json.Unmarshal(data, &lockfile); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if lockfile == nil {
		return nil, fmt.Errorf("parse %s: expected JSON object", path)
	}
	return lockfile, nil
}

func (lock *packageLock) validatePackages(path string) error {
	aliases := lock.declaredAliases()
	for packagePath, entry := range lock.Packages {
		if packagePath == "" {
			continue
		}
		name := packageLockPackageName(packagePath)
		identityMismatch := entry.Name != "" && entry.Name != name
		if identityMismatch {
			if !entry.matchesAlias(aliases[packagePath]) {
				return fmt.Errorf("package identity mismatch for %q in %s", name, path)
			}
			continue
		}
		if err := validatePackageLockSource(name, entry.Version, entry.Resolved, entry.Link, path); err != nil {
			return err
		}
	}
	return nil
}

func (lock *packageLock) declaredAliases() map[string]string {
	aliases := make(map[string]string)
	for parent, pkg := range lock.Packages {
		skip := parent == "" || pkg.Version == ""
		if skip {
			continue
		}
		lock.recordAliases(aliases, parent, pkg.Dependencies)
		lock.recordAliases(aliases, parent, pkg.OptionalDependencies)
	}
	return aliases
}

func (lock *packageLock) recordAliases(aliases map[string]string, parent string, deps map[string]string) {
	for alias, spec := range deps {
		target, ok := strings.CutPrefix(spec, "npm:")
		if !ok {
			continue
		}
		name, requirement := parseAtSeparator(target)
		location := lock.dependencyPath(parent, alias)
		previous, declared := aliases[location]
		conflict := declared && previous != name
		invalid := conflict || !IsSupportedNPMRegistrySpec(requirement)
		if invalid {
			name = ""
		}
		aliases[location] = name
	}
}

// npm may hoist a dependency to any ancestor's node_modules directory.
func (lock *packageLock) dependencyPath(parent, name string) string {
	for {
		location := parent + "/node_modules/" + name
		if _, exists := lock.Packages[location]; exists {
			return location
		}
		index := strings.LastIndex(parent, "/node_modules/")
		if index < 0 {
			return "node_modules/" + name
		}
		parent = parent[:index]
	}
}

func (entry packageLockEntry) matchesAlias(target string) bool {
	invalid := entry.Link || target != entry.Name || !npmLockedVersion.MatchString(entry.Version)
	if invalid {
		return false
	}
	tarball := filepath.Base(target) + "-" + entry.Version + ".tgz"
	expected := "/" + target + "/-/" + tarball
	return npmRegistryPath(entry.Resolved) == expected
}

func (lock *packageLock) validateDependencies(dependencies map[string]packageLockDependency, parent, path string, depth int) error {
	depthExceeded := depth >= maxPackageLockDependencyDepth && len(dependencies) > 0
	if depthExceeded {
		return fmt.Errorf("package dependency depth exceeds %d in %s", maxPackageLockDependencyDepth, path)
	}
	for name, dependency := range dependencies {
		location := parent + "node_modules/" + name
		if err := lock.validateDependency(name, location, dependency, path); err != nil {
			return err
		}
		if err := lock.validateDependencies(dependency.Dependencies, location+"/", path, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (lock *packageLock) validateDependency(name, location string, dep packageLockDependency, path string) error {
	identityMismatch := dep.Name != "" && dep.Name != name
	if identityMismatch {
		return fmt.Errorf("package identity mismatch for %q in %s", name, path)
	}
	// A v2 lock repeats the validated packages entry as npm:name@version.
	entry := lock.Packages[location]
	alias := entry.Name != "" && entry.Name != name
	legacyAlias := lock.LockfileVersion == 2 && alias
	if legacyAlias {
		expected := "npm:" + entry.Name + "@" + entry.Version
		mismatch := dep.Version != expected || dep.Resolved != entry.Resolved
		if mismatch {
			return fmt.Errorf("package identity mismatch for %q in %s", name, path)
		}
		return nil
	}
	const linked = false
	return validatePackageLockSource(name, dep.Version, dep.Resolved, linked, path)
}

func validatePackageLockSource(name, version, resolved string, link bool, path string) error {
	hasUnsupportedVersion := version != "" && !IsSupportedNPMRegistrySpec(strings.TrimSpace(version))
	hasUnsupportedSource := resolved != "" && !isNPMRegistryURL(resolved, name)
	unsupportedSource := link || hasUnsupportedVersion || hasUnsupportedSource
	if unsupportedSource {
		return fmt.Errorf("unsupported npm lockfile source for %q in %s", name, path)
	}
	return nil
}

func isNPMRegistryURL(value, name string) bool {
	prefix := "/" + name + "/-/"
	return strings.HasPrefix(npmRegistryPath(value), prefix)
}

func npmRegistryPath(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	hasRegistryHost := strings.EqualFold(parsed.Hostname(), npmRegistryHost) && parsed.Port() == ""
	hasSecureURL := parsed.Scheme == "https" && parsed.User == nil
	supported := hasSecureURL && hasRegistryHost
	if !supported {
		return ""
	}
	return parsed.Path
}

func validatePythonProject(name, dir string) error {
	lockName, err := validatePythonManagerFiles(name, dir)
	if err != nil {
		return err
	}
	if lockName != "" {
		if err := requireLockForPyproject(dir, lockName); err != nil {
			return err
		}
	}
	return validateRequirements(filepath.Join(dir, "requirements.txt"))
}

func validatePythonManagerFiles(name, dir string) (string, error) {
	switch name {
	case "uv":
		return "uv.lock", validateTextFiles(dir, "uv.lock", "pyproject.toml")
	case "poetry":
		return "poetry.lock", validateTextFiles(dir, "poetry.lock", "pyproject.toml")
	case "pip", "pip3":
		return "", validateJSONFiles(dir, "Pipfile.lock")
	default:
		return "", validateAllPythonLocks(dir)
	}
}

func requireLockForPyproject(dir, lockName string) error {
	pyprojectPath := filepath.Join(dir, "pyproject.toml")
	_, pyprojectExists, err := readOptionalProjectFile(pyprojectPath)
	manifestUnavailable := err != nil || !pyprojectExists
	if manifestUnavailable {
		return err
	}
	lockPath := filepath.Join(dir, lockName)
	_, lockExists, err := readOptionalProjectFile(lockPath)
	lockCheckComplete := err != nil || lockExists
	if lockCheckComplete {
		return err
	}
	return fmt.Errorf("%s is required to pre-scan pyproject.toml", lockName)
}

func validateAllPythonLocks(dir string) error {
	if err := validateJSONFiles(dir, "Pipfile.lock"); err != nil {
		return err
	}
	return validateTextFiles(dir, "uv.lock", "poetry.lock", "pyproject.toml")
}

func validateHomebrewProject(dir string) error {
	if err := validateJSONFiles(dir, "Brewfile.lock.json"); err != nil {
		return err
	}
	return validateTextFiles(dir, "Brewfile")
}

func validateCargoProject(dir string) error {
	manifestPath := filepath.Join(dir, "Cargo.toml")
	_, err := os.Stat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", manifestPath, err)
	}
	_, err = ReadCargoFetchPackages(manifestPath)
	return err
}

func validateJSONFiles(dir string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := validateJSONFile(path); err != nil {
			return err
		}
	}
	return nil
}

func validateJSONFile(path string) error {
	data, exists, err := readOptionalProjectFile(path)
	fileUnavailable := err != nil || !exists
	if fileUnavailable {
		return err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if object == nil {
		return fmt.Errorf("parse %s: expected JSON object", path)
	}
	return nil
}

type bunLockValidation struct {
	Workspaces map[string]*bunLockWorkspace `json:"workspaces"`
	Packages   map[string]json.RawMessage   `json:"packages"`
}

type bunLockWorkspace struct {
	npmPackageManifest
	Name string `json:"name"`
}

func validateBunProject(dir string) error {
	lockfile, err := validateBunLock(filepath.Join(dir, "bun.lock"))
	if err != nil {
		return err
	}
	allowed := bunWorkspaceDependencies(lockfile)
	return validatePackageJSON(filepath.Join(dir, "package.json"), allowed)
}

func bunWorkspaceDependencies(lockfile *bunLockValidation) map[string]string {
	if lockfile == nil {
		return nil
	}
	root := lockfile.Workspaces[""]
	if root == nil {
		return nil
	}
	allowed := make(map[string]string)
	maps.Copy(allowed, root.Dependencies)
	maps.Copy(allowed, root.DevDependencies)
	maps.Copy(allowed, root.OptionalDependencies)
	maps.DeleteFunc(allowed, func(name, spec string) bool {
		resolution := bunRawPackageSpec(lockfile.Packages[name])
		local := strings.Contains(resolution, "@workspace:") || strings.HasSuffix(resolution, "@root:")
		eligible := strings.HasPrefix(spec, "workspace:") && local
		return !eligible
	})
	return allowed
}

func validateBunLock(path string) (*bunLockValidation, error) {
	data, exists, err := readOptionalProjectFile(path)
	fileUnavailable := err != nil || !exists
	if fileUnavailable {
		return nil, err
	}
	var lockfile *bunLockValidation
	if err := unmarshalBunLock(data, &lockfile); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if lockfile == nil {
		return nil, fmt.Errorf("parse %s: expected JSON object", path)
	}
	err = validateBunWorkspaces(lockfile, path)
	return lockfile, err
}

func validateBunWorkspaces(lockfile *bunLockValidation, path string) error {
	for _, raw := range lockfile.Packages {
		spec := bunRawPackageSpec(raw)
		if err := validateBunWorkspace(spec, lockfile.Workspaces); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	}
	return nil
}

func validateBunWorkspace(spec string, workspaces map[string]*bunLockWorkspace) error {
	name, root := strings.CutSuffix(spec, "@root:")
	if root {
		declaration := workspaces[""]
		validRoot := declaration != nil && declaration.Name == name
		if !validRoot {
			return fmt.Errorf("root workspace name does not match %q", spec)
		}
		return nil
	}
	_, workspacePath, workspace := strings.Cut(spec, "@workspace:")
	undeclaredWorkspace := workspace && workspaces[workspacePath] == nil
	if undeclaredWorkspace {
		return fmt.Errorf("undeclared workspace for %q", spec)
	}
	return nil
}

func validatePackageJSON(path string, allowed map[string]string) error {
	data, exists, err := readOptionalProjectFile(path)
	fileUnavailable := err != nil || !exists
	if fileUnavailable {
		return err
	}
	var manifest *npmPackageManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if manifest == nil {
		return fmt.Errorf("parse %s: expected JSON object", path)
	}
	return validateNPMDependencySources(*manifest, path, allowed)
}

func validateNPMDependencySources(manifest npmPackageManifest, path string, allowed map[string]string) error {
	groups := []map[string]string{
		manifest.Dependencies,
		manifest.DevDependencies,
		manifest.OptionalDependencies,
	}
	for _, dependencies := range groups {
		if err := validateNPMDependencyGroup(dependencies, path, allowed); err != nil {
			return err
		}
	}
	return nil
}

func validateTextFiles(dir string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := validateTextFile(path); err != nil {
			return err
		}
	}
	return nil
}

func validateTextFile(path string) error {
	data, exists, err := readOptionalProjectFile(path)
	fileUnavailable := err != nil || !exists
	if fileUnavailable {
		return err
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

func validateRequirements(path string) error {
	_, exists, err := readOptionalProjectFile(path)
	fileUnavailable := err != nil || !exists
	if fileUnavailable {
		return err
	}
	_, err = ReadRequirementsFile(path)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

func readOptionalProjectFile(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, true, nil
}

func validateNPMDependencyGroup(dependencies map[string]string, path string, allowed map[string]string) error {
	for name, spec := range dependencies {
		localSpec, exists := allowed[name]
		validatedLocal := exists && strings.TrimSpace(spec) == localSpec
		if validatedLocal {
			continue
		}
		if !IsSupportedNPMRegistrySpec(strings.TrimSpace(spec)) {
			return fmt.Errorf("unsupported npm dependency source for %q in %s", name, path)
		}
	}
	return nil
}
