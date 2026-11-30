package codereview

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jbeshir/demesne/internal/agents"
)

const (
	testCheap        agents.ModelName = "cheap-model"
	testStrong       agents.ModelName = "strong-model"
	testHeadSHA                       = "1111111111111111111111111111111111111111"
	testBaseSHA                       = "2222222222222222222222222222222222222222"
	testBaseRef                       = "refs/heads/main"
	testProvider                      = "fake-provider"
	testRepoSandbox                   = "/in/repo"
	testCandidateID                   = "generalist#1"
	testFile                          = "sum.go"
	testInstructions                  = "CLAUDE.md"
	testHeadGoMod                     = "head/go.mod"
	testV050                          = "v0.5.0"
	testV060                          = "v0.6.0"
	testV100                          = "v1.0.0"
	testNPM100                        = "1.0.0"
	testReact182                      = "18.2.0"
	testSpecURL                       = "https://b.example/spec"
	testURL1                          = "https://a.example/1"
	testReact                         = "react"
)

// fakeAgent passes the stage prompt through argv and treats the whole
// transcript as the structured answer.
type fakeAgent struct{}

func (fakeAgent) Name() string { return testProvider }

func (fakeAgent) StructuredCommand(req agents.StructuredRequest) []string {
	return []string{"fake-agent", string(req.Model), req.SchemaPath, req.Prompt}
}

func (fakeAgent) StructuredOutput(transcript []byte) (json.RawMessage, error) {
	if !json.Valid(transcript) {
		return nil, fmt.Errorf("%w: not JSON", agents.ErrNoStructuredOutput)
	}
	return transcript, nil
}

func (fakeAgent) ModelTiers() agents.ModelTiers {
	return agents.ModelTiers{Cheap: testCheap, Strong: testStrong}
}

// stageHandler plays one stage: it writes the transcript and returns the
// exit code.
type stageHandler func(inv Invocation) int

// fakeExecutor runs script and stage invocations in-process. Tests use
// identical sandbox and host paths, so handlers write to inv paths directly.
// A nil deps handler exits 0.
type fakeExecutor struct {
	t       *testing.T
	prepare stageHandler
	deps    stageHandler
	stages  map[string]stageHandler

	mu          sync.Mutex
	stageCalls  []Invocation
	scriptCalls []string
}

func (f *fakeExecutor) Run(_ context.Context, inv Invocation) (int, error) {
	for _, dir := range []string{inv.Dir, path.Dir(inv.Stdout), path.Dir(inv.Stderr)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return 0, err
		}
	}
	if inv.Argv[0] == "sh" {
		return f.runScript(inv), nil
	}
	if !inv.AgentCredentials {
		f.t.Errorf("stage in %s must run with the agent's credentials", inv.Dir)
	}
	f.mu.Lock()
	f.stageCalls = append(f.stageCalls, inv)
	f.mu.Unlock()
	handler, ok := f.stages[path.Base(inv.Dir)]
	if !ok {
		f.t.Errorf("unexpected stage invocation in %s", inv.Dir)
		return 1, nil
	}
	return handler(inv), nil
}

// runScript plays prepare.sh or deps.sh, which must run without the agent's
// credentials, recording the script's name.
func (f *fakeExecutor) runScript(inv Invocation) int {
	name := path.Base(inv.Argv[1])
	if inv.AgentCredentials {
		f.t.Errorf("%s must run without the agent's credentials", name)
	}
	f.mu.Lock()
	f.scriptCalls = append(f.scriptCalls, name)
	f.mu.Unlock()
	switch name {
	case prepareScriptName:
		return f.prepare(inv)
	case depsScriptName:
		if f.deps == nil {
			return 0
		}
		return f.deps(inv)
	}
	f.t.Errorf("unexpected script %s", name)
	return 1
}

// stageCallsIn lists the stage ids invoked, in call order.
func (f *fakeExecutor) stageCallsIn() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, len(f.stageCalls))
	for i, inv := range f.stageCalls {
		ids[i] = path.Base(inv.Dir)
	}
	return ids
}

func (f *fakeExecutor) stageCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.stageCalls)
}

// prepareFixture is what the fake prepare script writes.
type prepareFixture struct {
	headSHA   string
	diff      string
	headFiles map[string]string
	baseFiles map[string]string
	deps      map[string]string
	// reviewFiles are other review-directory files (e.g. module-cache
	// source), by review-relative path.
	reviewFiles map[string]string
}

func defaultPrepareFixture() prepareFixture {
	return prepareFixture{
		headSHA: testHeadSHA,
		diff:    "diff --git a/sum.go b/sum.go\n--- a/sum.go\n+++ b/sum.go\n@@ -1 +1 @@\n-a\n+b\n",
		headFiles: map[string]string{
			goModName: "module example.com/sum\n\ngo 1.22\n",
			testFile:  "package sum\n",
		},
		baseFiles: map[string]string{testFile: "package sum\n"},
	}
}

