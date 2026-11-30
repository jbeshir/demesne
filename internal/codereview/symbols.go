package codereview

import (
	"cmp"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// ExternalSymbols is the dependency surface a change touches: imports from
// outside the repository in changed files, and changed manifest entries.
// Every path is relative to the review directory.
type ExternalSymbols struct {
	Go              []GoImport       `json:"go"`
	Node            []NodePackage    `json:"node"`
	ManifestChanges []ManifestChange `json:"manifest_changes"`
	// ChangedLockfiles are the changed lockfiles (package-lock.json,
	// yarn.lock, pnpm-lock.yaml, go.sum); package-lock.json version changes
	// are also in ManifestChanges.
	ChangedLockfiles []string `json:"changed_lockfiles"`
}

// GoImport is a non-stdlib import from another module, mapped to the
// pinned module version whose source the finders can read.
type GoImport struct {
	Import  string `json:"import"`
	Module  string `json:"module"`
	Version string `json:"version"`
	// SourceDir is the module's source: its module-cache directory, or a
	// head/ directory for a local replace (Version is then empty).
	SourceDir string `json:"source_dir"`
	Installed bool   `json:"installed"`
}

// NodePackage is a bare JS/TS import specifier's package, declared in the
// root package.json or installed in node_modules.
type NodePackage struct {
	Package string `json:"package"`
	// Version is the installed package's version; empty when not installed.
	Version   string `json:"version"`
	SourceDir string `json:"source_dir"`
	Installed bool   `json:"installed"`
}

// ManifestChange is a dependency entry that differs between the base and
// head versions of a go.mod, package.json or package-lock.json. Before is
// empty for an added entry and After for a removed one.
type ManifestChange struct {
	File   string `json:"file"`
	Name   string `json:"name"`
	Before string `json:"before"`
	After  string `json:"after"`
	// Indirect: the entry (at head, or at base when removed) is a go.mod
	// "// indirect" requirement or a package-lock.json package that no
	// package of the repository declares.
	Indirect bool `json:"indirect"`
}

// Review-directory locations the symbol scan reads.
const (
	headDir        = "head"
	baseDir        = "base"
	goModCacheDir  = "gomodcache"
	nodeModules    = "node_modules"
	goModName      = "go.mod"
	packageJSON    = "package.json"
	packageLock    = "package-lock.json"
	goSourceSuffix = ".go"
)

// nodeSourceExts are the file extensions scanned for JS/TS imports.
var nodeSourceExts = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}

// nodeSpecifier matches the module specifier of import/export-from, bare
// import, dynamic import() and require() forms.
var nodeSpecifier = regexp.MustCompile(
	`(?:\bfrom\s*|\bimport\s*\(\s*|\brequire\s*\(\s*|\bimport\s+)["']([^"'\s]+)["']`)

// externalSymbols scans the changed files under review's head/ and base/.
// The trees are untrusted repository content, so a file that cannot be read
// through the root (missing, or a symlink escaping it) counts as absent.
func externalSymbols(review *os.Root, changed []string) ExternalSymbols {
	return ExternalSymbols{
		Go:               goExternalImports(review, changed),
		Node:             nodeExternalPackages(review, changed),
		ManifestChanges:  manifestChanges(review, changed),
		ChangedLockfiles: changedLockfiles(changed),
	}
}

// readOrNil reads name under root, or returns nil if it cannot be read
// (missing, or a symlink escaping the root).
func readOrNil(root *os.Root, name string) []byte {
	data, err := root.ReadFile(name)
	if err != nil {
		return nil
	}
	return data
}

// isDir reports whether name under root is an existing directory.
func isDir(root *os.Root, name string) bool {
	info, err := root.Stat(name)
	return err == nil && info.IsDir()
}

func goExternalImports(review *os.Root, changed []string) []GoImport {
	mods := goModules{review: review, byDir: map[string]*goModule{}}
	seen := map[string]bool{}
	imports := []GoImport{}
	for _, file := range changed {
		if !strings.HasSuffix(file, goSourceSuffix) {
			continue
		}
		mod := mods.nearest(path.Dir(file))
		if mod == nil {
			continue
		}
		for _, imp := range goImportPaths(review, path.Join(headDir, file)) {
			if seen[imp] || isStdlibImport(imp) {
				continue
			}
			if gi, ok := mod.resolve(review, imp); ok {
				seen[imp] = true
				imports = append(imports, gi)
			}
		}
	}
	slices.SortFunc(imports, func(a, b GoImport) int { return strings.Compare(a.Import, b.Import) })
	return imports
}

