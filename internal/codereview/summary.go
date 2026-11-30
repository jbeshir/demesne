package codereview

import "github.com/jbeshir/demesne/internal/agents"

// Summary is review.json: the run's metadata alongside findings.json.
type Summary struct {
	Mode     Mode   `json:"mode"`
	Provider string `json:"provider"`
	BaseRef  string `json:"base_ref"`
	BaseSHA  string `json:"base_sha"`
	HeadSHA  string `json:"head_sha"`
	// Stages lists every planned stage and the model it ran on.
	Stages       []StageRun         `json:"stages"`
	CachedStages []string           `json:"cached_stages"`
	FailedStages []StageFailure     `json:"failed_stages"`
	Dropped      []DroppedFinding   `json:"dropped"`
	Dependencies []DependencyStatus `json:"dependencies"`
	// Instructions is present when the request named an instructions file.
	Instructions *InstructionsFile `json:"instructions,omitempty"`
	References   References        `json:"references"`
	Docs         DocsReport        `json:"docs"`
}

// StageRun is one planned stage.
type StageRun struct {
	ID    string           `json:"id"`
	Model agents.ModelName `json:"model"`
}

// StageFailure is a stage that produced no usable output.
type StageFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

func newSummary(req Request, prep Prepared, outcomes []stageOutcome, dropped []DroppedFinding) Summary {
	s := Summary{
		Mode:         req.Mode,
		Provider:     req.Agent.Name(),
		BaseRef:      prep.BaseRef,
		BaseSHA:      prep.BaseSHA,
		HeadSHA:      prep.HeadSHA,
		Stages:       make([]StageRun, 0, len(outcomes)),
		CachedStages: []string{},
		FailedStages: []StageFailure{},
		Dropped:      dropped,
		Dependencies: prep.Dependencies,
		Instructions: prep.Instructions,
		References:   prep.References,
		Docs:         prep.Docs,
	}
	for _, o := range outcomes {
		s.Stages = append(s.Stages, StageRun{ID: o.Spec.ID, Model: o.Spec.Model})
		switch {
		case o.Err != nil:
			s.FailedStages = append(s.FailedStages, StageFailure{ID: o.Spec.ID, Error: o.Err.Error()})
		case o.Cached:
			s.CachedStages = append(s.CachedStages, o.Spec.ID)
		}
	}
	return s
}