// handler writes the fixture into the review dir named by prepare.sh's
// first argument.
func (p prepareFixture) handler(t *testing.T) stageHandler {
	return func(inv Invocation) int {
		review := inv.Argv[2]
		files := map[string]string{
			"meta/head_sha": p.headSHA,
			"meta/base_sha": testBaseSHA,
			"meta/base_ref": testBaseRef,
			"pr.diff":       p.diff,
		}
		for name, data := range p.headFiles {
			files[path.Join(headDir, name)] = data
		}
		for name, data := range p.baseFiles {
			files[path.Join(baseDir, name)] = data
		}
		for eco, status := range p.deps {
			files[path.Join(depsDir, eco+".status")] = status + "\n"
		}
		for name, data := range p.reviewFiles {
			files[name] = data
		}
		for name, data := range files {
			writeTestFile(t, filepath.Join(review, name), data)
		}
		return 0
	}
}

// exitPrepare is a prepare script that fails with code after writing
// stderr.
func exitPrepare(t *testing.T, code int, stderr string) stageHandler {
	return func(inv Invocation) int {
		writeTestFile(t, inv.Stderr, stderr)
		return code
	}
}

// answer is a stage that succeeds with findings.
func answer(t *testing.T, findings ...candidateFinding) stageHandler {
	return func(inv Invocation) int {
		writeTestFile(t, inv.Stdout, string(mustFindingsJSON(t, findings...)))
		return 0
	}
}

// failStage is a stage whose CLI exits non-zero.
func failStage(inv Invocation) int { return 2 }

func sampleCandidate() candidateFinding {
	return candidateFinding{
		Title: "Loop skips the first element", Path: testFile, LineStart: 3, LineEnd: 4, Severity: 1,
		Kind: KindDefect, Category: "logic", Trigger: "Sum([]int{1}) returns 0", Evidence: "sum.go:3 `i := 1`",
		Introduced: true, Confidence: 0.9,
	}
}

func writeTestFile(t *testing.T, name, data string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o750))
	require.NoError(t, os.WriteFile(name, []byte(data), 0o600))
}

func readTestFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS(dir), name)
	require.NoError(t, err)
	return data
}

// testPaths uses the same directories as both sandbox and host paths.
func testPaths(t *testing.T, cache string) Paths {
	t.Helper()
	review := filepath.Join(t.TempDir(), "review")
	out := filepath.Join(t.TempDir(), "out")
	return Paths{
		ReviewSandbox: review, ReviewHost: review,
		OutSandbox: out, OutHost: out,
		CacheHost:        cache,
		StageWorkSandbox: filepath.Join(t.TempDir(), "stages"),
		RepoSandbox:      testRepoSandbox,
		RepoIdentity:     "/host/repo",
	}
}

func quickRequest() Request {
	return Request{Mode: ModeQuick, Agent: fakeAgent{}}
}

func mustFindingsJSON(t *testing.T, findings ...candidateFinding) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(findingsOutput{Findings: append([]candidateFinding{}, findings...)})
	require.NoError(t, err)
	return data
}

// fakeDocFetcher plays research jobs: Fetch records the job, gives handle a
// fresh job out directory's docs directory to write the job's documents
// into, and returns the out directory (or handle's error).
type fakeDocFetcher struct {
	t      *testing.T
	handle func(job DocJob, dir string) error

	mu   sync.Mutex
	jobs []DocJob
}

func (f *fakeDocFetcher) Fetch(_ context.Context, job DocJob) (string, error) {
	f.mu.Lock()
	f.jobs = append(f.jobs, job)
	f.mu.Unlock()
	out := f.t.TempDir()
	docs := filepath.Join(out, ResearchOutDocs)
	if err := os.Mkdir(docs, 0o750); err != nil {
		return "", err
	}
	if err := f.handle(job, docs); err != nil {
		return "", err
	}
	return out, nil
}

func (f *fakeDocFetcher) recorded() []DocJob {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]DocJob{}, f.jobs...)
}

// testFetchDate is the fetch date fake research jobs write.
const testFetchDate = "2026-11-29"

// writeDoc writes a research document with a valid header naming sources.
func writeDoc(t *testing.T, dir, name string, sources []string, body string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("---\n")
	for _, s := range sources {
		b.WriteString("source: " + s + "\n")
	}
	b.WriteString("fetched: " + testFetchDate + "\n---\n" + body)
	writeTestFile(t, filepath.Join(dir, name), b.String())
}

// docsRequest is a docs-fetching request in mode using f.
func docsRequest(mode Mode, f DocFetcher) Request {
	return Request{Mode: mode, Agent: fakeAgent{}, FetchDocs: true, Docs: f}
}
