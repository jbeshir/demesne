package codereview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jbeshir/demesne/internal/agents"
)

// Research job failures that come from what the job wrote.
var (
	ErrNoDocs    = errors.New("research job wrote no usable documents")
	ErrDocHeader = errors.New("document has no valid source header")
)

// DocJobStatus is how one research job ended.
type DocJobStatus string

// Research job statuses.
const (
	DocJobOK     DocJobStatus = "ok"
	DocJobCached DocJobStatus = "cached"
	DocJobFailed DocJobStatus = "failed"
)

// DocFile is one fetched document placed in the review directory.
type DocFile struct {
	// Path is review-relative: docs/<job>-<slug>.md.
	Path string `json:"path"`
	// Sources are the URLs the document's header names.
	Sources []string `json:"sources"`
	// Fetched is the header's fetch date (YYYY-MM-DD).
	Fetched string `json:"fetched"`
}

// DocJobRecord is one research job's outcome.
type DocJobRecord struct {
	Name    string       `json:"name"`
	Subject string       `json:"subject"`
	Status  DocJobStatus `json:"status"`
	// Error is set when Status is failed.
	Error string    `json:"error,omitempty"`
	Files []DocFile `json:"files"`
	// Rejected lists the job's files that were not placed, as
	// "name: reason".
	Rejected []string `json:"rejected"`
}

// DocsReport is the review's external documentation: the research jobs it
// ran and the subjects it skipped.
type DocsReport struct {
	Jobs    []DocJobRecord `json:"jobs"`
	Skipped []SkippedDoc   `json:"skipped"`
}

// Fetched-document placement and limits.
const (
	// reviewDocsDir is the review-directory directory fetched documents
	// are placed in.
	reviewDocsDir     = "docs"
	maxDocFilesPerJob = 4
	// maxDocBytes caps each document; a longer one is cut at its last
	// line break within the cap.
	maxDocBytes      = 128 << 10
	docsFetchTimeout = 10 * time.Minute
	// maxDocSlugLen caps the name part of a placed document's file name.
	maxDocSlugLen = 60
	docFileSuffix = ".md"
)

// fetchedDoc is one accepted document.
type fetchedDoc struct {
	File    DocFile `json:"file"`
	Content []byte  `json:"content"`
}

// fetchedJob is a successful research job's checkpoint output: its
// accepted documents and the files it rejected.
type fetchedJob struct {
	Docs     []fetchedDoc `json:"docs"`
	Rejected []string     `json:"rejected"`
}

// docJobOutcome is how one planned research job ended.
type docJobOutcome struct {
	planned  plannedDoc
	docs     []fetchedDoc
	rejected []string
	cached   bool
	err      error
}

// docFetch is a plan's running research jobs. Exactly one of wait and
// abandon must be called.
type docFetch struct {
	wg       *sync.WaitGroup
	cancel   context.CancelFunc
	outcomes []docJobOutcome
}

// startDocFetch runs plan's research jobs concurrently, each bounded by
// docsFetchTimeout.
func startDocFetch(
	ctx context.Context, fetcher DocFetcher, store checkpointStore, progress *progressLog, plan docPlan,
) docFetch {
	ctx, cancel := context.WithTimeout(ctx, docsFetchTimeout)
	f := docFetch{wg: &sync.WaitGroup{}, cancel: cancel, outcomes: make([]docJobOutcome, len(plan.jobs))}
	for i, p := range plan.jobs {
		f.wg.Go(func() { f.outcomes[i] = fetchDoc(ctx, fetcher, store, progress, p) })
	}
	return f
}

// wait waits for the jobs and returns their outcomes in plan order.
func (f docFetch) wait() []docJobOutcome {
	f.wg.Wait()
	f.cancel()
	return f.outcomes
}

// abandon cancels the jobs still running and waits for them to stop.
func (f docFetch) abandon() {
	f.cancel()
	f.wg.Wait()
}

