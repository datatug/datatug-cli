package pipelines

import (
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/resolve"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// registryFixture is a git repository with the email pipes and an index that
// lists them, as a registry would.
func registryFixture(t *testing.T) (indexPath string) {
	t.Helper()
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	require.NoError(t, os.CopyFS(repo, os.DirFS(filepath.Join("testdata", "email"))))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "pipes", "escape"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "pipes", "escape", "OPENFLANGE.md"), []byte("---\nspec: openflange.org/pipe/v0.1\nid: escape\nversion: 0.1.0\n"+
		"description: Uses a script of its neighbour.\nlicense: MIT\ninputs:\n  email: {kind: values}\noutputs:\n  email: {kind: values}\n"+
		"implementation: {type: script, language: starlark, path: ../mask-email/mask.star}\n---\nImplements the [OpenFlange](https://openflange.org/) specification.\n"), 0o600))
	git(t, repo, "init", "--quiet")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "--quiet", "-m", "fixture")
	commit := git(t, repo, "rev-parse", "HEAD")
	entry := func(name, description string, deprecated bool) string {
		data, err := os.ReadFile(filepath.Join(repo, "pipes", name, "OPENFLANGE.md"))
		require.NoError(t, err)
		return fmt.Sprintf(`{"id":"acme/%[1]s","spec":"openflange.org/registry/v0.1","publisher":"acme","name":"%[1]s","title":"%[1]s","description":%[2]q,
 "license":"Apache-2.0","keywords":["email"],"languages":["starlark"],"runtimes":[],"mediaTypes":[],"deprecated":%[6]t,
 "distribution":{"type":"git","url":%[3]q,"path":"pipes/%[1]s"},"latest":"0.1.0",
 "versions":[{"version":"0.1.0","manifest":"https://example.invalid/OPENFLANGE.md","revision":%[4]q,"integrity":%[5]q}]}`,
			name, description, "file://"+filepath.ToSlash(repo), commit, resolve.BytesIntegrity(data), deprecated)
	}
	index := `{"spec":"openflange.org/registry/v0.1","generatedAt":"2026-12-03T12:00:00Z","pipes":[` +
		entry("lowercase", "Lower-cases strings", false) + "," + entry("mask-email", "Masks e-mail addresses", true) + "," + entry("escape", "Reaches outside", false) + `]}`
	indexPath = filepath.Join(t.TempDir(), "index.json")
	require.NoError(t, os.WriteFile(indexPath, []byte(index), 0o600))
	return indexPath
}

func TestRegistrySearch(t *testing.T) {
	index := registryFixture(t)
	k := newKit(t, Options{Registry: index, Offline: true})
	assert.Equal(t, index, k.w.RegistryLocation())
	found, err := k.w.Search(ctx, SearchQuery{Text: "lower"})
	require.NoError(t, err)
	require.Len(t, found.Pipes, 1)
	hit := found.Pipes[0]
	assert.Equal(t, "acme/lowercase", hit.ID)
	assert.Equal(t, "git", hit.Distribution)
	assert.Equal(t, "0.1.0", hit.Latest)
	assert.Equal(t, []string{"starlark"}, hit.Languages)
	assert.Positive(t, hit.Score)
	assert.Equal(t, index, found.Registry)

	all, err := k.w.Search(ctx, SearchQuery{IncludeDeprecated: true, Limit: 1000})
	require.NoError(t, err)
	assert.Len(t, all.Pipes, 3)
	current, err := k.w.Search(ctx, SearchQuery{Language: "starlark", License: "Apache-2.0"})
	require.NoError(t, err)
	assert.Len(t, current.Pipes, 2)

	k.open(Options{Registry: "https://registry.example.invalid/index.json", Offline: true})
	_, err = k.w.Search(ctx, SearchQuery{})
	require.Error(t, err)
	assert.Equal(t, errs.Unsupported, errs.CodeOf(err))
	assert.Contains(t, errs.As(err, errs.Runtime).Hint, "OPENFLANGE_REGISTRY")
}

