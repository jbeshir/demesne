package codereview

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jbeshir/demesne/internal/agents"
)

// cacheKeyLen is how many hex digits of the key name a checkpoint directory.
const cacheKeyLen = 16

// cacheKeyInput is everything that makes two reviews the same review.
// Per-stage inputs (model, prompt, context) are checked separately through
// each checkpoint's input digest.
type cacheKeyInput struct {
	RepoIdentity  string `json:"repo_identity"`
	BaseSHA       string `json:"base_sha"`
	HeadSHA       string `json:"head_sha"`
	Mode          Mode   `json:"mode"`
	Provider      string `json:"provider"`
	PromptsDigest string `json:"prompts_digest"`
}

// cacheKey names a review's checkpoint directory.
func cacheKey(in cacheKeyInput) string {
	data, err := json.Marshal(in)
	if err != nil {
		panic(fmt.Sprintf("codereview: encode cache key: %v", err))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:cacheKeyLen]
}

// inputDigest identifies exactly what a stage was asked (including its input
// file), independent of the job's paths: a checkpoint is reused only for the
// same digest.
func inputDigest(spec stageSpec, contextDigest string) string {
	data, err := json.Marshal(struct {
		Model   agents.ModelName `json:"model"`
		Prompt  string           `json:"prompt"`
		Schema  string           `json:"schema"`
		Context string           `json:"context"`
		Input   json.RawMessage  `json:"input"`
	}{spec.Model, stagePrompt(reviewDirToken, spec), spec.Schema, contextDigest, spec.Input})
	if err != nil {
		panic(fmt.Sprintf("codereview: encode input digest: %v", err))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// checkpoint is one completed stage's saved output.
type checkpoint struct {
	StageID     string           `json:"stage_id"`
	Model       agents.ModelName `json:"model"`
	InputDigest string           `json:"input_digest"`
	Output      json.RawMessage  `json:"output"`
}

// checkpointStore is one review's checkpoint directory on the host.
type checkpointStore struct {
	root *os.Root
}

func openCheckpointStore(cacheHost, key string) (checkpointStore, error) {
	root, err := openRootDir(filepath.Join(cacheHost, key))
	if err != nil {
		return checkpointStore{}, fmt.Errorf("checkpoint store: %w", err)
	}
	return checkpointStore{root: root}, nil
}

// load returns stage id's saved output when its input digest matches.
func (s checkpointStore) load(id, digest string) (json.RawMessage, bool) {
	data, err := s.root.ReadFile(id + ".json")
	if err != nil {
		return nil, false
	}
	var c checkpoint
	if json.Unmarshal(data, &c) != nil || c.InputDigest != digest || len(c.Output) == 0 {
		return nil, false
	}
	return c.Output, true
}

// save writes c atomically (temp file, then rename), so a concurrent or
// interrupted run never sees a partial checkpoint.
func (s checkpointStore) save(c checkpoint) error {
	data, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	name := c.StageID + ".json"
	tmp := name + ".tmp-" + rand.Text()
	if err := s.root.WriteFile(tmp, data, filePerm); err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	if err := s.root.Rename(tmp, name); err != nil {
		_ = s.root.Remove(tmp)
		return fmt.Errorf("commit checkpoint: %w", err)
	}
	return nil
}

func (s checkpointStore) close() { _ = s.root.Close() }
