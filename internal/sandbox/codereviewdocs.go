package sandbox

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"

	"github.com/jbeshir/demesne/internal/codereview"
)

// errDocResearchExited is returned when a docs research job's agent exits
// non-zero.
var errDocResearchExited = errors.New("docs research job exited non-zero")

// researchDocsOutputFormat is the output contract a docs research job's
// context file states; the prompt gives the exact header.
const researchDocsOutputFormat = "markdown files, each starting with the source header the prompt gives"

// reviewDocFetcher runs a review's docs research jobs as isolated research
// children of the review: open egress, no /in mounts and a fresh private
// /workspace, with /out nested at <review out>/child/<job>. Their
// results.json therefore rolls into the review's total_usage_usd.
type reviewDocFetcher struct {
	runner *Runner
	review *spawnContext
}

// Fetch implements codereview.DocFetcher. It runs the job to completion
// under ctx, so cancelling the review cancels its research jobs.
func (f reviewDocFetcher) Fetch(ctx context.Context, job codereview.DocJob) (string, error) {
	res, err := f.runner.runAgent(ctx, researchDocSpec(job, f.review))
	if err != nil {
		return "", fmt.Errorf("docs research %s: %w", job.Name, err)
	}
	return researchDocsDir(res)
}

// reviewSpawnContext is the spawning context a review's docs jobs nest
// under. It is not registered in the ChildRegistry: the review sandbox has
// no demesne tools. bgJobID is the review's background job, or "" for a
// blocking review.
func reviewSpawnContext(layout sandboxLayout, bgJobID JobID) *spawnContext {
	return &spawnContext{
		workspaceHost:  layout.workspaceHost,
		outHost:        layout.outHost,
		depth:          layout.depth,
		bgJobID:        bgJobID,
		usedNames:      map[string]bool{},
		siblingOutputs: map[string]string{},
	}
}

// researchDocSpec is the agent spec for one docs job: the same isolated,
// open-egress research child that sandbox_research spawns, attributed to
// the review's background job. The prompt is the job's alone, so it
// carries only a URL or a dependency's name and versions.
func researchDocSpec(job codereview.DocJob, review *spawnContext) internalAgentSpec {
	return internalAgentSpec{
		model:        string(job.Model),
		prompt:       job.Prompt,
		egress:       EgressOpen,
		tool:         ToolSandboxResearch,
		child:        &childSpawn{name: job.Name, parent: review, isolated: true},
		outputPath:   path.Join(mountOut, codereview.ResearchOutDocs) + "/",
		outputFormat: researchDocsOutputFormat,
		bgSelf:       review.bgJobID,
	}
}

// researchDocsDir is the host directory holding a finished docs job's
// documents.
func researchDocsDir(res AgentResult) (string, error) {
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%w: exit %d", errDocResearchExited, res.ExitCode)
	}
	return filepath.Join(res.OutputPath, codereview.ResearchOutDocs), nil
}
