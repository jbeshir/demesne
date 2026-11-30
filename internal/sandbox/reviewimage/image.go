// Package reviewimage builds the image sandbox_code_review runs in: the
// review's agent image with git and the Go toolchain layered on top. The
// agent image ref is a build arg, which agentcommon.ImageBuilder folds into
// the tag, so the review image rebuilds whenever the agent image or the
// embedded Dockerfile changes.
package reviewimage

import (
	"context"
	"sync"

	"github.com/jbeshir/demesne/internal/agents/agentcommon"
)

// agentImageArg is the Dockerfile ARG naming the base agent image.
const agentImageArg = "AGENT_IMAGE"

var (
	buildersMu sync.Mutex
	builders   = map[string]*agentcommon.ImageBuilder{}
)

// Ensure builds the review image for agentImage (a local image ref, as
// returned by an agent's EnsureImage) if it isn't already present and
// returns its ref. Safe for concurrent first-callers.
func Ensure(ctx context.Context, agentImage string) (string, error) {
	return builderFor(agentImage).Ensure(ctx)
}

// builderFor returns the one cached builder for agentImage, so concurrent
// reviews on the same agent image share its build lock.
func builderFor(agentImage string) *agentcommon.ImageBuilder {
	buildersMu.Lock()
	defer buildersMu.Unlock()
	if b, ok := builders[agentImage]; ok {
		return b
	}
	b := &agentcommon.ImageBuilder{
		Repo:       "demesne-review",
		TmpPrefix:  "demesne-review-build-*",
		Dockerfile: dockerfileBytes,
		BuildArgs: func(context.Context) (map[string]string, error) {
			return map[string]string{agentImageArg: agentImage}, nil
		},
	}
	builders[agentImage] = b
	return b
}
