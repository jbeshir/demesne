package codereview

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
)

// Unified-diff header markers, as written by prepare.sh's git diff
// (fixed a/ and b/ prefixes).
const (
	diffGitPrefix  = "diff --git "
	oldFilePrefix  = "--- "
	newFilePrefix  = "+++ "
	renameToPrefix = "rename to "
	hunkPrefix     = "@@"
	devNull        = "/dev/null"
)

// changedFiles lists the repo-relative paths a git diff touches, in diff
// order: the head-side path, or the base-side path for a deleted file.
func changedFiles(diff []byte) []string {
	var files []string
	var current fileHeader
	inHeader := false
	flush := func() {
		if p := current.path(); p != "" {
			files = append(files, p)
		}
		current = fileHeader{}
	}
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, diffGitPrefix):
			flush()
			current.gitLine = strings.TrimPrefix(line, diffGitPrefix)
			inHeader = true
		case !inHeader:
		case strings.HasPrefix(line, hunkPrefix):
			inHeader = false
		default:
			current = current.withHeaderLine(line)
		}
	}
	flush()
	return files
}

// fileHeader is what one file's diff header says about its paths.
type fileHeader struct {
	gitLine  string
	oldPath  string
	newPath  string
	renameTo string
}

func (h fileHeader) withHeaderLine(line string) fileHeader {
	switch {
	case strings.HasPrefix(line, oldFilePrefix):
		h.oldPath = stripDiffPrefix(strings.TrimPrefix(line, oldFilePrefix), "a/")
	case strings.HasPrefix(line, newFilePrefix):
		h.newPath = stripDiffPrefix(strings.TrimPrefix(line, newFilePrefix), "b/")
	case strings.HasPrefix(line, renameToPrefix):
		h.renameTo = unquoteDiffPath(strings.TrimPrefix(line, renameToPrefix))
	}
	return h
}

// path is the file's head-side path, falling back to the base side for a
// deletion and to the "diff --git" line for header-only changes (binary
// files, mode changes).
func (h fileHeader) path() string {
	switch {
	case h.newPath != "":
		return h.newPath
	case h.oldPath != "":
		return h.oldPath
	case h.renameTo != "":
		return h.renameTo
	default:
		return pathFromGitLine(h.gitLine)
	}
}

// stripDiffPrefix unquotes a ---/+++ path and removes its a/ or b/ prefix;
// /dev/null yields "".
func stripDiffPrefix(raw, prefix string) string {
	p := unquoteDiffPath(strings.TrimSuffix(raw, "\t"))
	if p == devNull {
		return ""
	}
	return strings.TrimPrefix(p, prefix)
}

// unquoteDiffPath decodes git's C-style quoting of unusual path characters.
func unquoteDiffPath(p string) string {
	if strings.HasPrefix(p, `"`) {
		if s, err := strconv.Unquote(p); err == nil {
			return s
		}
	}
	return p
}

// pathFromGitLine extracts P from an unquoted "a/P b/P" header, the shape
// git writes for a file whose path is unchanged.
func pathFromGitLine(rest string) string {
	if len(rest)%2 == 0 || !strings.HasPrefix(rest, "a/") {
		return ""
	}
	half := (len(rest) - 1) / 2
	p := rest[2:half]
	if rest[half:] != " b/"+p {
		return ""
	}
	return p
}
