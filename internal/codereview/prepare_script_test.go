package codereview

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// prepareFixtureRepo builds $REPO: main holds keep.txt; feature adds files
// whose checkout in-tree .gitattributes would hide or rewrite, plus yarn
// config that would run repository code if yarn were invoked; orphan
// shares no history with main.
const prepareFixtureRepo = `set -e
git init -q -b main "$REPO"
cd "$REPO"
git config user.email test@example.com
git config user.name test
echo base > keep.txt
git add . && git commit -qm base
git checkout -q -b feature
printf 'hidden.go export-ignore\nsubst.txt export-subst\ncrlf.txt text eol=crlf\nid.txt ident\n' > .gitattributes
printf 'package hidden\n' > hidden.go
printf '$Format:%%H$\n' > subst.txt
printf 'a\nb\n' > crlf.txt
printf '$Id$\n' > id.txt
printf 'yarn-path "./evil.js"\n' > .yarnrc
printf 'require("fs").writeFileSync(process.env.MARKER, "ran")\n' > evil.js
printf '# yarn lockfile v1\n' > yarn.lock
git add . && git commit -qm head
git checkout -q --orphan orphan
git rm -rqf .
echo other > other.txt
git add . && git commit -qm orphan
git checkout -q feature
`

// runPrepareScript runs prepare.sh from $REVIEW against $REPO's $HEAD with
// the default base, then deps.sh, returning the first failing exit code.
const runPrepareScript = `sh "$REVIEW/prepare.sh" "$REVIEW" "$REPO" "" "$HEAD" && sh "$REVIEW/deps.sh" "$REVIEW"`

// requirePrepareTools skips when the script's tools are missing.
func requirePrepareTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " unavailable")
		}
	}
}

// runShell runs script (passed in the environment, so the command line is
// constant) with env added and returns its exit code.
func runShell(t *testing.T, script string, env ...string) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `eval "$TEST_SCRIPT"`)
	cmd.Env = append(os.Environ(), append(env, "TEST_SCRIPT="+script)...)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		t.Logf("%s", out)
		return exitErr.ExitCode()
	}
	require.NoError(t, err, string(out))
	return 0
}

// preparedFixture builds the fixture repository and runs prepare.sh and deps.sh for
// head, returning the review directory and the script's exit code.
func preparedFixture(t *testing.T, head string) (review string, marker string, code int) {
	t.Helper()
	requirePrepareTools(t)
	dir := t.TempDir()
	repo, review := filepath.Join(dir, "repo"), filepath.Join(dir, "review")
	marker = filepath.Join(dir, "marker")
	gitEnv := []string{"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "REPO=" + repo, "MARKER=" + marker}
	require.Zero(t, runShell(t, prepareFixtureRepo, gitEnv...))
	writeTestFile(t, filepath.Join(review, prepareScriptName), string(prepareScript))
	writeTestFile(t, filepath.Join(review, depsScriptName), string(depsScript))
	code = runShell(t, runPrepareScript, append(gitEnv, "REVIEW="+review, "HEAD="+head)...)
	return review, marker, code
}

func TestPrepareScript_ChecksOutTreesIgnoringAttributes(t *testing.T) {
	review, marker, code := preparedFixture(t, "feature")
	require.Equal(t, 0, code)

	head := filepath.Join(review, headDir)
	for name, want := range map[string]string{
		"hidden.go":      "package hidden\n",
		"subst.txt":      "$Format:%H$\n",
		"crlf.txt":       "a\nb\n",
		"id.txt":         "$Id$\n",
		".gitattributes": "hidden.go export-ignore\nsubst.txt export-subst\ncrlf.txt text eol=crlf\nid.txt ident\n",
	} {
		assert.Equal(t, want, string(readTestFile(t, head, name)), name)
	}
	assert.Equal(t, "base\n", string(readTestFile(t, filepath.Join(review, baseDir), "keep.txt")))
	assert.NoFileExists(t, filepath.Join(review, baseDir, "hidden.go"))
	assert.NoFileExists(t, filepath.Join(review, metaDir, "head.index"))
	assert.Contains(t, string(readTestFile(t, review, diffFileName)), "b/hidden.go")
	assert.NoFileExists(t, marker, "yarn config must never run")
	assert.NoFileExists(t, filepath.Join(review, depsDir, "yarn.status"))
}

func TestPrepareScript_UnrelatedHistoryExitCode(t *testing.T) {
	_, _, code := preparedFixture(t, "orphan")
	assert.Equal(t, prepareExitNoMergeBase, code)
}
