package pipedatasets

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), "proj-0a1b2c3d4e5f")
	require.NoError(t, err)
	return s
}

// fakeDataset puts a dataset in place without DuckDB: a sidecar and a file.
func fakeDataset(t *testing.T, s *Store, p Provenance) {
	t.Helper()
	require.NoError(t, s.ensure())
	p.Version = ProvenanceVersion
	data, err := json.Marshal(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(s.metaPath(p.Name), data, 0o600))
	require.NoError(t, os.WriteFile(s.dataPath(p.Name), []byte("not a database"), 0o600))
}

func TestNames(t *testing.T) {
	assert.True(t, ValidName("masked-emails"))
	for _, name := range []string{"", "A", "a_b", "../x", "a.b", "-a", strings.Repeat("a", 65)} {
		assert.False(t, ValidName(name), name)
	}
	assert.Equal(t, "masked_emails", TableIdentifier("masked-emails"))
}

func TestDefaultBaseAndProjectKey(t *testing.T) {
	t.Cleanup(func() { userHomeDir = os.UserHomeDir })
	userHomeDir = func() (string, error) { return "/home/someone", nil }
	base, err := DefaultBase()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/home/someone", ".datatug", "pipeline-datasets"), base)
	userHomeDir = func() (string, error) { return "", errors.New("no home") }
	_, err = DefaultBase()
	assert.ErrorIs(t, err, ErrUnsafeRoot)
	_, err = OpenDefault("p", "/x")
	assert.ErrorIs(t, err, ErrUnsafeRoot)

	a, b := ProjectKey("My Project!", "/work/a"), ProjectKey("My Project!", "/work/b")
	assert.NotEqual(t, a, b, "two checkouts keep separate caches")
	assert.True(t, strings.HasPrefix(a, "my-project-"), a)
	assert.True(t, namePattern.MatchString(a), a)
	assert.True(t, strings.HasPrefix(ProjectKey("", "/work/a"), "project-"))
	long := ProjectKey(strings.Repeat("x", 100), "/work/a")
	assert.True(t, namePattern.MatchString(long), long)
	assert.Equal(t, a, ProjectKey("My Project!", "/work/a"))

	userHomeDir = func() (string, error) { return t.TempDir(), nil }
	s, err := OpenDefault("demo", "/work/demo")
	require.NoError(t, err)
	assert.Contains(t, s.Dir(), filepath.Join(".datatug", "pipeline-datasets", "demo-"))
}

func TestOpenRefusals(t *testing.T) {
	_, err := Open("", "p")
	assert.ErrorIs(t, err, ErrUnsafeRoot)
	_, err = Open(t.TempDir(), "../escape")
	assert.ErrorIs(t, err, ErrUnsafeRoot)

	// Inside a Git working tree.
	repo := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(repo, ".git"), 0o700))
	_, err = Open(filepath.Join(repo, "cache"), "p")
	assert.ErrorIs(t, err, ErrInsideGit)

	// Inside a bare repository.
	bare := t.TempDir()
	for _, name := range []string{"HEAD", "objects", "refs"} {
		require.NoError(t, os.Mkdir(filepath.Join(bare, name), 0o700))
	}
	_, err = Open(bare, "p")
	assert.ErrorIs(t, err, ErrInsideGit)

	// A project folder that is a link, and one that is a file.
	base := t.TempDir()
	target := t.TempDir()
	if os.Symlink(target, filepath.Join(base, "linked")) == nil {
		_, err = Open(base, "linked")
		assert.ErrorIs(t, err, ErrUnsafeRoot)
	}
	require.NoError(t, os.WriteFile(filepath.Join(base, "file"), nil, 0o600))
	_, err = Open(base, "file")
	assert.ErrorIs(t, err, ErrUnsafeRoot)

	// A root whose resolved form cannot be inspected.
	t.Cleanup(func() { osLstat = os.Lstat })
	osLstat = func(name string) (os.FileInfo, error) {
		if strings.HasSuffix(name, ".git") {
			return nil, errors.New("io error")
		}
		return os.Lstat(name)
	}
	_, err = Open(t.TempDir(), "p")
	assert.ErrorIs(t, err, ErrInsideGit)
}

func TestOpenUnresolvable(t *testing.T) {
	// An ancestor that cannot be read makes the root unsafe, not inside Git.
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	require.NoError(t, os.Mkdir(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("running as a user that ignores folder permissions")
	}
	_, err := Open(filepath.Join(locked, "deeper"), "p")
	assert.ErrorIs(t, err, ErrUnsafeRoot)
}

func TestEnsure(t *testing.T) {
	s := newTestStore(t)
	require.NoError(t, s.ensure())
	info, err := os.Stat(s.Dir())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	require.NoError(t, os.Chmod(s.Dir(), 0o755))
	require.NoError(t, s.ensure())
	info, err = os.Stat(s.Dir())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "an existing folder is made private again")

	require.NoError(t, os.Chmod(s.Dir(), 0o755))
	t.Cleanup(func() { osChmod = os.Chmod; osLstat = os.Lstat })
	osChmod = func(string, os.FileMode) error { return errors.New("denied") }
	assert.ErrorIs(t, s.ensure(), ErrUnsafeRoot)
	osChmod = os.Chmod
	osLstat = func(string) (os.FileInfo, error) { return nil, errors.New("gone") }
	assert.ErrorIs(t, s.ensure(), ErrUnsafeRoot)
	osLstat = os.Lstat

	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	assert.ErrorIs(t, (&Store{dir: filepath.Join(file, "x")}).ensure(), ErrUnsafeRoot)
}

