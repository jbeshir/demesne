package codereview

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
)

// prepareScript is the in-sandbox prepare step (see prepare.sh).
//
//go:embed prepare.sh
var prepareScript []byte

// depsScript is the in-sandbox dependency resolution step (see deps.sh).
//
//go:embed deps.sh
var depsScript []byte

// assets are the prompts and stage output schemas copied into each review
// directory, where the stages read them.
//
//go:embed prompts/*.md schemas/*.json
var assets embed.FS

// Asset directories and file names within the review directory.
const (
	promptsDir        = "prompts"
	schemasDir        = "schemas"
	prepareScriptName = "prepare.sh"
	depsScriptName    = "deps.sh"
	contextPrompt     = "_context.md"
	generalistPrompt  = "finder_generalist.md"
	designPrompt      = "finder_design.md"
	lensPrompt        = "_lens.md"
	routerPrompt      = "router.md"
	clusterPrompt     = "cluster.md"
	verifierPrompt    = "verifier_refute.md"
	findingsSchema    = "findings.json"
	routerSchema      = "router.json"
	clusterSchema     = "cluster.json"
	verdictSchema     = "verdict.json"
)

// promptsDigest is the sha256 over every embedded asset and the prepare
// and deps scripts, so editing any of them invalidates earlier checkpoints.
var promptsDigest = digestAssets()

// compactSchemas holds each embedded schema compacted for inline argv use.
var compactSchemas = loadCompactSchemas()

func digestAssets() string {
	h := sha256.New()
	h.Write(prepareScript)
	h.Write(depsScript)
	err := fs.WalkDir(assets, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := assets.ReadFile(name)
		if err != nil {
			return err
		}
		h.Write([]byte(name))
		h.Write(data)
		return nil
	})
	if err != nil {
		panic(fmt.Sprintf("codereview: digest embedded assets: %v", err))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func loadCompactSchemas() map[string]json.RawMessage {
	entries, err := assets.ReadDir(schemasDir)
	if err != nil {
		panic(fmt.Sprintf("codereview: read embedded schemas: %v", err))
	}
	out := make(map[string]json.RawMessage, len(entries))
	for _, e := range entries {
		data, err := assets.ReadFile(path.Join(schemasDir, e.Name()))
		if err != nil {
			panic(fmt.Sprintf("codereview: read schema %s: %v", e.Name(), err))
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, data); err != nil {
			panic(fmt.Sprintf("codereview: schema %s is not JSON: %v", e.Name(), err))
		}
		out[e.Name()] = buf.Bytes()
	}
	return out
}

// writeAssets copies the prepare and deps scripts, prompts and schemas into
// the review directory.
func writeAssets(review *os.Root) error {
	for name, data := range map[string][]byte{prepareScriptName: prepareScript, depsScriptName: depsScript} {
		if err := review.WriteFile(name, data, filePerm); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	for _, dir := range []string{promptsDir, schemasDir} {
		if err := copyAssetDir(review, dir); err != nil {
			return err
		}
	}
	return nil
}

func copyAssetDir(review *os.Root, dir string) error {
	if err := review.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	entries, err := assets.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read embedded %s: %w", dir, err)
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		data, err := assets.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read embedded %s: %w", name, err)
		}
		if err := review.WriteFile(name, data, filePerm); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}