// goImportPaths parses the import block of the review-relative file (under
// head/ or base/). An absent file has none; one that does not parse
// contributes the imports parsed before the error.
func goImportPaths(review *os.Root, file string) []string {
	src := readOrNil(review, file)
	if src == nil {
		return nil
	}
	f, _ := parser.ParseFile(token.NewFileSet(), file, src, parser.ImportsOnly)
	if f == nil {
		return nil
	}
	paths := make([]string, 0, len(f.Imports))
	for _, spec := range f.Imports {
		paths = append(paths, strings.Trim(spec.Path.Value, "\"`"))
	}
	return paths
}

// isStdlibImport applies the go command's rule: standard-library import
// paths have no dot in their first element.
func isStdlibImport(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return !strings.Contains(first, ".")
}

// goModules finds and caches the head go.mod governing each directory.
type goModules struct {
	review *os.Root
	byDir  map[string]*goModule
}

// goModule is a parsed head go.mod and the repo directory holding it.
type goModule struct {
	dir  string
	file *modfile.File
}

// nearest returns the go.mod in dir or its closest ancestor, or nil when
// there is none or the nearest one does not parse.
func (m goModules) nearest(dir string) *goModule {
	if mod, ok := m.byDir[dir]; ok {
		return mod
	}
	var mod *goModule
	if data := readOrNil(m.review, path.Join(headDir, dir, goModName)); data != nil {
		if f, err := modfile.Parse(path.Join(dir, goModName), data, nil); err == nil && f.Module != nil {
			mod = &goModule{dir: dir, file: f}
		}
	} else if dir != "." {
		mod = m.nearest(path.Dir(dir))
	}
	m.byDir[dir] = mod
	return mod
}

// resolve maps imp to the longest required module path that prefixes it,
// following a replace directive. Imports of the module itself, and imports
// no requirement covers, are not external dependencies here.
func (m *goModule) resolve(review *os.Root, imp string) (GoImport, bool) {
	if hasPathPrefix(imp, m.file.Module.Mod.Path) {
		return GoImport{}, false
	}
	var req *modfile.Require
	for _, r := range m.file.Require {
		if hasPathPrefix(imp, r.Mod.Path) && (req == nil || len(r.Mod.Path) > len(req.Mod.Path)) {
			req = r
		}
	}
	if req == nil {
		return GoImport{}, false
	}
	target := m.replacement(req.Mod)
	gi := GoImport{Import: imp, Module: target.Path, Version: target.Version}
	if target.Version == "" {
		local := path.Join(m.dir, target.Path)
		if !isRepoRelativePath(local) {
			return GoImport{}, false
		}
		gi.SourceDir = path.Join(headDir, local)
	} else {
		gi.SourceDir = moduleCacheDir(target)
	}
	gi.Installed = isDir(review, gi.SourceDir)
	return gi, true
}

// replacement applies the go.mod's replace directives to mod.
func (m *goModule) replacement(mod module.Version) module.Version {
	for _, r := range m.file.Replace {
		if r.Old.Path == mod.Path && (r.Old.Version == "" || r.Old.Version == mod.Version) {
			return r.New
		}
	}
	return mod
}

// moduleCacheDir is mod's extracted source directory in the review's
// module cache, using the go command's case-escaping.
func moduleCacheDir(mod module.Version) string {
	escPath, err := module.EscapePath(mod.Path)
	if err != nil {
		escPath = mod.Path
	}
	escVersion, err := module.EscapeVersion(mod.Version)
	if err != nil {
		escVersion = mod.Version
	}
	return path.Join(goModCacheDir, escPath+"@"+escVersion)
}

func hasPathPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

func nodeExternalPackages(review *os.Root, changed []string) []NodePackage {
	declared := readPackageDeps(review, path.Join(headDir, packageJSON))
	seen := map[string]bool{}
	pkgs := []NodePackage{}
	for _, file := range changed {
		if !slices.Contains(nodeSourceExts, path.Ext(file)) {
			continue
		}
		for _, name := range nodePackageNames(readOrNil(review, path.Join(headDir, file))) {
			if seen[name] {
				continue
			}
			pkg := nodePackage(review, name)
			if _, isDeclared := declared[name]; isDeclared || pkg.Installed {
				seen[name] = true
				pkgs = append(pkgs, pkg)
			}
		}
	}
	slices.SortFunc(pkgs, func(a, b NodePackage) int { return strings.Compare(a.Package, b.Package) })
	return pkgs
}

