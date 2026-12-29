package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/yowainwright/pre/internal/manager"
)

type pnpmProjectFile struct {
	data []byte
	mode os.FileMode
}

type pnpmUpdate struct {
	root         string
	dir          string
	files        map[string]pnpmProjectFile
	resolveArgs  []string
	installArgs  []string
	lockfileOnly bool
	ignoreHooks  bool
}

type pnpmListNode struct {
	Path                 string                   `json:"path"`
	From                 string                   `json:"from"`
	Version              string                   `json:"version"`
	Resolved             string                   `json:"resolved"`
	Dependencies         map[string]*pnpmListNode `json:"dependencies"`
	DevDependencies      map[string]*pnpmListNode `json:"devDependencies"`
	OptionalDependencies map[string]*pnpmListNode `json:"optionalDependencies"`
}

var pnpmInstallFn = runManagerCommand

func (run proxyRun) isPNPMUpdate() bool {
	if run.mgr.Name != "pnpm" {
		return false
	}
	index := managerCommandIndex(run.mgr, run.args)
	if index < 0 {
		return false
	}
	return run.args[index] == "update"
}

func (run proxyRun) interceptPNPMUpdate() {
	update, err := newPNPMUpdate(run.args)
	if run.blockInstall("pnpm_update_policy", err) {
		return
	}
	candidate, packages, err := update.resolve()
	if run.blockInstall("pnpm_update_resolution", err) {
		return
	}
	if !run.allowPackageCount(len(packages)) {
		return
	}
	const fromProject = true
	results := run.scanPackages(packages, fromProject)
	approvalRequired := needsApproval(results)
	printScanResults(run.mgr.Ecosystem, results, approvalRequired)
	if run.approveResults(results, approvalRequired) {
		run.finishPNPMUpdate(update, candidate)
	}
}

func (run proxyRun) finishPNPMUpdate(update *pnpmUpdate, candidate map[string]pnpmProjectFile) {
	code, err := update.installCandidate(candidate)
	if run.blockInstall("pnpm_update_files", err) {
		return
	}
	if code != 0 {
		processExit(code)
	}
}

func (update *pnpmUpdate) installCandidate(candidate map[string]pnpmProjectFile) (int, error) {
	lock, err := lockPNPMUpdateProject(update.root)
	if err != nil {
		return 0, fmt.Errorf("pnpm update project is locked: %w", err)
	}
	defer lock.Close()
	if err := update.apply(candidate); err != nil {
		return 0, err
	}
	if update.lockfileOnly {
		return 0, nil
	}
	start := time.Now()
	recordManagerExecStarted("pnpm", update.installArgs)
	code := pnpmInstallFn("pnpm", update.installArgs)
	recordManagerExec("pnpm", update.installArgs, start, code)
	return code, nil
}