func TestImportPinsARegistryPipeInTheProject(t *testing.T) {
	index := registryFixture(t)
	k := newKit(t, Options{Registry: index, AllowLocalGit: true})
	_, err := k.w.Import(ctx, ImportRequest{Reference: "not a ref"})
	assert.Equal(t, errs.Ref, errs.CodeOf(err))
	_, err = k.w.Import(ctx, ImportRequest{Reference: "acme/unknown"})
	assert.Error(t, err)
	_, err = k.w.Import(ctx, ImportRequest{Reference: "acme/mask-email"})
	assert.Equal(t, errs.Duplicate, errs.CodeOf(err), "a project pipe is not overwritten unasked")
	_, err = k.w.Import(ctx, ImportRequest{Reference: "acme/mask-email", As: "Bad Id"})
	assert.Equal(t, errs.Param, errs.CodeOf(err))
	_, err = k.w.Import(ctx, ImportRequest{Reference: "acme/escape"})
	assert.Error(t, err, "a pipe that uses files outside its folder is not imported")

	imported, err := k.w.Import(ctx, ImportRequest{Reference: "acme/mask-email@^0.1.0", As: "masker"})
	require.NoError(t, err)
	assert.Equal(t, "openflange.lock.yaml", imported.Lockfile)
	assert.NotEmpty(t, imported.Warnings, "a deprecated pipe is imported with a warning")
	pipe := imported.Pipe
	assert.Equal(t, "../../pipes/masker", pipe.Ref)
	assert.ElementsMatch(t, []string{"OPENFLANGE.md", "mask.star"}, pipe.Files)
	require.NotNil(t, pipe.Imported)
	assert.Equal(t, "acme/mask-email", pipe.Imported.Reference)
	assert.True(t, strings.HasPrefix(pipe.Imported.Resolved, "git:file://"), pipe.Imported.Resolved)
	assert.Len(t, pipe.Imported.Revision, 40)
	assert.True(t, strings.HasPrefix(pipe.Imported.Integrity, "sha256-"))
	assert.False(t, pipe.Imported.Modified)
	lock, err := os.ReadFile(filepath.Join(k.dir, "openflange.lock.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(lock), `"x-datatug-imported": "pipes/masker"`)
	assert.NoDirExists(t, filepath.Join(k.dir, ".openflange"), "the cache is outside the project")

	// A fresh workspace reads the pin back; a replacing import moves it.
	k.open(Options{Registry: index, AllowLocalGit: true, Queries: k.w.opts.Queries})
	again, err := k.w.Import(ctx, ImportRequest{Reference: "acme/lowercase", As: "masker", Replace: true})
	require.NoError(t, err)
	assert.Equal(t, "acme/lowercase", again.Pipe.Imported.Reference)
	assert.Equal(t, "lowercase", again.Pipe.ID)
	lock, _ = os.ReadFile(filepath.Join(k.dir, "openflange.lock.yaml"))
	assert.NotContains(t, string(lock), "acme/mask-email")

	// The pinned pipe runs; once its files are edited the pipeline is refused.
	uses := "spec: openflange.org/pipeline/v0.1\nnodes:\n  lower:\n    pipe: ../../pipes/masker\n    inputs: {text: {from: inputs.text}}\n" +
		"  again:\n    pipe: ./pipes/masker\n    inputs: {text: {from: lower.outputs.text}}\noutputs:\n  text: {from: again.outputs.text}\n"
	saved := k.save("uses", uses)
	require.True(t, saved.Validation.OK, "%+v", saved.Validation.Errors)
	manifestPath := filepath.Join(k.dir, "pipes", "masker", "OPENFLANGE.md")
	original, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, []byte(strings.Replace(string(original), "text.lower()", "text.upper()", 1)), 0o600))
	k.open(Options{Registry: index, AllowLocalGit: true})
	tampered := k.w.Validate(ctx, "uses", ValidateRequest{})
	require.False(t, tampered.OK)
	require.Len(t, tampered.Errors, 1)
	assert.Equal(t, "E_LOCK", tampered.Errors[0].Code)
	assert.Equal(t, "lower", tampered.Errors[0].Node)
	_, err = k.m.Start(ctx, k.w, "uses", RunRequest{}, StartOptions{})
	assert.Equal(t, errs.Lock, errs.CodeOf(err))
	modified, err := k.w.Pipe(ctx, "masker")
	require.NoError(t, err)
	assert.True(t, modified.Imported.Modified)

	// A lockfile that cannot be written fails the import.
	require.NoError(t, os.Remove(filepath.Join(k.dir, "openflange.lock.yaml")))
	require.NoError(t, os.Mkdir(filepath.Join(k.dir, "openflange.lock.yaml"), 0o755))
	k.w.lock = nil
	_, err = k.w.Import(ctx, ImportRequest{Reference: "acme/lowercase", As: "other"})
	assert.Equal(t, errs.Lock, errs.CodeOf(err))
}

func TestPipeTests(t *testing.T) {
	k := newKit(t, Options{})
	var seen []TestCase
	one, err := k.w.TestPipes(ctx, "lowercase", nil, func(c TestCase) { seen = append(seen, c) })
	require.NoError(t, err)
	assert.Positive(t, one.Passed)
	assert.Equal(t, 1, one.Files)
	assert.Len(t, seen, one.Passed)
	assert.Equal(t, "pipes/lowercase/tests/lowercase.test.yaml", one.Results[0].File)
	assert.True(t, one.Results[0].Passed)

	_, err = k.w.TestPipes(ctx, "std:filter", nil, nil)
	assert.ErrorContains(t, err, "not a pipe of this project")
	_, err = k.w.TestPipes(ctx, "nope", nil, nil)
	assert.True(t, IsNotFound(err))

	// A failing expectation is reported with its difference.
	testFile := filepath.Join(k.dir, "pipes", "lowercase", "tests", "lowercase.test.yaml")
	require.NoError(t, os.WriteFile(testFile, []byte("spec: openflange.org/test/v0.1\npipe: ..\ntests:\n  - name: wrong\n    inputs:\n      text: {values: [\"A\"]}\n"+
		"    expect:\n      outputs:\n        text: {values: [\"A\"]}\n"), 0o600))
	failed, err := k.w.TestPipes(ctx, "lowercase", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, failed.Failed)
	require.NotEmpty(t, failed.Results[0].Failures)
	assert.Equal(t, "text", failed.Results[0].Failures[0].Port)
	require.NoError(t, os.WriteFile(testFile, []byte("tests: ["), 0o600))
	_, err = k.w.TestPipes(ctx, "", nil, nil)
	assert.Error(t, err)

	require.NoError(t, os.RemoveAll(filepath.Join(k.dir, "pipes")))
	none, err := k.w.TestPipes(ctx, "", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, &TestResult{Results: []TestCase{}}, none)
}
