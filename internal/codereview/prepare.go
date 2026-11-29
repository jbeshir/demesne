package codereview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
)

// Prepare outcomes the script signals by exit code.
var (
	ErrHeadNotFound = errors.New("head revision not found in repository")
	ErrBaseNotFound = errors.New("base revision not found in repository")
	ErrBaseRequired = errors.New("no default branch (origin/HEAD, main, master) resolves; pass `base`")
	ErrNoMergeBase  = errors.New("head shares no history with the default branch; pass `base`")
)

// Exit codes of prepare.sh.
const (
	prepareExitHeadNotFound = 10
	prepareExitBaseNotFound = 11
	prepareExitBaseRequired = 12
	prepareExitNoMergeBase  = 14
)

// prepareStderrLimit bounds how much of the prepare script's stderr a
// PrepareError carries.
const prepareStderrLimit = 4096

// PrepareError is a prepare script failure other than a missing revision.
type PrepareError struct {
	ExitCode int
	// Stderr is the tail of the script's stderr.
	Stderr string
}

func (e *PrepareError) Error() string {
	return fmt.Sprintf("review prepare failed (exit %d): %s", e.ExitCode, e.Stderr)
}

// Prepared is prepare.json: what the prepare step resolved. Paths are
// relative to the review directory.
type Prepared struct {
	HeadSHA string `json:"head_sha"`
	BaseSHA string `json:"base_sha"`
	// BaseRef is the base as given, or the default-branch ref the base is
	// the merge-base with.
	BaseRef      string             `json:"base_ref"`
	ChangedFiles []string           `json:"changed_files"`
	Dependencies []DependencyStatus `json:"dependencies"`
	// Instructions is present when the request named an instructions file.
	Instructions    *InstructionsFile `json:"instructions,omitempty"`
	References      References        `json:"references"`
	ExternalSymbols ExternalSymbols   `json:"external_symbols"`
}

// DependencyState is how one ecosystem's dependency resolution ended.
type DependencyState string

// Dependency resolution states.
const (
	DependencyOK      DependencyState = "ok"
	DependencyFailed  DependencyState = "failed"
	DependencySkipped DependencyState = "skipped"
)

// SkipReason is why an ecosystem with a lockfile was not resolved.
type SkipReason string

// Skip reasons.
const (
	// SkipToolMissing: the review image has no tool for the ecosystem.
	SkipToolMissing SkipReason = "tool_missing"
	// SkipRunsRepositoryCode: the package manager loads code the repository
	// controls (pnpm's .pnpmfile.cjs, yarn's yarn-path, yarnPath and
	// plugins), so prepare never runs it.
	SkipRunsRepositoryCode SkipReason = "runs_repository_code"
)

// DependencyStatus is one ecosystem's dependency resolution.
type DependencyStatus struct {
	Ecosystem string          `json:"ecosystem"`
	Status    DependencyState `json:"status"`
	// Reason is set when Status is skipped.
	Reason SkipReason `json:"reason,omitempty"`
	// Log is the resolution's log, absent when it was skipped.
	Log string `json:"log,omitempty"`
}

// InstructionsFile records whether the requested review rules exist at head.
type InstructionsFile struct {
	Path  string `json:"path"`
	Found bool   `json:"found"`
}

// resolvedEcosystems are the ecosystems prepare.sh may resolve, in the
// order it tries them.
var resolvedEcosystems = []string{"go", "npm"}

// unresolvedEcosystems are the ecosystems prepare never resolves, by the
// lockfile that marks them (SkipRunsRepositoryCode).
var unresolvedEcosystems = []struct{ ecosystem, lockfile string }{
	{"pnpm", "pnpm-lock.yaml"},
	{"yarn", "yarn.lock"},
}

// Review-directory files written by prepare.sh or the host after it.
const (
	diffFileName   = "pr.diff"
	metaDir        = "meta"
	depsDir        = "deps"
	contextFile    = "meta/context.md"
	prepareLogName = "prepare.log"
	prepareErrName = "prepare.stderr.log"
	defaultHeadRev = "HEAD"
)

// preparation is the prepare step's result: prepare.json plus the digest
// of the per-run stage context, which stage checkpoints are keyed on.
type preparation struct {
	Prepared
	contextDigest string
}

// prepare writes the review assets, runs prepare.sh in the sandbox, then
// assembles prepare.json and meta/context.md on the host.
func prepare(ctx context.Context, exec Executor, dirs reviewDirs, paths Paths, req Request) (preparation, error) {
	if err := writeAssets(dirs.review); err != nil {
		return preparation{}, err
	}
	head := req.Head
	if head == "" {
		head = defaultHeadRev
	}
	code, err := exec.Run(ctx, Invocation{
		Dir: paths.ReviewSandbox,
		Argv: []string{
			"sh", path.Join(paths.ReviewSandbox, prepareScriptName),
			paths.ReviewSandbox, paths.RepoSandbox, req.Base, head,
		},
		Stdout: path.Join(paths.OutSandbox, prepareLogName),
		Stderr: path.Join(paths.OutSandbox, prepareErrName),
	})
	if err != nil {
		return preparation{}, fmt.Errorf("run review prepare: %w", err)
	}
	if code != 0 {
		return preparation{}, prepareFailure(dirs.out, code)
	}
	prep, err := assemblePrepare(dirs.review, req.Instructions, req.References)
	if err != nil {
		return preparation{}, err
	}
	return writePrepared(dirs, prep)
}

