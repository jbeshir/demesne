package codereview

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
)

// ErrInvalidReference is returned for a reference that is neither an
// http(s) URL nor a clean repo-relative path.
var ErrInvalidReference = errors.New("reference must be an http(s) URL or a clean repo-relative path without '..'")

// References is prepare.json's account of the request's references: the
// documents and specs the change must agree with.
type References struct {
	// Files are the referenced repo-relative paths that exist at head.
	Files []string `json:"files"`
	// MissingFiles are referenced paths absent at head; the review
	// continues without them.
	MissingFiles []string `json:"missing_files"`
	// URLs are the referenced http(s) URLs, deduplicated. Stages have no
	// web access; a URL is fetched into docs/ only when docs fetching runs
	// (see DocsReport).
	URLs []string `json:"urls"`
}

// validateReferences checks every reference is an http(s) URL or a clean
// repo-relative path.
func validateReferences(refs []string) error {
	for _, ref := range refs {
		if !isReferenceURL(ref) && !isRepoRelativePath(ref) {
			return fmt.Errorf("%w: %q", ErrInvalidReference, ref)
		}
	}
	return nil
}

// isReferenceURL reports whether ref is an absolute http(s) URL with a host
// and no whitespace or control characters, so it renders safely as one
// token in the stage context.
func isReferenceURL(ref string) bool {
	if strings.ContainsFunc(ref, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return false
	}
	u, err := url.Parse(ref)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// resolveReferences sorts validated references into URLs and head files
// that exist or are missing.
func resolveReferences(review *os.Root, refs []string) References {
	out := References{Files: []string{}, MissingFiles: []string{}, URLs: referenceURLs(refs)}
	for _, ref := range refs {
		switch {
		case isReferenceURL(ref):
			continue
		case existsAtHead(review, ref):
			out.Files = append(out.Files, ref)
		default:
			out.MissingFiles = append(out.MissingFiles, ref)
		}
	}
	return out
}

// referenceURLs are refs' http(s) URLs, deduplicated, in order.
func referenceURLs(refs []string) []string {
	urls := []string{}
	for _, ref := range refs {
		if isReferenceURL(ref) && !slices.Contains(urls, ref) {
			urls = append(urls, ref)
		}
	}
	return urls
}

// existsAtHead reports whether the repo-relative path p exists in head/,
// without following links out of the review directory.
func existsAtHead(review *os.Root, p string) bool {
	_, err := review.Stat(path.Join(headDir, p))
	return err == nil
}
