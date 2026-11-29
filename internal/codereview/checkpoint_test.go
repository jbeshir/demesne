package codereview

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckpointStore_RoundTripAndDigestMismatchIsMiss(t *testing.T) {
	store, err := openCheckpointStore(t.TempDir(), "abc")
	require.NoError(t, err)
	defer store.close()
	output := json.RawMessage(`{"findings":[]}`)
	require.NoError(t, store.save(checkpoint{StageID: stageGeneralist, Model: testCheap, InputDigest: "d1", Output: output}))

	got, ok := store.load(stageGeneralist, "d1")
	require.True(t, ok)
	assert.JSONEq(t, string(output), string(got))

	_, ok = store.load(stageGeneralist, "d2")
	assert.False(t, ok)
	_, ok = store.load(stageDesign, "d1")
	assert.False(t, ok)
}

func TestCacheKey_StableAndSensitive(t *testing.T) {
	base := cacheKeyInput{
		RepoIdentity: "/repo", BaseSHA: testBaseSHA, HeadSHA: testHeadSHA,
		Mode: ModeQuick, Provider: testProvider, PromptsDigest: "p",
	}
	key := cacheKey(base)
	assert.Len(t, key, cacheKeyLen)
	assert.Equal(t, key, cacheKey(base))

	edits := map[string]func(*cacheKeyInput){
		"repo":     func(in *cacheKeyInput) { in.RepoIdentity = "/other" },
		"base":     func(in *cacheKeyInput) { in.BaseSHA = testHeadSHA },
		"head":     func(in *cacheKeyInput) { in.HeadSHA = testBaseSHA },
		"mode":     func(in *cacheKeyInput) { in.Mode = ModeStandard },
		"provider": func(in *cacheKeyInput) { in.Provider = "other" },
		"prompts":  func(in *cacheKeyInput) { in.PromptsDigest = "q" },
	}
	for name, edit := range edits {
		in := base
		edit(&in)
		assert.NotEqual(t, key, cacheKey(in), name)
	}
}

func TestInputDigest_IndependentOfReviewDirButSensitiveToInputs(t *testing.T) {
	spec := planStages(ModeQuick, testTiers, "", false)[0]
	digest := inputDigest(spec, "ctx")
	assert.Equal(t, digest, inputDigest(spec, "ctx"))
	assert.NotEqual(t, digest, inputDigest(spec, "other-ctx"))
	other := spec
	other.Model = testStrong
	assert.NotEqual(t, digest, inputDigest(other, "ctx"))
	withInput := spec
	withInput.Input = json.RawMessage(`{"id":"c1"}`)
	assert.NotEqual(t, digest, inputDigest(withInput, "ctx"))
}