// prepareFailure maps a prepare.sh exit code to its error.
func prepareFailure(out *os.Root, code int) error {
	switch code {
	case prepareExitHeadNotFound:
		return ErrHeadNotFound
	case prepareExitBaseNotFound:
		return ErrBaseNotFound
	case prepareExitBaseRequired:
		return ErrBaseRequired
	case prepareExitNoMergeBase:
		return ErrNoMergeBase
	}
	stderr := readOrNil(out, prepareErrName)
	if len(stderr) > prepareStderrLimit {
		stderr = stderr[len(stderr)-prepareStderrLimit:]
	}
	return &PrepareError{ExitCode: code, Stderr: strings.TrimSpace(string(stderr))}
}

// assemblePrepare reads what prepare.sh wrote into the review directory.
func assemblePrepare(review *os.Root, instructions string, references []string) (Prepared, error) {
	var meta [3]string
	for i, name := range []string{"head_sha", "base_sha", "base_ref"} {
		data, err := review.ReadFile(path.Join(metaDir, name))
		if err != nil {
			return Prepared{}, fmt.Errorf("read prepare result: %w", err)
		}
		meta[i] = strings.TrimSpace(string(data))
	}
	diff, err := review.ReadFile(diffFileName)
	if err != nil {
		return Prepared{}, fmt.Errorf("read prepare result: %w", err)
	}
	changed := changedFiles(diff)
	if changed == nil {
		changed = []string{}
	}
	return Prepared{
		HeadSHA: meta[0], BaseSHA: meta[1], BaseRef: meta[2],
		ChangedFiles:    changed,
		Dependencies:    dependencyStatuses(review),
		Instructions:    instructionsFile(review, instructions),
		References:      resolveReferences(review, references),
		ExternalSymbols: externalSymbols(review, changed),
	}, nil
}

// dependencyStatuses reads deps/<ecosystem>.status for each ecosystem
// prepare.sh attempted (those whose lockfile or manifest exists), then
// adds the ecosystems it never resolves whose lockfile is at head.
func dependencyStatuses(review *os.Root) []DependencyStatus {
	statuses := []DependencyStatus{}
	for _, eco := range resolvedEcosystems {
		data := readOrNil(review, path.Join(depsDir, eco+".status"))
		if data == nil {
			continue
		}
		statuses = append(statuses, scriptDependencyStatus(eco, strings.TrimSpace(string(data))))
	}
	for _, u := range unresolvedEcosystems {
		if existsAtHead(review, u.lockfile) {
			statuses = append(statuses, DependencyStatus{
				Ecosystem: u.ecosystem, Status: DependencySkipped, Reason: SkipRunsRepositoryCode,
			})
		}
	}
	return statuses
}

// scriptDependencyStatus maps the status prepare.sh wrote (ok, failed, or
// skipped when the tool is missing) to eco's DependencyStatus; anything
// else counts as failed.
func scriptDependencyStatus(eco, status string) DependencyStatus {
	state := DependencyState(status)
	if state == DependencySkipped {
		return DependencyStatus{Ecosystem: eco, Status: DependencySkipped, Reason: SkipToolMissing}
	}
	if state != DependencyOK {
		state = DependencyFailed
	}
	return DependencyStatus{Ecosystem: eco, Status: state, Log: path.Join(depsDir, eco+".log")}
}

// instructionsFile checks the requested instructions path at head; nil
// when none was requested.
func instructionsFile(review *os.Root, p string) *InstructionsFile {
	if p == "" {
		return nil
	}
	info, err := review.Stat(path.Join(headDir, p))
	return &InstructionsFile{Path: p, Found: err == nil && info.Mode().IsRegular()}
}

// writePrepared writes prepare.json (review and out dirs) and the stage
// context, returning the preparation with the context's digest.
func writePrepared(dirs reviewDirs, prep Prepared) (preparation, error) {
	for _, root := range []*os.Root{dirs.review, dirs.out} {
		if err := writeJSON(root, prepareFileName, prep); err != nil {
			return preparation{}, err
		}
	}
	stageContext := renderContext(prep)
	if err := dirs.review.WriteFile(contextFile, []byte(stageContext), filePerm); err != nil {
		return preparation{}, fmt.Errorf("write %s: %w", contextFile, err)
	}
	sum := sha256.Sum256([]byte(stageContext))
	return preparation{Prepared: prep, contextDigest: hex.EncodeToString(sum[:])}, nil
}

// outcome is the status for people and stages: the state, and the reason
// when skipped.
func (d DependencyStatus) outcome() string {
	if d.Reason == "" {
		return string(d.Status)
	}
	return fmt.Sprintf("%s (%s)", d.Status, d.Reason)
}