func TestGetListDelete(t *testing.T) {
	s := newTestStore(t)
	list, err := s.List()
	require.NoError(t, err)
	assert.Empty(t, list, "a store that was never written lists nothing")

	_, err = s.Get("../x")
	assert.ErrorContains(t, err, "invalid pipeline dataset name")
	_, err = s.Get("missing")
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, s.Delete("missing"), ErrNotFound)

	fakeDataset(t, s, Provenance{Name: "b-set", PipelineID: "flow", Rows: 2})
	fakeDataset(t, s, Provenance{Name: "a-set", PipelineID: "flow", Rows: 1})
	// Skipped by the listing: a sidecar that is not JSON, one of another version, one
	// without its file, a file that is not a sidecar, and a name that is not valid.
	require.NoError(t, os.WriteFile(s.metaPath("broken"), []byte("{"), 0o600))
	require.NoError(t, os.WriteFile(s.metaPath("future"), []byte(`{"version":99}`), 0o600))
	require.NoError(t, os.WriteFile(s.metaPath("orphan"), []byte(`{"version":1}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(s.Dir(), "notes.txt"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(s.Dir(), "Bad_Name.json"), []byte(`{"version":1}`), 0o600))

	list, err = s.List()
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "a-set", list[0].Name)
	assert.Equal(t, "b-set", list[1].Name)

	_, err = s.Get("broken")
	assert.ErrorContains(t, err, "not a version 1 sidecar")
	_, err = s.Get("orphan")
	assert.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, os.Mkdir(s.metaPath("folder"), 0o700))
	_, err = s.Get("folder")
	assert.ErrorContains(t, err, "read pipeline dataset provenance")

	require.NoError(t, s.Delete("a-set"))
	_, err = s.Get("a-set")
	assert.ErrorIs(t, err, ErrNotFound)

	// A dataset another run is writing is not deleted.
	held, err := s.lock("b-set")
	require.NoError(t, err)
	assert.ErrorIs(t, s.Delete("b-set"), ErrBusy)
	unlock(held)

	// A file that cannot be removed.
	require.NoError(t, os.Remove(s.dataPath("b-set")))
	require.NoError(t, os.MkdirAll(filepath.Join(s.dataPath("b-set"), "x"), 0o700))
	t.Cleanup(func() { osLstat = os.Lstat })
	osLstat = func(name string) (os.FileInfo, error) {
		if name == s.dataPath("b-set") {
			return os.Lstat(s.metaPath("b-set")) // looks like a plain file
		}
		return os.Lstat(name)
	}
	fakeMeta, err := json.Marshal(Provenance{Version: 1, Name: "b-set"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(s.metaPath("b-set"), fakeMeta, 0o600))
	assert.ErrorContains(t, s.Delete("b-set"), "delete pipeline dataset")
}

func TestListUnreadableFolder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err := (&Store{dir: file}).List()
	assert.ErrorContains(t, err, "list pipeline datasets")
}

func TestLockFailure(t *testing.T) {
	s := newTestStore(t)
	require.NoError(t, s.ensure())
	// An absent parent makes opening the lock fail on every platform; some
	// systems permit flock on a directory opened read-only.
	_, err := s.lock("missing-parent/x")
	assert.ErrorIs(t, err, ErrUnsafeRoot)
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err = (&Store{dir: filepath.Join(file, "x")}).lock("x")
	assert.ErrorIs(t, err, ErrUnsafeRoot)
}

func TestFreshness(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	p := Provenance{FinishedAt: at.Add(-90 * time.Second), PipelineHash: "sha256-a"}
	assert.Equal(t, Freshness{AgeSeconds: 90}, FreshnessOf(p, "sha256-a"))
	assert.Equal(t, Freshness{AgeSeconds: 90, Stale: true, Reason: StalePipelineChanged}, FreshnessOf(p, "sha256-b"))
	assert.Equal(t, Freshness{AgeSeconds: 90, Stale: true, Reason: StalePipelineMissing}, FreshnessOf(p, ""))
	p.PipelineHash = ""
	assert.False(t, FreshnessOf(p, "sha256-b").Stale, "a dataset that recorded no definition is not judged by it")
	p.FinishedAt = at.Add(time.Hour)
	assert.Zero(t, FreshnessOf(p, "x").AgeSeconds, "a clock that went back gives no negative age")
}

func TestMaxBytes(t *testing.T) {
	assert.EqualValues(t, DefaultMaxBytes, (&Store{}).maxBytes())
	assert.EqualValues(t, 10, (&Store{MaxBytes: 10}).maxBytes())
}

func TestQueryArguments(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	none := func([]byte) error { return nil }
	assert.ErrorContains(t, s.Query(ctx, "  ", []string{"a"}, none), "is empty")
	assert.ErrorContains(t, s.Query(ctx, "select 1", nil, none), "names no dataset")
	assert.ErrorIs(t, s.Query(ctx, "select 1", []string{"missing"}, none), ErrNotFound)
	assert.ErrorContains(t, s.Query(ctx, "select 1", []string{"Bad"}, none), "invalid pipeline dataset name")
	fakeDataset(t, s, Provenance{Name: "a-b"})
	fakeDataset(t, s, Provenance{Name: "a-b0"})
	assert.ErrorContains(t, s.Query(ctx, "select 1", []string{"a-b", "a-b"}, none), "have the SQL name")
	assert.ErrorIs(t, s.Read(ctx, "missing", ReadOptions{}, none), ErrNotFound)
}