// nodePackageNames are the packages of src's bare import specifiers, in
// source order.
func nodePackageNames(src []byte) []string {
	var names []string
	for _, m := range nodeSpecifier.FindAllSubmatch(src, -1) {
		if name, ok := nodePackageName(string(m[1])); ok {
			names = append(names, name)
		}
	}
	return names
}

// nodePackageName returns the package of a bare specifier ("@scope/name"
// or the first segment); relative, absolute, URL-like (node:, https:) and
// path-alias specifiers are not packages.
func nodePackageName(spec string) (string, bool) {
	if strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "#") ||
		strings.HasPrefix(spec, "~") || strings.HasPrefix(spec, "@/") || strings.Contains(spec, ":") {
		return "", false
	}
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") {
		if len(parts) < 2 || parts[1] == "" {
			return "", false
		}
		return parts[0] + "/" + parts[1], true
	}
	return parts[0], true
}

func nodePackage(review *os.Root, name string) NodePackage {
	dir := path.Join(headDir, nodeModules, name)
	pkg := NodePackage{Package: name, SourceDir: dir, Installed: isDir(review, dir)}
	if !pkg.Installed {
		return pkg
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(readOrNil(review, path.Join(dir, packageJSON)), &manifest) == nil {
		pkg.Version = manifest.Version
	}
	return pkg
}

// packageDepSections are the package.json maps that declare dependencies.
var packageDepSections = []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"}

// readPackageDeps returns name → version range across a package.json's
// dependency sections. A missing or malformed file declares nothing.
func readPackageDeps(review *os.Root, name string) map[string]string {
	var manifest map[string]json.RawMessage
	if json.Unmarshal(readOrNil(review, name), &manifest) != nil {
		return map[string]string{}
	}
	return declaredDeps(manifest)
}

// declaredDeps returns name → version range across a package manifest's
// dependency sections (the first section declaring a name wins).
func declaredDeps(manifest map[string]json.RawMessage) map[string]string {
	deps := map[string]string{}
	for _, section := range packageDepSections {
		var entries map[string]string
		if json.Unmarshal(manifest[section], &entries) != nil {
			continue
		}
		for dep, version := range entries {
			if _, ok := deps[dep]; !ok {
				deps[dep] = version
			}
		}
	}
	return deps
}

// manifestEntry is one dependency entry of a go.mod, package.json or
// package-lock.json.
type manifestEntry struct {
	version string
	// indirect: see ManifestChange.Indirect.
	indirect bool
}

// readPackageEntries returns a package.json's dependencies, all direct.
func readPackageEntries(review *os.Root, name string) map[string]manifestEntry {
	entries := map[string]manifestEntry{}
	for dep, version := range readPackageDeps(review, name) {
		entries[dep] = manifestEntry{version: version}
	}
	return entries
}

// readGoRequires returns module → requirement for a go.mod's requirements.
// A missing or malformed file requires nothing.
func readGoRequires(review *os.Root, name string) map[string]manifestEntry {
	reqs := map[string]manifestEntry{}
	f, err := modfile.Parse(name, readOrNil(review, name), nil)
	if err != nil {
		return reqs
	}
	for _, r := range f.Require {
		reqs[r.Mod.Path] = manifestEntry{version: r.Mod.Version, indirect: r.Indirect}
	}
	return reqs
}

func manifestChanges(review *os.Root, changed []string) []ManifestChange {
	changes := []ManifestChange{}
	for _, file := range changed {
		var read func(*os.Root, string) map[string]manifestEntry
		switch path.Base(file) {
		case goModName:
			read = readGoRequires
		case packageJSON:
			read = readPackageEntries
		case packageLock:
			read = readLockedPackages
		default:
			continue
		}
		before := read(review, path.Join(baseDir, file))
		after := read(review, path.Join(headDir, file))
		changes = append(changes, diffDeps(file, before, after)...)
	}
	return changes
}

// diffDeps lists the entries whose version differs between two dependency
// maps, by name.
func diffDeps(file string, before, after map[string]manifestEntry) []ManifestChange {
	var changes []ManifestChange
	for name, b := range before {
		a, ok := after[name]
		if a.version == b.version {
			continue
		}
		indirect := b.indirect
		if ok {
			indirect = a.indirect
		}
		changes = append(changes, ManifestChange{
			File: file, Name: name, Before: b.version, After: a.version, Indirect: indirect,
		})
	}
	for name, a := range after {
		if _, ok := before[name]; !ok {
			changes = append(changes, ManifestChange{File: file, Name: name, After: a.version, Indirect: a.indirect})
		}
	}
	slices.SortFunc(changes, func(x, y ManifestChange) int { return strings.Compare(x.Name, y.Name) })
	return changes
}

// lockfileNames are the lockfiles whose changes are reported.
var lockfileNames = []string{packageLock, "yarn.lock", "pnpm-lock.yaml", "go.sum"}

// changedLockfiles are the changed files that are lockfiles.
func changedLockfiles(changed []string) []string {
	lockfiles := []string{}
	for _, file := range changed {
		if slices.Contains(lockfileNames, path.Base(file)) {
			lockfiles = append(lockfiles, file)
		}
	}
	return lockfiles
}

// readLockedPackages returns install path (node_modules/ trimmed, e.g.
// "react" or "a/node_modules/b") → locked entry from a package-lock.json's
// packages map (lockfileVersion 2 and 3). An entry is direct when it is
// installed at the top level and the dependencies of a package of the
// repository (the root "" or a workspace) declare it. A missing or
// malformed file, or an older lockfile, locks nothing.
func readLockedPackages(review *os.Root, name string) map[string]manifestEntry {
	locked := map[string]manifestEntry{}
	var lock struct {
		Packages map[string]map[string]json.RawMessage `json:"packages"`
	}
	if json.Unmarshal(readOrNil(review, name), &lock) != nil {
		return locked
	}
	declared := map[string]bool{}
	for key, pkg := range lock.Packages {
		if !strings.HasPrefix(key, nodeModules+"/") && !strings.Contains(key, "/"+nodeModules+"/") {
			for dep := range declaredDeps(pkg) {
				declared[dep] = true
			}
		}
	}
	for key, pkg := range lock.Packages {
		installPath, ok := strings.CutPrefix(key, nodeModules+"/")
		if !ok {
			continue
		}
		var version string
		if json.Unmarshal(pkg["version"], &version) != nil {
			continue
		}
		locked[installPath] = manifestEntry{version: version, indirect: !declared[installPath]}
	}
	return locked
}

// importedDependency is an external Go module or npm package that the
// changed files import at head and none of them imported at base, at its
// pinned head version.
type importedDependency struct {
	ecosystem, name, version string
	// exact: version is exact (go.mod, package-lock.json or the installed
	// package) rather than a package.json range.
	exact bool
}

// newImports lists the dependencies the changed files newly import: Go
// modules with a package imported at head by a changed file and by none
// of them at base, and npm packages likewise. Go modules replaced by a
// local directory are not dependencies to fetch docs for, and an npm
// package with no locked, installed or declared version is left out.
func newImports(review *os.Root, changed []string) []importedDependency {
	return append(newGoImports(review, changed), newNodeImports(review, changed)...)
}

func newGoImports(review *os.Root, changed []string) []importedDependency {
	atBase := map[string]bool{}
	for _, file := range changed {
		if strings.HasSuffix(file, goSourceSuffix) {
			for _, imp := range goImportPaths(review, path.Join(baseDir, file)) {
				atBase[imp] = true
			}
		}
	}
	deps := []importedDependency{}
	seen := map[string]bool{}
	for _, gi := range goExternalImports(review, changed) {
		if atBase[gi.Import] || gi.Version == "" || seen[gi.Module] {
			continue
		}
		seen[gi.Module] = true
		deps = append(deps, importedDependency{ecosystem: ecosystemGo, name: gi.Module, version: gi.Version, exact: true})
	}
	return deps
}

func newNodeImports(review *os.Root, changed []string) []importedDependency {
	atBase := map[string]bool{}
	for _, file := range changed {
		if slices.Contains(nodeSourceExts, path.Ext(file)) {
			for _, name := range nodePackageNames(readOrNil(review, path.Join(baseDir, file))) {
				atBase[name] = true
			}
		}
	}
	locked := readLockedPackages(review, path.Join(headDir, packageLock))
	declared := readPackageDeps(review, path.Join(headDir, packageJSON))
	deps := []importedDependency{}
	for _, pkg := range nodeExternalPackages(review, changed) {
		if atBase[pkg.Package] {
			continue
		}
		d := importedDependency{ecosystem: ecosystemNPM, name: pkg.Package, exact: true}
		d.version = cmp.Or(locked[pkg.Package].version, pkg.Version)
		if d.version == "" {
			d.version, d.exact = declared[pkg.Package], false
		}
		if d.version != "" {
			deps = append(deps, d)
		}
	}
	return deps
}
