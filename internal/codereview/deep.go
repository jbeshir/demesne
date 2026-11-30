package codereview

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/jbeshir/demesne/internal/agents"
)

// reviewRun is every stage a review ran and the report built from them.
type reviewRun struct {
	// finders are the finder stages, whose success decides the exit code.
	finders []stageOutcome
	// stages are every stage in run order, finders included.
	stages []stageOutcome
	report report
}

// finderReview runs the finders and merges their candidates (quick and
// standard modes).
func (r stageRunner) finderReview(ctx context.Context, finders []stageSpec) reviewRun {
	outcomes := r.runAll(ctx, finders)
	return reviewRun{finders: outcomes, stages: outcomes, report: buildReport(outcomes, r.progress)}
}

// deepReview runs deep mode: the planned finders and the router at once,
// the lenses the router selects as soon as it answers, then a citation
// screen, clustering, and one refute verifier per cluster for the
// verifyBudget highest-ranked clusters (the rest are dropped as over
// budget). Refuted clusters are dropped.
func (r stageRunner) deepReview(
	ctx context.Context, planned []stageSpec, tiers agents.ModelTiers, g groundingSources,
) reviewRun {
	fixed, router, lensOutcomes := r.find(ctx, planned, tiers.Cheap)
	finders := slices.Concat(fixed, lensOutcomes)
	stages := slices.Concat(fixed, []stageOutcome{router}, lensOutcomes)

	cands, dropped := screenCandidates(finders, r.progress)
	cands, uncited := screenCitations(r.review, cands, g)
	dropped = append(dropped, uncited...)

	clusters, clustering := r.clusterCandidates(ctx, cands, tiers.Cheap)
	clusters, unverified := capVerification(clusters)
	dropped = append(dropped, unverified...)
	verdicts := r.runAll(ctx, verifySpecs(clusters, tiers.Strong))
	findings, refuted := applyVerdicts(clusters, verdicts)
	return reviewRun{
		finders: finders,
		stages:  slices.Concat(stages, clustering, verdicts),
		report:  finishReport(findings, append(dropped, refuted...)),
	}
}

// find runs the planned finders alongside the router, and the lenses the
// router selects once it answers, all through the runner's shared slots.
func (r stageRunner) find(
	ctx context.Context, planned []stageSpec, cheap agents.ModelName,
) (fixed []stageOutcome, router stageOutcome, lensOutcomes []stageOutcome) {
	var wg sync.WaitGroup
	wg.Go(func() { fixed = r.runAll(ctx, planned) })
	wg.Go(func() {
		router = r.run(ctx, routerSpec(cheap))
		lensOutcomes = r.runAll(ctx, routedLensSpecs(router, cheap, r.progress))
	})
	wg.Wait()
	return fixed, router, lensOutcomes
}

// clusterCandidates groups cands into one cluster per underlying issue.
// With fewer than two candidates there is nothing to group and no stage
// runs; a failed cluster stage leaves every candidate a singleton. The
// cluster stage's outcome, if it ran, is returned alongside.
func (r stageRunner) clusterCandidates(
	ctx context.Context, cands []candidate, model agents.ModelName,
) ([]cluster, []stageOutcome) {
	if len(cands) < 2 {
		return repairClusters(nil, cands), nil
	}
	outcome := r.run(ctx, clusterSpec(cands, model))
	var raw []rawCluster
	if outcome.Err == nil {
		if out, err := decodeClusters(outcome.Output); err == nil {
			raw = out.Clusters
		}
	} else {
		r.progress.logf("%s: every candidate stays a singleton", stageCluster)
	}
	return repairClusters(raw, cands), []stageOutcome{outcome}
}

// screenCitations drops candidates whose evidence cites only locations
// that do not exist, and the integration lens's candidates that cite no
// reference (file or URL), fetched document or dependency source for their
// external claim.
func screenCitations(review *os.Root, cands []candidate, g groundingSources) ([]candidate, []DroppedFinding) {
	var kept []candidate
	var dropped []DroppedFinding
	for _, c := range cands {
		cites := checkCitations(review, c.Evidence, g)
		switch {
		case len(cites.Unresolved) > 0 && len(cites.Resolved) == 0:
			dropped = append(dropped, droppedCandidate(c, dropUnresolvedCitation,
				"cited locations do not exist: "+strings.Join(cites.Unresolved, ", ")))
		case c.Stage == lensStagePrefix+lensIntegration && !cites.grounded(g.urls):
			dropped = append(dropped, droppedCandidate(c, dropUngrounded,
				"cites no reference URL or file, fetched document or module@version/path:line"))
		default:
			kept = append(kept, c)
		}
	}
	return kept, dropped
}
