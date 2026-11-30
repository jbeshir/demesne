package codereview

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{
		"": ModeStandard, "quick": ModeQuick, "standard": ModeStandard, "deep": ModeDeep,
	} {
		got, err := ParseMode(in)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	for _, in := range []string{"Quick", "Deep", "fast"} {
		_, err := ParseMode(in)
		require.ErrorIs(t, err, ErrUnknownMode, in)
	}
}

func TestIsRepoRelativePath(t *testing.T) {
	for _, p := range []string{testInstructions, "docs/rules.md", "a/b/c.go"} {
		assert.True(t, isRepoRelativePath(p), p)
	}
	for _, p := range []string{"", ".", "..", "../x", "/abs", "a/../b", "./a", "a//b", `a\b`} {
		assert.False(t, isRepoRelativePath(p), p)
	}
}
