package codereview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testDocJob = "docs-1"

// jobOutDirs creates a research job's out directory and its docs directory.
func jobOutDirs(t *testing.T) (out, docs string) {
	t.Helper()
	out = t.TempDir()
	docs = filepath.Join(out, ResearchOutDocs)
	require.NoError(t, os.Mkdir(docs, 0o750))
	return out, docs
}

func TestReadJobDocs_HeadersCapsAndContainment(t *testing.T) {
	outside := t.TempDir()
	writeDoc(t, outside, "secret.md", []string{testDocURL}, "outside\n")
	out, dir := jobOutDirs(t)
	writeTestFile(t, filepath.Join(dir, "a-noheader.md"), "# no header\n")
	writeTestFile(t, filepath.Join(dir, "b-badsource.md"),
		"---\nsource: javascript:alert(1)\nfetched: 2026-11-29\n---\nx\n")
	writeDoc(t, dir, "c-big.md", []string{testDocURL}, strings.Repeat("0123456789abcdef\n", 200<<10/17))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d-subdir.md"), 0o750))
	writeDoc(t, filepath.Join(dir, "d-subdir.md"), "nested.md", []string{testDocURL}, "nested\n")
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(dir, "e-link.md")))
	for _, name := range []string{"f1.md", "f2.md", "f3.md", "f4.md", "f5.md"} {
		writeDoc(t, dir, name, []string{testDocURL}, name+"\n")
	}
	writeTestFile(t, filepath.Join(dir, "notes.txt"), "ignored\n")

	docs, rejected, err := readJobDocs(out, testDocJob)
	require.NoError(t, err)

	paths := make([]string, len(docs))
	for i, d := range docs {
		paths[i] = d.File.Path
		assert.Equal(t, []string{testDocURL}, d.File.Sources)
		assert.Equal(t, testFetchDate, d.File.Fetched)
	}
	assert.Equal(t, []string{"docs/docs-1-c-big.md", "docs/docs-1-f1.md", "docs/docs-1-f2.md", "docs/docs-1-f3.md"},
		paths)
	big := docs[0].Content
	assert.LessOrEqual(t, len(big), maxDocBytes)
	assert.Greater(t, len(big), maxDocBytes-32)
	assert.True(t, strings.HasSuffix(string(big), "abcdef\n"))
	for _, d := range docs {
		assert.NotContains(t, string(d.Content), "outside")
	}

	require.Len(t, rejected, 5)
	assert.True(t, strings.HasPrefix(rejected[0], "a-noheader.md: "+ErrDocHeader.Error()), rejected[0])
	assert.True(t, strings.HasPrefix(rejected[1], "b-badsource.md: "+ErrDocHeader.Error()), rejected[1])
	assert.Equal(t, "e-link.md: "+errNotRegularFile.Error(), rejected[2])
	assert.Equal(t, []string{"f4.md: over the 4-file cap", "f5.md: over the 4-file cap"}, rejected[3:])
}

func TestReadJobDocs_RefusesDocsDirLinkedOutOfOut(t *testing.T) {
	outside := t.TempDir()
	writeDoc(t, outside, "secret.md", []string{testDocURL}, "outside\n")
	out := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(out, ResearchOutDocs)))

	docs, rejected, err := readJobDocs(out, testDocJob)

	require.ErrorIs(t, err, ErrNoDocs)
	assert.Empty(t, docs)
	assert.Empty(t, rejected)
}

func TestReadJobDocs_DedupesPlacedNames(t *testing.T) {
	out, dir := jobOutDirs(t)
	writeDoc(t, dir, "A.md", []string{testDocURL}, "a\n")
	writeDoc(t, dir, "a.md", []string{testDocURL}, "b\n")

	docs, _, err := readJobDocs(out, testDocJob)
	require.NoError(t, err)

	require.Len(t, docs, 2)
	assert.Equal(t, "docs/docs-1-a.md", docs[0].File.Path)
	assert.Equal(t, "docs/docs-1-a-2.md", docs[1].File.Path)
}

func TestReadJobDocs_NothingUsableIsErrNoDocs(t *testing.T) {
	out, empty := jobOutDirs(t)
	_, _, err := readJobDocs(out, testDocJob)
	require.ErrorIs(t, err, ErrNoDocs)

	_, _, err = readJobDocs(t.TempDir(), testDocJob)
	require.ErrorIs(t, err, ErrNoDocs)
	require.ErrorIs(t, err, os.ErrNotExist)

	writeTestFile(t, filepath.Join(empty, "x.md"), "no header\n")
	_, rejected, err := readJobDocs(out, testDocJob)
	require.ErrorIs(t, err, ErrNoDocs)
	assert.Len(t, rejected, 1)
}

func TestParseDocHeader(t *testing.T) {
	cases := []struct {
		name        string
		data        string
		wantSources []string
		wantErr     bool
	}{
		{"one source", "---\nsource: https://a.example/x\nfetched: 2026-11-29\n---\nbody", []string{
			"https://a.example/x"}, false},
		{"two sources, CRLF, fetched first",
			"---\r\nfetched: 2026-11-29\r\nsource: https://a.example/x\r\nsource: http://b.example/y\r\n---\r\n",
			[]string{"https://a.example/x", "http://b.example/y"}, false},
		{"no opening fence", "source: https://a.example/x\nfetched: 2026-11-29\n---\n", nil, true},
		{"no closing fence", "---\nsource: https://a.example/x\nfetched: 2026-11-29\nbody\n", nil, true},
		{"no source", "---\nfetched: 2026-11-29\n---\n", nil, true},
		{"no fetched", "---\nsource: https://a.example/x\n---\n", nil, true},
		{"two fetched", "---\nsource: https://a.example/x\nfetched: 2026-11-29\nfetched: 2026-11-28\n---\n", nil,
			true},
		{"bad date", "---\nsource: https://a.example/x\nfetched: 29/11/2026\n---\n", nil, true},
		{"non-http source", "---\nsource: file:///etc/passwd\nfetched: 2026-11-29\n---\n", nil, true},
		{"source with spaces", "---\nsource: https://a.example/x y\nfetched: 2026-11-29\n---\n", nil, true},
		{"unknown line", "---\nsource: https://a.example/x\nfetched: 2026-11-29\nnote: hi\n---\n", nil, true},
		{"empty", "", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sources, fetched, err := parseDocHeader([]byte(tc.data))
			if tc.wantErr {
				require.ErrorIs(t, err, ErrDocHeader)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantSources, sources)
			assert.Equal(t, testFetchDate, fetched)
		})
	}
}

func TestDocFileName(t *testing.T) {
	cases := map[string]string{
		"../../Evil Name!.md":    "docs-1-evil-name.md",
		"time-v0.6.0.md":         "docs-1-time-v0.6.0.md",
		"a..b.md":                "docs-1-a.b.md",
		"..md":                   "docs-1-doc.md",
		"Ünïcode.md":             "docs-1-n-code.md",
		"notes":                  "docs-1-notes.md",
		strings.Repeat("x", 100): "docs-1-" + strings.Repeat("x", maxDocSlugLen) + ".md",
		"release-notes-.-.md":    "docs-1-release-notes.md",
	}
	for name, want := range cases {
		got := docFileName(testDocJob, name)
		assert.Equal(t, want, got, name)
		assert.NotContains(t, got, "/")
		assert.NotContains(t, got, "..")
		assert.Regexp(t, `^[\w.~/@+-]+$`, got)
	}
}
