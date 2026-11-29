package codereview

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/jbeshir/demesne/internal/agents"
)

// clusterTriggerLimit bounds each candidate's trigger in the cluster
// stage's input, which needs the gist rather than the full report.
const clusterTriggerLimit = 400

// clusterCandidate is one candidate as the cluster stage sees it.
type clusterCandidate struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Path     string `json:"path"`
	Lines    [2]int `json:"lines"`
	Kind     string `json:"kind"`
	Category string `json:"category"`
	Trigger  string `json:"trigger"`
}

// rawCluster is one cluster as the cluster stage reported it
// (schemas/cluster.json).
type rawCluster struct {
	Members     []string `json:"members"`
	Title       string   `json:"title"`
	Path        string   `json:"path"`
	LineStart   int      `json:"line_start"`
	LineEnd     int      `json:"line_end"`
	Kind        string   `json:"kind"`
	Description string   `json:"description"`
}

type clusterOutput struct {
	Clusters []rawCluster `json:"clusters"`
}

func decodeClusters(raw json.RawMessage) (clusterOutput, error) {
	var out clusterOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return clusterOutput{}, fmt.Errorf("%w: %w", ErrMalformedOutput, err)
	}
	return out, nil
}

// cluster is one underlying issue: the candidates reporting it and its
// canonical location and description.
type cluster struct {
	// CID is "c1", "c2", ... in cluster order.
	CID       string
	Members   []candidate
	Title     string
	Path      string
	LineStart int
	LineEnd   int
	// Kind is defect when any member is a defect, else advisory.
	Kind        string
	Description string
}

// clusterSpec is the stage grouping cands into one cluster per underlying
// issue; its input file lists the candidates.
func clusterSpec(cands []candidate, model agents.ModelName) stageSpec {
	summaries := make([]clusterCandidate, len(cands))
	for i, c := range cands {
		summaries[i] = clusterCandidate{
			ID: c.ID, Title: c.Title, Path: c.Path, Lines: [2]int{c.LineStart, c.LineEnd},
			Kind: c.Kind, Category: c.Category, Trigger: truncateRunes(c.Trigger, clusterTriggerLimit),
		}
	}
	return stageSpec{
		ID:    stageCluster,
		Reads: []string{promptsDir + "/" + clusterPrompt},
		Task: "follow it. The candidates are in REVIEW_DIR/" + inputPath(stageCluster) +
			". Return the clusters as the structured output.",
		Model:  model,
		Schema: clusterSchema,
		Input:  mustJSON(summaries),
	}
}

// repairClusters makes a clustering usable whatever the cluster stage
// returned: unknown and repeated member ids are dropped, clusters left
// empty are removed, every unclustered candidate becomes a singleton, and
// cids are assigned in order. A cluster's kind is recomputed from its
// members, and an unusable location falls back to its first member's.
// raw is nil when the cluster stage failed or was skipped, which yields
// all singletons.
func repairClusters(raw []rawCluster, cands []candidate) []cluster {
	byID := make(map[string]candidate, len(cands))
	for _, c := range cands {
		byID[c.ID] = c
	}
	seen := map[string]bool{}
	var out []cluster
	for _, rc := range raw {
		var members []candidate
		for _, id := range rc.Members {
			if c, ok := byID[id]; ok && !seen[id] {
				seen[id] = true
				members = append(members, c)
			}
		}
		if len(members) > 0 {
			out = append(out, repairedCluster(rc, members))
		}
	}
	for _, c := range cands {
		if !seen[c.ID] {
			out = append(out, singleton(c))
		}
	}
	for i := range out {
		out[i].CID = "c" + strconv.Itoa(i+1)
	}
	return out
}

func repairedCluster(rc rawCluster, members []candidate) cluster {
	cl := cluster{
		Members: members, Title: rc.Title, Path: rc.Path, LineStart: rc.LineStart, LineEnd: rc.LineEnd,
		Kind: KindAdvisory, Description: rc.Description,
	}
	if slices.ContainsFunc(members, func(c candidate) bool { return c.Kind == KindDefect }) {
		cl.Kind = KindDefect
	}
	first := members[0]
	if cl.Title == "" {
		cl.Title = first.Title
	}
	if cl.Description == "" {
		cl.Description = first.Trigger
	}
	if !isRepoRelativePath(cl.Path) || cl.LineStart < 1 || cl.LineEnd < cl.LineStart {
		cl.Path, cl.LineStart, cl.LineEnd = first.Path, first.LineStart, first.LineEnd
	}
	return cl
}

func singleton(c candidate) cluster {
	return cluster{
		Members: []candidate{c}, Title: c.Title, Path: c.Path, LineStart: c.LineStart, LineEnd: c.LineEnd,
		Kind: c.Kind, Description: c.Trigger,
	}
}

// truncateRunes cuts s to at most limit runes.
func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}

// mustJSON encodes a stage input built from decoded stage outputs, which
// always encodes.
func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("codereview: encode stage input: %v", err))
	}
	return data
}
