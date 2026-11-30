package reviewimage

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDockerfile_LayersGoAndGitOnAgentImage(t *testing.T) {
	dockerfile := string(dockerfileBytes)

	argAt := strings.Index(dockerfile, "ARG AGENT_IMAGE")
	firstFromAt := strings.Index(dockerfile, "\nFROM ")
	require.GreaterOrEqual(t, argAt, 0)
	require.GreaterOrEqual(t, firstFromAt, 0)
	assert.Less(t, argAt, firstFromAt, "ARG must precede the first FROM to be usable in FROM")

	assert.Contains(t, dockerfile, "FROM golang:1.27 AS go")
	assert.Contains(t, dockerfile, "FROM ${AGENT_IMAGE}")
	assert.Contains(t, dockerfile, "COPY --from=go /usr/local/go /usr/local/go")
	assert.Contains(t, dockerfile, "apt-get install -y --no-install-recommends git")
	assert.Contains(t, dockerfile, "PATH=/usr/local/go/bin:$PATH")
	assert.Contains(t, dockerfile, "GOTOOLCHAIN=auto")
}

func TestBuilderFor_FoldsAgentImageIntoBuildArgs(t *testing.T) {
	b := builderFor("demesne-claude-code:0123456789ab")

	assert.Equal(t, "demesne-review", b.Repo)
	assert.Equal(t, dockerfileBytes, b.Dockerfile)
	require.NotNil(t, b.BuildArgs)
	args, err := b.BuildArgs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"AGENT_IMAGE": "demesne-claude-code:0123456789ab"}, args)
}

func TestBuilderFor_CachesPerAgentImage(t *testing.T) {
	claude := builderFor("demesne-claude-code:aaaaaaaaaaaa")
	codex := builderFor("demesne-codex:bbbbbbbbbbbb")

	assert.Same(t, claude, builderFor("demesne-claude-code:aaaaaaaaaaaa"))
	assert.NotSame(t, claude, codex)
}
