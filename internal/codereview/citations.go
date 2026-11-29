package codereview

import (
	"bytes"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/module"
)

// Citation forms recognised in finding evidence.
var (
	citedURL = regexp.MustCompile("https?://[^\\s<>\"'`()\\[\\]]+")
	// citedDependency is module@version/path:line[-line], e.g.
	// golang.org/x/mod@v0.41.0/modfile/rule.go:120,
	// github.com/!burnt!sushi/toml@v1.3.2/decode.go:10 (module-cache escaped)
	// or @types/node@20.1.0/fs.d.ts:5.
	citedDependency = regexp.MustCompile(
		`(@?[\w.~!-]+(?:/[\w.~!-]+)*)@(v?\d[\w.+!-]*)/([\w.~/@+-]+):(\d+)(?:-(\d+))?`)
	// citedLocal is path:line[-line] in the repository: head (bare, or
	// head/...) or base/....
	citedLocal = regexp.MustCompile(`([\w.~/@+-]+):(\d+)(?:-(\d+))?`)
)

// citationReport is what one piece of evidence cites, after resolving each
// location against the review directory.
type citationReport struct {
	// Resolved are cited locations that exist, line range included.
	Resolved []string
	// Unresolved are cited locations that do not exist (or leave the
	// review directory).
	Unresolved []string
	// External are the resolved citations of code or documents outside the
	// change's own code: dependency source (module cache or node_modules)
	// and reference files.
	External []string
	URLs     []string
}

// grounded reports whether the evidence cites a source for a claim about
// external behaviour: a resolvable dependency or reference location, or one
// of the review's referenceURLs. Any other URL comes from model memory
// (stages have no web access), so it grounds nothing.
func (c citationReport) grounded(referenceURLs []string) bool {
	return len(c.External) > 0 || slices.ContainsFunc(c.URLs, func(u string) bool {
		return slices.Contains(referenceURLs, u)
	})
}

// checkCitations finds the URLs, dependency locations and repository
// locations evidence cites, resolving locations through review (so a cited
// path cannot leave the review directory). referenceFiles are the
// review's existing reference files; citing one counts as external.
func checkCitations(review *os.Root, evidence string, referenceFiles []string) citationReport {
	var report citationReport
	for _, u := range citedURL.FindAllString(evidence, -1) {
		report.URLs = append(report.URLs, strings.TrimRight(u, ".,;:!?"))
	}
	rest := citedURL.ReplaceAllString(evidence, " ")
	for _, m := range citedDependency.FindAllStringSubmatch(rest, -1) {
		file, ok := resolveDependencyCitation(review, m[1], m[2], m[3])
		report = report.add(m[0], ok && lineRangeExists(review, file, m[4], m[5]), true)
	}
	rest = citedDependency.ReplaceAllString(rest, " ")
	for _, m := range citedLocal.FindAllStringSubmatch(rest, -1) {
		if !looksLikeFile(m[1]) {
			continue
		}
		file, repoPath, ok := resolveLocalCitation(m[1])
		resolved := ok && lineRangeExists(review, file, m[2], m[3])
		external := slices.Contains(referenceFiles, repoPath) || hasPathPrefix(repoPath, nodeModules)
		report = report.add(m[0], resolved, external)
	}
	return report
}

// add records one citation.
func (c citationReport) add(citation string, resolved, external bool) citationReport {
	switch {
	case !resolved:
		c.Unresolved = append(c.Unresolved, citation)
	case external:
		c.Resolved = append(c.Resolved, citation)
		c.External = append(c.External, citation)
	default:
		c.Resolved = append(c.Resolved, citation)
	}
	return c
}

// looksLikeFile filters path:line matches down to tokens that name a file
// (a directory part or an extension), so prose like "step:2" is not taken
// as a citation.
func looksLikeFile(p string) bool {
	return strings.Contains(p, "/") || strings.Contains(path.Base(p), ".")
}

// resolveLocalCitation maps a cited repository path to its review-directory
// file: base/<p> is the base version, head/<p> or a bare <p> the head
// version. It also returns the repo-relative path.
func resolveLocalCitation(p string) (file, repoPath string, ok bool) {
	tree, repoPath := headDir, p
	for _, prefix := range []string{headDir, baseDir} {
		if rest, found := strings.CutPrefix(p, prefix+"/"); found {
			tree, repoPath = prefix, rest
			break
		}
	}
	if !isRepoRelativePath(repoPath) {
		return "", "", false
	}
	return path.Join(tree, repoPath), repoPath, true
}

// resolveDependencyCitation maps module@version/file to the review
// directory: the Go module cache entry, else the installed node package of
// that version. A gomodcache/ prefix (the review-directory path) and the
// module cache's escaped form (!x for X) are accepted.
func resolveDependencyCitation(review *os.Root, mod, version, file string) (string, bool) {
	mod = strings.TrimPrefix(mod, goModCacheDir+"/")
	if !isRepoRelativePath(strings.TrimPrefix(mod, "@")) || !isRepoRelativePath(file) {
		return "", false
	}
	if goMod, ok := unescapeModuleVersion(mod, version); ok {
		goFile := path.Join(moduleCacheDir(goMod), file)
		if _, err := review.Stat(goFile); err == nil {
			return goFile, true
		}
	}
	pkg := nodePackage(review, mod)
	if !pkg.Installed || pkg.Version != version {
		return "", false
	}
	return path.Join(pkg.SourceDir, file), true
}

// unescapeModuleVersion reads a cited Go module and version, either as
// written in go.mod or in the module cache's escaped form; ok is false
// when it is not a valid module path.
func unescapeModuleVersion(mod, version string) (module.Version, bool) {
	if unescaped, err := module.UnescapePath(mod); err == nil {
		mod = unescaped
	}
	if unescaped, err := module.UnescapeVersion(version); err == nil {
		version = unescaped
	}
	return module.Version{Path: mod, Version: version}, module.CheckPath(mod) == nil
}

// lineRangeExists reports whether file (review-relative) is a regular file
// with lines first through last (last empty: just first).
func lineRangeExists(review *os.Root, file, first, last string) bool {
	info, err := review.Stat(file)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	start, err := strconv.Atoi(first)
	if err != nil || start < 1 {
		return false
	}
	end := start
	if last != "" {
		if end, err = strconv.Atoi(last); err != nil || end < start {
			return false
		}
	}
	data, err := review.ReadFile(file)
	return err == nil && end <= lineCount(data)
}

// lineCount counts lines, including a final line without a newline.
func lineCount(data []byte) int {
	n := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}