func lockPNPMUpdateProject(root string) (*os.File, error) {
	path := filepath.Join(root, ".pre-pnpm-update.lock")
	writeFlags := os.O_CREATE | os.O_RDWR
	flags := writeFlags | syscall.O_NOFOLLOW
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	descriptor := int(file.Fd())
	operation := syscall.LOCK_EX | syscall.LOCK_NB
	if err := syscall.Flock(descriptor, operation); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func newPNPMUpdate(args []string) (*pnpmUpdate, error) {
	dir, err := pnpmUpdateDirectory(args)
	if err != nil {
		return nil, err
	}
	root, err := pnpmProjectRoot(dir)
	if err != nil {
		return nil, err
	}
	update := &pnpmUpdate{root: root, dir: dir}
	if err := update.parseArgs(args); err != nil {
		return nil, err
	}
	return update, nil
}

func pnpmUpdateDirectory(args []string) (string, error) {
	dir, err := installProjectDir(manager.Get("pnpm"), args)
	if err != nil {
		return "", err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func pnpmProjectRoot(dir string) (string, error) {
	for current := dir; ; current = filepath.Dir(current) {
		_, err := os.Lstat(filepath.Join(current, "pnpm-workspace.yaml"))
		if err == nil {
			return current, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
		return "", fmt.Errorf("pnpm update requires package.json: %w", err)
	}
	return dir, nil
}

func (update *pnpmUpdate) parseArgs(args []string) error {
	index := managerCommandIndex(manager.Get("pnpm"), args)
	options := append(slices.Clone(args[:index]), args[index+1:]...)
	update.resolveArgs = []string{"update"}
	update.installArgs = []string{"install", "--dir", update.dir, "--lockfile-dir", update.root}
	for index := 0; index < len(options); index++ {
		consumed, err := update.parseOption(options, index)
		if err != nil {
			return err
		}
		index += consumed
	}
	update.installArgs = append(update.installArgs, "--frozen-lockfile", "--ignore-pnpmfile", "--config.manage-package-manager-versions=false")
	return npmSourceFlagError(manager.Get("pnpm"), options)
}

func (update *pnpmUpdate) parseOption(args []string, index int) (int, error) {
	arg := args[index]
	if !strings.HasPrefix(arg, "-") {
		if unsupportedNPMPackageSource(arg) {
			return 0, fmt.Errorf("pnpm update selector %q cannot be scanned", arg)
		}
		update.resolveArgs = append(update.resolveArgs, arg)
		return 0, nil
	}
	flag, value, inline := strings.Cut(arg, "=")
	kind := pnpmUpdateOptionKind(flag)
	if kind == "" {
		return 0, fmt.Errorf("pnpm update option %q cannot be scanned", flag)
	}
	option, consumed, err := pnpmUpdateOption(args, index, kind)
	if err != nil {
		return 0, err
	}
	return consumed, update.appendOption(flag, value, inline, option)
}

func pnpmUpdateOptionKind(flag string) string {
	switch flag {
	case "--dir", "-C", "--filter", "-F", "--filter-prod", "--depth", "--registry", "--reporter", "--loglevel", "--store-dir":
		return "value"
	case "--latest", "-L", "--save-exact", "-E", "--no-save", "--lockfile-only", "--no-frozen-lockfile":
		return "update"
	case "--prod", "--production", "-P", "--dev", "-D", "--optional", "--no-optional", "--recursive", "-r", "--workspace-root", "-w":
		return "shared"
	case "--ignore-scripts", "--no-ignore-scripts", "--ignore-pnpmfile", "--offline", "--prefer-offline", "--color", "--no-color", "--silent":
		return "shared"
	default:
		return ""
	}
}

func pnpmUpdateOption(args []string, index int, kind string) ([]string, int, error) {
	_, value, inline := strings.Cut(args[index], "=")
	if kind != "value" {
		invalid := inline && value != "true" && value != "false"
		if invalid {
			return nil, 0, errors.New("pnpm update boolean option requires true or false")
		}
		return []string{args[index]}, 0, nil
	}
	hasInlineValue := inline && value != ""
	if hasInlineValue {
		return []string{args[index]}, 0, nil
	}
	missing := inline || index+1 >= len(args)
	if missing {
		return nil, 0, fmt.Errorf("%s requires a value", args[index])
	}
	return args[index : index+2], 1, nil
}

func (update *pnpmUpdate) appendOption(flag, value string, inline bool, option []string) error {
	if update.controlledOption(flag, value, inline, option) {
		return nil
	}
	if pnpmChangedSinceFilter(flag, option) {
		return errors.New("pnpm changed-since filters require the original checkout and cannot be scanned")
	}
	update.resolveArgs = append(update.resolveArgs, option...)
	updateOnly := pnpmUpdateOptionKind(flag) == "update" || flag == "--depth"
	if !updateOnly {
		update.installArgs = append(update.installArgs, option...)
	}
	return nil
}

func (update *pnpmUpdate) controlledOption(flag, value string, inline bool, option []string) bool {
	switch flag {
	case "--ignore-pnpmfile":
		update.ignoreHooks = !inline || value == "true"
	case "--ignore-scripts", "--no-ignore-scripts":
		update.installArgs = append(update.installArgs, option...)
	case "--dir", "-C":
	case "--lockfile-only":
		update.lockfileOnly = !inline || value == "true"
	default:
		return false
	}
	return true
}

func pnpmChangedSinceFilter(flag string, option []string) bool {
	filter := slices.Contains([]string{"--filter", "-F", "--filter-prod"}, flag)
	if !filter {
		return false
	}
	return strings.Contains(strings.Join(option, ""), "[")
}

func (update *pnpmUpdate) resolve() (map[string]pnpmProjectFile, []string, error) {
	if err := update.snapshot(); err != nil {
		return nil, nil, err
	}
	stage, err := os.MkdirTemp(update.root, ".pre-pnpm-update-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(stage)
	if err := writePNPMProject(stage, update.files); err != nil {
		return nil, nil, err
	}
	return update.stageCandidate(stage)
}

func (update *pnpmUpdate) stageCandidate(stage string) (map[string]pnpmProjectFile, []string, error) {
	if err := update.resolveStage(stage); err != nil {
		return nil, nil, err
	}
	lockfile, err := readPNPMProjectFile(filepath.Join(stage, "pnpm-lock.yaml"))
	if err != nil {
		return nil, nil, err
	}
	if lockfile.mode == 0 {
		return nil, nil, errors.New("pnpm update did not produce a candidate lockfile")
	}
	packages, err := update.stagePackages(stage)
	if err != nil {
		return nil, nil, err
	}
	candidate, err := readPNPMProject(stage, update.files)
	return candidate, packages, err
}

func (update *pnpmUpdate) resolveStage(stage string) error {
	relative, err := filepath.Rel(update.root, update.dir)
	if err != nil {
		return err
	}
	args := slices.Clone(update.resolveArgs)
	args = append(args, "--dir", filepath.Join(stage, relative), "--lockfile-dir", stage)
	args = append(args, "--lockfile-only", "--ignore-scripts", "--ignore-pnpmfile")
	_, err = pnpmMetadataCommand(args)
	if err != nil {
		return fmt.Errorf("resolve pnpm update without installing: %w", err)
	}
	return nil
}

func (update *pnpmUpdate) snapshot() error {
	projects, err := pnpmList(update.root, "-1")
	if err != nil {
		return err
	}
	paths := map[string]pnpmProjectFile{"package.json": {}, "pnpm-lock.yaml": {}, "pnpm-workspace.yaml": {}, ".npmrc": {}, ".pnpmfile.cjs": {}}
	for _, project := range projects {
		relative, err := pnpmLocalPath(update.root, project.Path)
		if err != nil {
			return err
		}
		paths[filepath.Join(relative, "package.json")] = pnpmProjectFile{}
		paths[filepath.Join(relative, ".npmrc")] = pnpmProjectFile{}
	}
	update.files, err = readPNPMProject(update.root, paths)
	if err != nil {
		return err
	}
	return update.validateConfiguration()
}

func (update *pnpmUpdate) validateConfiguration() error {
	if !update.ignoreHooks {
		if update.files[".pnpmfile.cjs"].mode != 0 {
			return errors.New("pnpm update hooks require --ignore-pnpmfile to resolve safely")
		}
		for _, key := range []string{"pnpmfile", "global-pnpmfile"} {
			if err := pnpmHookConfiguration(update.root, key); err != nil {
				return err
			}
		}
	}
	if err := update.validatePinnedManager(); err != nil {
		return err
	}
	return update.snapshotPatches()
}

func (update *pnpmUpdate) snapshotPatches() error {
	manifest := update.files["package.json"]
	paths, err := pnpmPatchReferences(update.root, manifest)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if err := update.snapshotPatch(path); err != nil {
			return err
		}
	}
	return nil
}

func (update *pnpmUpdate) snapshotPatch(path string) error {
	relative, err := pnpmPatchPath(update.root, path)
	if err != nil {
		return err
	}
	absolute := filepath.Join(update.root, relative)
	if _, err := pnpmLocalPath(update.root, absolute); err != nil {
		return fmt.Errorf("pnpm dependency patch %q: %w", path, err)
	}
	file, err := readPNPMProjectFile(absolute)
	if err != nil {
		return err
	}
	update.files[relative] = file
	return nil
}

func pnpmPatchPath(root, path string) (string, error) {
	if filepath.IsAbs(path) {
		relative, err := pnpmLocalPath(root, path)
		if err != nil {
			return "", err
		}
		path = relative
	}
	invalid := path == "" || !filepath.IsLocal(path)
	if invalid {
		return "", fmt.Errorf("pnpm dependency patch path must be local: %q", path)
	}
	return filepath.Clean(path), nil
}

func pnpmPatchReferences(root string, manifest pnpmProjectFile) ([]string, error) {
	patches, err := pnpmManifestPatches(manifest)
	if err != nil {
		return nil, err
	}
	configured, err := pnpmConfiguredPatches(root)
	if err != nil {
		return nil, err
	}
	for name, path := range configured {
		patches[name] = path
	}
	paths := make([]string, 0, len(patches))
	for _, path := range patches {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func pnpmManifestPatches(file pnpmProjectFile) (map[string]string, error) {
	if file.mode == 0 {
		return make(map[string]string), nil
	}
	var manifest struct {
		PNPM struct {
			PatchedDependencies map[string]string `json:"patchedDependencies"`
		} `json:"pnpm"`
	}
	if err := json.Unmarshal(file.data, &manifest); err != nil {
		return nil, fmt.Errorf("read pnpm manifest patches: %w", err)
	}
	patches := manifest.PNPM.PatchedDependencies
	if patches == nil {
		patches = make(map[string]string)
	}
	return patches, nil
}

func pnpmConfiguredPatches(root string) (map[string]string, error) {
	args := []string{"config", "get", "patchedDependencies", "--json", "--dir", root}
	output, err := pnpmMetadataCommand(args)
	if err != nil {
		return nil, fmt.Errorf("read pnpm configured patches: %w", err)
	}
	var patches map[string]string
	if err := json.Unmarshal(output, &patches); err != nil {
		return nil, fmt.Errorf("parse pnpm configured patches: %w", err)
	}
	return patches, nil
}

func pnpmHookConfiguration(root, key string) error {
	output, err := pnpmMetadataCommand([]string{"config", "get", key, "--json", "--dir", root})
	if err != nil {
		return fmt.Errorf("read pnpm hook configuration: %w", err)
	}
	var configured any
	if err := json.Unmarshal(output, &configured); err != nil {
		return err
	}
	if configured != nil {
		return fmt.Errorf("pnpm %s hooks require --ignore-pnpmfile to resolve safely", key)
	}
	return nil
}

func (update *pnpmUpdate) validatePinnedManager() error {
	for path, file := range update.files {
		manifest := filepath.Base(path) == "package.json" && file.mode != 0
		if !manifest {
			continue
		}
		pin, err := pnpmDeclaredManager(file.data)
		if err != nil {
			return err
		}
		if pin == "" {
			continue
		}
		if err := pnpmPinnedManager(pin); err != nil {
			return err
		}
	}
	return nil
}

func pnpmDeclaredManager(data []byte) (string, error) {
	var declaration struct {
		PackageManager string `json:"packageManager"`
	}
	err := json.Unmarshal(data, &declaration)
	return declaration.PackageManager, err
}

func pnpmPinnedManager(pin string) error {
	output, err := pnpmMetadataCommand([]string{"--version"})
	if err != nil {
		return err
	}
	managerVersion, _, _ := strings.Cut(pin, "+")
	actual := "pnpm@" + strings.TrimSpace(string(output))
	if managerVersion != actual {
		return fmt.Errorf("pnpm update requires the project's pinned package manager %q", managerVersion)
	}
	return nil
}

func pnpmList(dir, depth string) ([]pnpmListNode, error) {
	args := []string{"list", "--dir", dir, "--recursive", "--depth", depth, "--json", "--use-stderr"}
	if depth != "-1" {
		args = append(args, "--lockfile-only")
	}
	output, err := pnpmMetadataCommand(args)
	if err != nil {
		return nil, fmt.Errorf("read pnpm project graph: %w", err)
	}
	var projects []pnpmListNode
	if err := json.Unmarshal(output, &projects); err != nil {
		return nil, fmt.Errorf("parse pnpm project graph: %w", err)
	}
	if len(projects) == 0 {
		return nil, errors.New("pnpm project graph is missing")
	}
	return projects, nil
}

func pnpmMetadataCommand(args []string) ([]byte, error) {
	path, err := manager.Executable("pnpm")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	args = append(args, "--config.ignore-pnpmfile=true", "--config.manage-package-manager-versions=false")
	command := exec.CommandContext(ctx, path, args...) // #nosec G204 -- executable is pnpm or its validated alias; no shell is invoked.
	command.Stderr = os.Stderr
	return command.Output()
}

func readPNPMProject(root string, paths map[string]pnpmProjectFile) (map[string]pnpmProjectFile, error) {
	files := make(map[string]pnpmProjectFile, len(paths))
	for path := range paths {
		file, err := readPNPMProjectFile(filepath.Join(root, path))
		if err != nil {
			return nil, err
		}
		files[path] = file
	}
	return files, nil
}

func readPNPMProjectFile(path string) (pnpmProjectFile, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return pnpmProjectFile{}, nil
	}
	if err != nil {
		return pnpmProjectFile{}, err
	}
	if !info.Mode().IsRegular() {
		return pnpmProjectFile{}, fmt.Errorf("pnpm project file must be a regular file: %s", path)
	}
	data, err := os.ReadFile(path)
	return pnpmProjectFile{data: data, mode: info.Mode()}, err
}

func writePNPMProject(root string, files map[string]pnpmProjectFile) error {
	for path, file := range files {
		if file.mode == 0 {
			continue
		}
		destination := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(destination, file.data, file.mode.Perm()); err != nil {
			return err
		}
	}
	return nil
}

func (update *pnpmUpdate) stagePackages(stage string) ([]string, error) {
	projects, err := pnpmList(stage, "Infinity")
	if err != nil {
		return nil, err
	}
	if err := update.validateStageManifests(stage, projects); err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for _, project := range projects {
		if err := update.collectPackages(stage, &project, seen); err != nil {
			return nil, err
		}
	}
	packages := manager.ReadLockfile(manager.Get("pnpm"), stage)
	return pnpmCoveredPackages(packages, seen)
}

func (update *pnpmUpdate) validateStageManifests(stage string, projects []pnpmListNode) error {
	byPath, err := pnpmProjectGraphs(stage, projects)
	if err != nil {
		return err
	}
	for path, original := range update.files {
		manifest := filepath.Base(path) == "package.json" && original.mode != 0
		if !manifest {
			continue
		}
		candidate, err := os.ReadFile(filepath.Join(stage, path))
		if err != nil {
			return err
		}
		if err := validatePNPMManifest(original.data, candidate, byPath[path]); err != nil {
			return fmt.Errorf("validate %s: %w", path, err)
		}
	}
	return nil
}

func pnpmProjectGraphs(stage string, projects []pnpmListNode) (map[string]*pnpmListNode, error) {
	byPath := make(map[string]*pnpmListNode, len(projects))
	for index := range projects {
		relative, err := pnpmLocalPath(stage, projects[index].Path)
		if err != nil {
			return nil, err
		}
		byPath[filepath.Join(relative, "package.json")] = &projects[index]
	}
	return byPath, nil
}

func validatePNPMManifest(original, candidate []byte, node *pnpmListNode) error {
	var before, after map[string]any
	if err := json.Unmarshal(original, &before); err != nil {
		return err
	}
	if err := json.Unmarshal(candidate, &after); err != nil {
		return err
	}
	for _, group := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
		if err := validatePNPMDeclarations(after[group], node); err != nil {
			return err
		}
		delete(before, group)
		delete(after, group)
	}
	if !reflect.DeepEqual(before, after) {
		return errors.New("pnpm update changed metadata outside dependency declarations")
	}
	return nil
}

func validatePNPMDeclarations(value any, node *pnpmListNode) error {
	if value == nil {
		return nil
	}
	dependencies, ok := value.(map[string]any)
	if !ok {
		return errors.New("pnpm dependency declarations must be an object")
	}
	for name := range dependencies {
		if !pnpmGraphHasDependency(node, name) {
			return fmt.Errorf("pnpm candidate graph omits dependency %q", name)
		}
	}
	return nil
}

func pnpmGraphHasDependency(node *pnpmListNode, name string) bool {
	if node == nil {
		return false
	}
	direct := node.Dependencies[name] != nil
	development := node.DevDependencies[name] != nil
	optional := node.OptionalDependencies[name] != nil
	present := direct || development || optional
	return present
}

func pnpmCoveredPackages(packages []string, seen map[string]bool) ([]string, error) {
	if len(packages) != len(seen) {
		return nil, errors.New("pnpm lockfile and candidate graph do not cover the same packages")
	}
	for _, spec := range packages {
		if !seen[spec] {
			return nil, fmt.Errorf("pnpm lockfile package %q is missing from the candidate graph", spec)
		}
	}
	slices.Sort(packages)
	return packages, nil
}

func (update *pnpmUpdate) collectPackages(stage string, node *pnpmListNode, seen map[string]bool) error {
	groups := []map[string]*pnpmListNode{node.Dependencies, node.DevDependencies, node.OptionalDependencies}
	for _, dependencies := range groups {
		if err := update.collectDependencyGroup(stage, dependencies, seen); err != nil {
			return err
		}
	}
	return nil
}

func (update *pnpmUpdate) collectDependencyGroup(stage string, dependencies map[string]*pnpmListNode, seen map[string]bool) error {
	for name, dependency := range dependencies {
		if dependency == nil {
			return errors.New("pnpm candidate contains a missing dependency")
		}
		if err := update.collectDependency(stage, name, dependency, seen); err != nil {
			return err
		}
	}
	return nil
}

func (update *pnpmUpdate) collectDependency(stage, name string, node *pnpmListNode, seen map[string]bool) error {
	if strings.HasPrefix(node.Version, "link:") {
		relative, err := pnpmLocalPath(stage, node.Path)
		if err != nil {
			return err
		}
		manifest := update.files[filepath.Join(relative, "package.json")]
		if manifest.mode == 0 {
			return fmt.Errorf("pnpm dependency %q links an undeclared workspace", name)
		}
	} else {
		if err := validatePNPMDependency(name, node); err != nil {
			return err
		}
		seen[name+"@"+node.Version] = true
	}
	return update.collectPackages(stage, node, seen)
}

func validatePNPMDependency(name string, node *pnpmListNode) error {
	aliased := node.From != "" && node.From != name
	exact := isExactVersion("npm", node.Version)
	registry := pnpmCanonicalArtifact(name, node.Version, node.Resolved)
	unsupported := aliased || !exact || !registry
	if unsupported {
		return fmt.Errorf("pnpm candidate dependency %q has an unsupported source or version", name)
	}
	return nil
}

func pnpmCanonicalArtifact(name, version, resolved string) bool {
	if !isPublicNPMRegistry(resolved) {
		return false
	}
	parsed, err := url.Parse(resolved)
	if err != nil {
		return false
	}
	metadata := parsed.RawQuery != "" || parsed.Fragment != ""
	if metadata {
		return false
	}
	expected := fmt.Sprintf("/%s/-/%s-%s.tgz", name, filepath.Base(name), version)
	return parsed.Path == expected
}

func (update *pnpmUpdate) apply(candidate map[string]pnpmProjectFile) error {
	current, err := readPNPMProject(update.root, update.files)
	if err != nil {
		return err
	}
	for path, original := range update.files {
		file := current[path]
		unchanged := file.mode == original.mode && bytes.Equal(file.data, original.data)
		if !unchanged {
			return fmt.Errorf("pnpm project file changed during scanning: %s", path)
		}
	}
	return update.writeCandidate(candidate)
}

func (update *pnpmUpdate) writeCandidate(candidate map[string]pnpmProjectFile) error {
	var written []string
	for path, file := range candidate {
		original := update.files[path]
		if bytes.Equal(original.data, file.data) {
			continue
		}
		if err := replacePNPMFile(filepath.Join(update.root, path), file); err != nil {
			rollback := update.restoreFiles(written)
			return errors.Join(err, rollback)
		}
		written = append(written, path)
	}
	return nil
}

func (update *pnpmUpdate) restoreFiles(paths []string) error {
	var failures []error
	for _, path := range paths {
		file := update.files[path]
		err := replacePNPMFile(filepath.Join(update.root, path), file)
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func replacePNPMFile(path string, file pnpmProjectFile) error {
	if file.mode == 0 {
		return os.Remove(path)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".pre-pnpm-file-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := writePNPMReplacement(temporary, file); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

func writePNPMReplacement(file *os.File, content pnpmProjectFile) error {
	defer file.Close()
	if _, err := file.Write(content.data); err != nil {
		return err
	}
	if err := file.Chmod(content.mode.Perm()); err != nil {
		return err
	}
	return file.Close()
}

func pnpmLocalPath(root, path string) (string, error) {
	actual, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, actual)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(relative) {
		return "", errors.New("pnpm project path escapes the project root")
	}
	return relative, nil
}
