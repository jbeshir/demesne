package codereview

import (
	"errors"
	"fmt"
)

// Mode selects which stages a review runs.
type Mode string

const (
	// ModeQuick runs one generalist finder on the provider's cheap tier.
	ModeQuick Mode = "quick"
	// ModeStandard runs the generalist on the strong tier, plus the advisory
	// design finder when requested.
	ModeStandard Mode = "standard"
	// ModeDeep runs the standard finders plus router-selected lenses, then
	// clusters the candidates and drops every cluster a refute verifier
	// disproves.
	ModeDeep Mode = "deep"
)

// ErrUnknownMode is returned by ParseMode for a name that is not a supported
// mode.
var ErrUnknownMode = errors.New("unknown review mode")

// ParseMode parses a mode name; the empty string selects ModeStandard.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case "":
		return ModeStandard, nil
	case ModeQuick, ModeStandard, ModeDeep:
		return m, nil
	default:
		return "", fmt.Errorf("%w %q (want %s, %s or %s)", ErrUnknownMode, s, ModeQuick, ModeStandard, ModeDeep)
	}
}