// fetchDoc reuses p's checkpoint when its digest matches, else runs the
// job and reads the documents it wrote, checkpointing them on success.
func fetchDoc(
	ctx context.Context, fetcher DocFetcher, store checkpointStore, progress *progressLog, p plannedDoc,
) docJobOutcome {
	name := p.job.Name
	digest := docDigest(p.job)
	if output, ok := store.load(name, digest); ok {
		var saved fetchedJob
		if json.Unmarshal(output, &saved) == nil && len(saved.Docs) > 0 {
			progress.logf("%s: cached (%s)", name, p.subject)
			return docJobOutcome{planned: p, docs: saved.Docs, rejected: saved.Rejected, cached: true}
		}
	}
	progress.logf("%s: started (%s, model %s)", name, p.subject, p.job.Model)
	out, err := fetcher.Fetch(ctx, p.job)
	if err != nil {
		progress.logf("%s: failed: %v", name, err)
		return docJobOutcome{planned: p, rejected: []string{}, err: err}
	}
	docs, rejected, err := readJobDocs(out, name)
	if err != nil {
		progress.logf("%s: failed: %v", name, err)
		return docJobOutcome{planned: p, rejected: rejected, err: err}
	}
	output, err := json.Marshal(fetchedJob{Docs: docs, Rejected: rejected})
	if err == nil {
		err = store.save(name, checkpoint{InputDigest: digest, Output: output})
	}
	if err != nil {
		progress.logf("%s: checkpoint not saved: %v", name, err)
	}
	progress.logf("%s: ok (%d files)", name, len(docs))
	return docJobOutcome{planned: p, docs: docs, rejected: rejected}
}

// docDigest identifies exactly what a research job was asked.
func docDigest(job DocJob) string {
	data, err := json.Marshal(struct {
		Model  agents.ModelName `json:"model"`
		Prompt string           `json:"prompt"`
	}{job.Model, job.Prompt})
	if err != nil {
		panic(fmt.Sprintf("codereview: encode docs digest: %v", err))
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readJobDocs reads the top-level regular markdown files job wrote in the
// ResearchOutDocs directory of its out directory, in name order, without
// following links out of out or of that directory. It accepts at most
// maxDocFilesPerJob files with a valid header, each cut to maxDocBytes, and
// names them docs/<job>-<slug>.md. The rejected files are returned as
// "name: reason"; ErrNoDocs is returned when none is accepted.
func readJobDocs(out, job string) ([]fetchedDoc, []string, error) {
	rejected := []string{}
	outRoot, err := os.OpenRoot(out)
	if err != nil {
		return nil, rejected, fmt.Errorf("%w: %w", ErrNoDocs, err)
	}
	defer func() { _ = outRoot.Close() }()
	root, err := outRoot.OpenRoot(ResearchOutDocs)
	if err != nil {
		return nil, rejected, fmt.Errorf("%w: %w", ErrNoDocs, err)
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, rejected, fmt.Errorf("%w: %w", ErrNoDocs, err)
	}
	docs := []fetchedDoc{}
	names := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), docFileSuffix) {
			continue
		}
		if len(docs) == maxDocFilesPerJob {
			rejected = append(rejected, fmt.Sprintf("%s: over the %d-file cap", e.Name(), maxDocFilesPerJob))
			continue
		}
		doc, err := readJobDoc(root, e)
		if err != nil {
			rejected = append(rejected, e.Name()+": "+err.Error())
			continue
		}
		doc.File.Path = uniqueDocPath(names, docFileName(job, e.Name()))
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		return nil, rejected, ErrNoDocs
	}
	return docs, rejected, nil
}

// errNotRegularFile rejects a research job's file that is a link, device
// or other non-regular file.
var errNotRegularFile = errors.New("not a regular file")

// readJobDoc reads one document, cut to maxDocBytes, and parses its
// header; File.Path is left for the caller to name.
func readJobDoc(root *os.Root, e fs.DirEntry) (fetchedDoc, error) {
	if !e.Type().IsRegular() {
		return fetchedDoc{}, errNotRegularFile
	}
	f, err := root.Open(e.Name())
	if err != nil {
		return fetchedDoc{}, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return fetchedDoc{}, errNotRegularFile
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDocBytes+1))
	if err != nil {
		return fetchedDoc{}, err
	}
	if len(data) > maxDocBytes {
		data = data[:maxDocBytes]
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			data = data[:i+1]
		}
	}
	sources, fetched, err := parseDocHeader(data)
	if err != nil {
		return fetchedDoc{}, err
	}
	return fetchedDoc{File: DocFile{Sources: sources, Fetched: fetched}, Content: data}, nil
}

// uniqueDocPath is docs/name, or docs/name with -2, -3, ... before its
// suffix when taken already holds it; it records the result in taken.
func uniqueDocPath(taken map[string]bool, name string) string {
	stem := strings.TrimSuffix(name, docFileSuffix)
	candidate := name
	for n := 2; taken[candidate]; n++ {
		candidate = stem + "-" + strconv.Itoa(n) + docFileSuffix
	}
	taken[candidate] = true
	return path.Join(reviewDocsDir, candidate)
}

// Header lines of a fetched document.
const (
	docHeaderFence   = "---"
	docHeaderSource  = "source:"
	docHeaderFetched = "fetched:"
	docDateLayout    = "2006-01-02"
)

