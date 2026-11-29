package codereview

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
)

// ErrInvalidRevision is returned for a base or head revision that could be
// mistaken for a git option or contains whitespace or control characters.
var ErrInvalidRevision = errors.New("invalid revision")

// ErrInvalidInstructionsPath is returned for an instructions path that is not
// a clean, relative path inside the repository.
var ErrInvalidInstructionsPath = errors.New("instructions must be a clean repo-relative path without '..'")

// Validate checks the request's caller-supplied strings before anything runs,
// so callers can reject a bad request synchronously.
func (r Request) Validate() error {
	if _, err := ParseMode(string(r.Mode)); err != nil {
		return err
	}
	for _, rev := range []string{r.Base, r.Head} {
		if err := validateRevision(rev); err != nil {
			return err
		}
	}
	if r.Instructions != "" && !isRepoRelativePath(r.Instructions) {
		return fmt.Errorf("%w: %q", ErrInvalidInstructionsPath, r.Instructions)
	}
	return validateReferences(r.References)
}

// validateRevision accepts the empty string (the default) and any revision
// that cannot be parsed as a git option.
func validateRevision(rev string) error {
	if strings.HasPrefix(rev, "-") || strings.ContainsFunc(rev, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c)
	}) {
		return fmt.Errorf("%w: %q", ErrInvalidRevision, rev)
	}
	return nil
}

// isRepoRelativePath reports whether p is a clean, relative, slash-separated
// path that stays inside the repository root.
func isRepoRelativePath(p string) bool {
	if p == "" || strings.Contains(p, `\`) || path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	return p != "." && p != ".." && !strings.HasPrefix(p, "../")
}