// parseDocHeader parses the header a document must start with: a "---"
// line, one or more "source: <http(s) URL>" lines and one
// "fetched: YYYY-MM-DD" line, in any order, then a closing "---" line.
func parseDocHeader(data []byte) (sources []string, fetched string, err error) {
	lines := strings.Split(string(data), "\n")
	if strings.TrimSuffix(lines[0], "\r") != docHeaderFence {
		return nil, "", fmt.Errorf("%w: missing opening %s", ErrDocHeader, docHeaderFence)
	}
	for _, line := range lines[1:] {
		line = strings.TrimSuffix(line, "\r")
		if line == docHeaderFence {
			return checkedHeader(sources, fetched)
		}
		key, value, _ := strings.Cut(line, " ")
		value = strings.TrimSpace(value)
		switch key {
		case docHeaderSource:
			if !isReferenceURL(value) {
				return nil, "", fmt.Errorf("%w: source %q is not an http(s) URL", ErrDocHeader, value)
			}
			sources = append(sources, value)
		case docHeaderFetched:
			if fetched != "" {
				return nil, "", fmt.Errorf("%w: more than one fetched line", ErrDocHeader)
			}
			if _, err := time.Parse(docDateLayout, value); err != nil {
				return nil, "", fmt.Errorf("%w: fetched %q is not a YYYY-MM-DD date", ErrDocHeader, value)
			}
			fetched = value
		default:
			return nil, "", fmt.Errorf("%w: unexpected line %q", ErrDocHeader, line)
		}
	}
	return nil, "", fmt.Errorf("%w: missing closing %s", ErrDocHeader, docHeaderFence)
}

func checkedHeader(sources []string, fetched string) ([]string, string, error) {
	switch {
	case len(sources) == 0:
		return nil, "", fmt.Errorf("%w: no source line", ErrDocHeader)
	case fetched == "":
		return nil, "", fmt.Errorf("%w: no fetched line", ErrDocHeader)
	}
	return sources, fetched, nil
}

// docFileName is the placed name of job's file name: job-<slug>.md, where
// slug is name without .md, lowercased, every rune outside [a-z0-9.-] made
// '-', runs of '-' and '.' collapsed to their first rune, '-' and '.'
// trimmed from both ends, capped at maxDocSlugLen bytes, and "doc" when
// that leaves nothing. It holds no '/' and no "..".
func docFileName(job, name string) string {
	var b strings.Builder
	var last rune
	for _, r := range strings.ToLower(strings.TrimSuffix(name, docFileSuffix)) {
		r = slugRune(r)
		if (r == '-' || r == '.') && (last == '-' || last == '.') {
			continue
		}
		b.WriteRune(r)
		last = r
	}
	slug := strings.Trim(b.String(), "-.")
	if len(slug) > maxDocSlugLen {
		slug = strings.Trim(slug[:maxDocSlugLen], "-.")
	}
	if slug == "" {
		slug = "doc"
	}
	return job + "-" + slug + docFileSuffix
}

// placeDocs writes the accepted documents into the review directory's
// docs/ and reports every job and skipped subject. Research failures only
// become records; the error is for local write failures.
func placeDocs(review *os.Root, outcomes []docJobOutcome, skipped []SkippedDoc) (DocsReport, []fetchedDoc, error) {
	report := DocsReport{Jobs: make([]DocJobRecord, len(outcomes)), Skipped: skipped}
	placed := []fetchedDoc{}
	for i, o := range outcomes {
		report.Jobs[i] = o.record()
		placed = append(placed, o.docs...)
	}
	if len(placed) == 0 {
		return report, placed, nil
	}
	if err := review.MkdirAll(reviewDocsDir, dirPerm); err != nil {
		return DocsReport{}, nil, fmt.Errorf("create %s: %w", reviewDocsDir, err)
	}
	for _, d := range placed {
		if err := review.WriteFile(d.File.Path, d.Content, filePerm); err != nil {
			return DocsReport{}, nil, fmt.Errorf("write %s: %w", d.File.Path, err)
		}
	}
	return report, placed, nil
}

// record is the outcome as review.json reports it.
func (o docJobOutcome) record() DocJobRecord {
	r := DocJobRecord{
		Name: o.planned.job.Name, Subject: o.planned.subject.String(), Status: DocJobOK,
		Files: make([]DocFile, len(o.docs)), Rejected: o.rejected,
	}
	for i, d := range o.docs {
		r.Files[i] = d.File
	}
	switch {
	case o.err != nil:
		r.Status, r.Error = DocJobFailed, o.err.Error()
	case o.cached:
		r.Status = DocJobCached
	}
	return r
}

// slugRune is r when it is in [a-z0-9.], else '-'.
func slugRune(r rune) rune {
	if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' {
		return r
	}
	return '-'
}
