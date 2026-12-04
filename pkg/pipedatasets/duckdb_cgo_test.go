//go:build cgo

package pipedatasets

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeDataset(t *testing.T, s *Store, name string, items ...string) Provenance {
	t.Helper()
	w, err := s.NewWriter(name)
	require.NoError(t, err)
	for _, item := range items {
		require.NoError(t, w.Write([]byte(item)))
	}
	p, err := w.Commit(context.Background(), Provenance{PipelineID: "flow", Node: "sink", RunID: "run-1", PipelineHash: "sha256-a",
		Sources: []Source{{Node: "source", Kind: "query", QueryID: "customers", Environment: "dev", Connection: "crm"}}})
	require.NoError(t, err)
	return p
}

func readAll(t *testing.T, s *Store, name string, o ReadOptions) []string {
	t.Helper()
	var rows []string
	require.NoError(t, s.Read(context.Background(), name, o, func(row []byte) error {
		rows = append(rows, string(row))
		return nil
	}))
	return rows
}

func TestWriteReadRoundTrip(t *testing.T) {
	assert.True(t, Available())
	s := newTestStore(t)
	p := writeDataset(t, s, "customers",
		`{"id":1,"email":"a***e@example.com","tags":["x"]}`,
		`{"id":2,"email":null}`,
		`{"id":3,"email":"it's@example.org"}`)
	assert.Equal(t, ProvenanceVersion, p.Version)
	assert.Equal(t, "customers", p.Name)
	assert.EqualValues(t, 3, p.Rows)
	assert.Positive(t, p.Bytes)
	assert.Positive(t, p.FileBytes)
	assert.False(t, p.Wrapped)
	assert.False(t, p.FinishedAt.Before(p.StartedAt))
	require.Len(t, p.Columns, 3)
	assert.Equal(t, Column{Name: "id", Type: "BIGINT"}, p.Columns[0])
	assert.Equal(t, "email", p.Columns[1].Name)

	got, err := s.Get("customers")
	require.NoError(t, err)
	assert.Equal(t, p.RunID, got.RunID)
	assert.Equal(t, []Source{{Node: "source", Kind: "query", QueryID: "customers", Environment: "dev", Connection: "crm"}}, got.Sources)

	rows := readAll(t, s, "customers", ReadOptions{})
	require.Len(t, rows, 3)
	assert.JSONEq(t, `{"id":1,"email":"a***e@example.com","tags":["x"]}`, rows[0])
	assert.JSONEq(t, `{"id":3,"email":"it's@example.org","tags":null}`, rows[2])
	assert.Len(t, readAll(t, s, "customers", ReadOptions{Limit: 1, Offset: 1}), 1)

	// Private files, and nothing staged is left behind.
	entries, err := os.ReadDir(s.Dir())
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
		info, err := entry.Info()
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), entry.Name())
	}
	assert.ElementsMatch(t, []string{"customers.duckdb", "customers.json", "customers.lock"}, names)
	sidecar, err := os.ReadFile(s.metaPath("customers"))
	require.NoError(t, err)
	assert.NotContains(t, string(sidecar), s.Dir(), "the sidecar holds no path")

	// A refresh replaces the snapshot.
	p2 := writeDataset(t, s, "customers", `{"id":9}`)
	assert.EqualValues(t, 1, p2.Rows)
	assert.Equal(t, []string{`{"id":9}`}, readAll(t, s, "customers", ReadOptions{}))
}

func TestValuesAreWrappedAndUnwrapped(t *testing.T) {
	s := newTestStore(t)
	p := writeDataset(t, s, "emails", `"a***e@example.com"`, `"b*b@example.org"`)
	assert.True(t, p.Wrapped)
	assert.Equal(t, []Column{{Name: "value", Type: "VARCHAR"}}, p.Columns)
	assert.Equal(t, []string{`"a***e@example.com"`, `"b*b@example.org"`}, readAll(t, s, "emails", ReadOptions{}))
}

func TestEmptyDataset(t *testing.T) {
	s := newTestStore(t)
	p := writeDataset(t, s, "nothing")
	assert.Zero(t, p.Rows)
	assert.Equal(t, []Column{{Name: "value", Type: "JSON"}}, p.Columns)
	assert.Empty(t, readAll(t, s, "nothing", ReadOptions{}))
	var rows []string
	require.NoError(t, s.Query(context.Background(), "SELECT count(*) AS n FROM nothing", []string{"nothing"}, func(row []byte) error {
		rows = append(rows, string(row))
		return nil
	}))
	assert.Equal(t, []string{`{"n":0}`}, rows)
}

func TestQueryJoinsDatasetsWithWindowFunction(t *testing.T) {
	s := newTestStore(t)
	writeDataset(t, s, "customers", `{"id":1,"name":"Alice"}`, `{"id":2,"name":"Bob"}`)
	writeDataset(t, s, "customer-orders", `{"customer":1,"total":10}`, `{"customer":1,"total":30}`, `{"customer":2,"total":5}`)
	var rows []string
	err := s.Query(context.Background(), `
		SELECT c.name, o.total, row_number() OVER (PARTITION BY c.id ORDER BY o.total DESC) AS rank
		FROM customers c JOIN customer_orders o ON o.customer = c.id
		ORDER BY c.name, rank;`,
		[]string{"customers", "customer-orders"}, func(row []byte) error {
			rows = append(rows, string(row))
			return nil
		})
	require.NoError(t, err)
	assert.Equal(t, []string{
		`{"name":"Alice","total":30,"rank":1}`,
		`{"name":"Alice","total":10,"rank":2}`,
		`{"name":"Bob","total":5,"rank":1}`,
	}, rows)
}

func TestQuerySessionReachesNothingElse(t *testing.T) {
	s := newTestStore(t)
	writeDataset(t, s, "customers", `{"id":1}`)
	outside := filepath.Join(t.TempDir(), "outside.csv")
	require.NoError(t, os.WriteFile(outside, []byte("a\n1\n"), 0o600))
	ctx := context.Background()
	none := func([]byte) error { return nil }
	for _, query := range []string{
		"SELECT * FROM read_csv('" + outside + "')",
		"SELECT * FROM '" + outside + "'",
		"SELECT 1) q; COPY (SELECT 1) TO '" + filepath.Join(t.TempDir(), "leak.csv") + "'; SELECT (2",
		"SELECT 1) q; ATTACH '" + filepath.Join(t.TempDir(), "other.duckdb") + "' AS other; SELECT (2",
		"SELECT 1) q; SET enable_external_access=true; SELECT (2",
		"SELECT 1) q; INSERT INTO pipeline_dataset_0.data VALUES (2); SELECT (2",
		"INSTALL httpfs",
	} {
		err := s.Query(ctx, query, []string{"customers"}, none)
		require.Error(t, err, query)
	}
	assert.Equal(t, []string{`{"id":1}`}, readAll(t, s, "customers", ReadOptions{}), "the dataset is unchanged")

	err := s.Query(ctx, "SELECT * FROM missing_table", []string{"customers"}, none)
	assert.ErrorContains(t, err, "pipeline dataset: query")
	stop := errors.New("stop")
	assert.ErrorIs(t, s.Query(ctx, "SELECT * FROM customers", []string{"customers"}, func([]byte) error { return stop }), stop)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	assert.ErrorIs(t, s.Query(cancelled, "SELECT * FROM customers", []string{"customers"}, none), context.Canceled)
	assert.ErrorIs(t, s.Read(cancelled, "customers", ReadOptions{}, none), context.Canceled)
}

func TestWriterBoundsAndAbort(t *testing.T) {
	s := newTestStore(t)
	_, err := s.NewWriter("Bad")
	assert.ErrorContains(t, err, "invalid pipeline dataset name")

	s.MaxBytes = 20
	w, err := s.NewWriter("big")
	require.NoError(t, err)
	require.NoError(t, w.Write([]byte(`{"a":1}`)))
	assert.EqualValues(t, 1, w.Rows())
	assert.ErrorIs(t, w.Write([]byte(`{"a":"`+strings.Repeat("x", 30)+`"}`)), ErrTooLarge)

	// One writer at a time.
	_, err = s.NewWriter("big")
	assert.ErrorIs(t, err, ErrBusy)
	w.Abort()
	w.Abort()
	_, err = w.Commit(context.Background(), Provenance{})
	assert.ErrorContains(t, err, "writer is closed")
	_, err = s.Get("big")
	assert.ErrorIs(t, err, ErrNotFound, "an aborted write leaves no dataset")
	entries, err := os.ReadDir(s.Dir())
	require.NoError(t, err)
	require.Len(t, entries, 1, "only the lock file is left")

	// The lock is free again.
	w, err = s.NewWriter("big")
	require.NoError(t, err)
	w.Abort()
}

func TestWriterStoreBound(t *testing.T) {
	s := newTestStore(t)
	for i := 0; i < MaxDatasets; i++ {
		fakeDataset(t, s, Provenance{Name: "d" + strings.Repeat("x", i%5) + "-" + string(rune('a'+i%26)) + string(rune('a'+i/26))})
	}
	list, err := s.List()
	require.NoError(t, err)
	require.Len(t, list, MaxDatasets)
	_, err = s.NewWriter("one-more")
	assert.ErrorIs(t, err, ErrTooLarge)
	// Replacing an existing dataset is still allowed.
	w, err := s.NewWriter(list[0].Name)
	require.NoError(t, err)
	w.Abort()
}

func TestWriterFailures(t *testing.T) {
	ctx := context.Background()
	restore := func() {
		osRename, osChmod, osLstat, openDuckDB, now = os.Rename, os.Chmod, os.Lstat, realOpenDuckDB, time.Now
	}
	t.Cleanup(restore)

	// The store folder cannot be made.
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err := (&Store{dir: filepath.Join(file, "x")}).NewWriter("a")
	assert.ErrorIs(t, err, ErrUnsafeRoot)

	s := newTestStore(t)
	writeDataset(t, s, "kept", `{"id":1}`)

	// A cancelled run commits nothing and keeps the previous snapshot.
	w, err := s.NewWriter("kept")
	require.NoError(t, err)
	require.NoError(t, w.Write([]byte(`{"id":2}`)))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = w.Commit(cancelled, Provenance{})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{`{"id":1}`}, readAll(t, s, "kept", ReadOptions{}))

	// Rows DuckDB cannot read.
	w, err = s.NewWriter("kept")
	require.NoError(t, err)
	require.NoError(t, w.Write([]byte(`{"id":`)))
	_, err = w.Commit(ctx, Provenance{})
	assert.ErrorContains(t, err, "pipeline dataset: materialise")
	assert.Equal(t, []string{`{"id":1}`}, readAll(t, s, "kept", ReadOptions{}))

	// Each step of putting the files in place.
	for name, breakIt := range map[string]func(){
		"open":  func() { openDuckDB = func(string) (*sql.DB, error) { return nil, errors.New("no driver") } },
		"chmod": func() { osChmod = func(string, os.FileMode) error { return errors.New("denied") } },
		"stat": func() {
			osLstat = func(name string) (os.FileInfo, error) {
				if strings.Contains(name, stageMarker) {
					return nil, errors.New("gone")
				}
				return os.Lstat(name)
			}
		},
		"rename data": func() { osRename = func(string, string) error { return errors.New("denied") } },
		"rename sidecar": func() {
			osRename = func(from, to string) error {
				if strings.HasSuffix(to, metaSuffix) {
					return errors.New("denied")
				}
				return os.Rename(from, to)
			}
		},
	} {
		w, err = s.NewWriter("victim")
		require.NoError(t, err, name)
		require.NoError(t, w.Write([]byte(`{"id":2}`)))
		breakIt()
		_, err = w.Commit(ctx, Provenance{})
		require.Error(t, err, name)
		restore()
		_, err = s.Get("victim")
		assert.ErrorIs(t, err, ErrNotFound, "%s: a failed commit leaves no dataset", name)
	}

	// The stage is closed under the writer.
	w, err = s.NewWriter("closed")
	require.NoError(t, err)
	require.NoError(t, w.stage.Close())
	require.NoError(t, w.Write([]byte(`{"id":2}`)))
	_, err = w.Commit(ctx, Provenance{})
	assert.ErrorContains(t, err, "stage pipeline dataset")
	w, err = s.NewWriter("closed")
	require.NoError(t, err)
	require.NoError(t, w.stage.Close())
	assert.ErrorContains(t, w.Write([]byte(`{"big":"`+strings.Repeat("x", 300<<10)+`"}`)), "stage pipeline dataset")
	w.Abort()

	// The old sidecar cannot be removed.
	writeDataset(t, s, "stuck", `{"id":1}`)
	w, err = s.NewWriter("stuck")
	require.NoError(t, err)
	require.NoError(t, os.Remove(s.metaPath("stuck")))
	require.NoError(t, os.MkdirAll(filepath.Join(s.metaPath("stuck"), "x"), 0o700))
	_, err = w.Commit(ctx, Provenance{})
	assert.ErrorIs(t, err, ErrUnsafeRoot)

	// The stage folder disappears before the sidecar is written.
	gone := newTestStore(t)
	w, err = gone.NewWriter("a")
	require.NoError(t, err)
	osChmod = func(name string, mode os.FileMode) error {
		_ = os.Rename(gone.Dir(), gone.Dir()+"-moved")
		return nil
	}
	osLstat = func(name string) (os.FileInfo, error) {
		return os.Lstat(strings.Replace(name, gone.Dir(), gone.Dir()+"-moved", 1))
	}
	_, err = w.Commit(ctx, Provenance{})
	assert.ErrorIs(t, err, ErrUnsafeRoot)
}

var realOpenDuckDB = openDuckDB

func TestReadFailures(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { openDuckDB = realOpenDuckDB })
	s := newTestStore(t)
	none := func([]byte) error { return nil }
	fakeDataset(t, s, Provenance{Name: "broken", Rows: 1})
	assert.ErrorContains(t, s.Read(ctx, "broken", ReadOptions{}, none), "pipeline dataset: open")
	assert.ErrorContains(t, s.Query(ctx, "select 1", []string{"broken"}, none), "prepare the query session")

	writeDataset(t, s, "ok", `{"id":1}`, `{"id":2}`)
	stop := errors.New("stop")
	assert.ErrorIs(t, s.Read(ctx, "ok", ReadOptions{}, func([]byte) error { return stop }), stop)

	openDuckDB = func(string) (*sql.DB, error) { return nil, errors.New("no driver") }
	assert.ErrorContains(t, s.Read(ctx, "ok", ReadOptions{}, none), "pipeline dataset: open")
	assert.ErrorContains(t, s.Query(ctx, "select 1", []string{"ok"}, none), "pipeline dataset: open")
	_, err := materialize(ctx, "x", "y", 0)
	assert.ErrorContains(t, err, "pipeline dataset: open")
}

// Failures a real DuckDB file does not produce on demand, through a mocked driver.
func TestDriverFailures(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { openDuckDB = realOpenDuckDB })
	none := func([]byte) error { return nil }
	boom := errors.New("boom")
	mocked := func(t *testing.T, expect func(sqlmock.Sqlmock)) {
		t.Helper()
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		expect(mock)
		openDuckDB = func(string) (*sql.DB, error) { return db, nil }
	}
	columns := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"column_name", "data_type"}).AddRow("id", "BIGINT")
	}

	mocked(t, func(m sqlmock.Sqlmock) {
		m.ExpectExec("CREATE TABLE").WillReturnResult(sqlmock.NewResult(0, 0))
		m.ExpectQuery("information_schema").WillReturnRows(columns())
		m.ExpectClose().WillReturnError(boom)
	})
	_, err := materialize(ctx, "db", "rows", 1)
	assert.EqualError(t, err, "pipeline dataset: close: boom")

	mocked(t, func(m sqlmock.Sqlmock) {
		m.ExpectExec("CREATE TABLE").WillReturnResult(sqlmock.NewResult(0, 0))
		m.ExpectQuery("information_schema").WillReturnError(boom)
		m.ExpectClose()
	})
	_, err = materialize(ctx, "db", "rows", 1)
	assert.EqualError(t, err, "pipeline dataset: describe: boom")

	mocked(t, func(m sqlmock.Sqlmock) {
		m.ExpectExec("CREATE TABLE").WillReturnResult(sqlmock.NewResult(0, 0))
		m.ExpectQuery("information_schema").WillReturnRows(sqlmock.NewRows([]string{"only"}).AddRow("id"))
		m.ExpectClose()
	})
	_, err = materialize(ctx, "db", "rows", 1)
	assert.ErrorContains(t, err, "pipeline dataset: describe")

	mocked(t, func(m sqlmock.Sqlmock) {
		m.ExpectQuery("to_json").WillReturnRows(sqlmock.NewRows([]string{"a", "b"}).AddRow("1", "2"))
	})
	assert.ErrorContains(t, readTable(ctx, "db", false, ReadOptions{}, none), "pipeline dataset: read")

	mocked(t, func(m sqlmock.Sqlmock) {
		m.ExpectQuery("to_json").WillReturnRows(sqlmock.NewRows([]string{"a"}).AddRow("{}").AddRow("{}").RowError(1, boom))
	})
	assert.EqualError(t, readTable(ctx, "db", true, ReadOptions{}, none), "pipeline dataset: read: boom")
}

// A build without cgo answers ErrRequiresCGO before it touches the store;
// duckdb_nocgo_test.go holds the same checks for that build.
func TestUnavailable(t *testing.T) {
	t.Cleanup(func() { duckDBAvailable = Available })
	s := newTestStore(t)
	writeDataset(t, s, "a", `{"id":1}`)
	duckDBAvailable = func() bool { return false }
	ctx := context.Background()
	none := func([]byte) error { return nil }
	_, err := s.NewWriter("a")
	assert.ErrorIs(t, err, ErrRequiresCGO)
	assert.ErrorIs(t, s.Read(ctx, "a", ReadOptions{}, none), ErrRequiresCGO)
	assert.ErrorIs(t, s.Query(ctx, "select 1", []string{"a"}, none), ErrRequiresCGO)
}

func TestStageCannotBeCreated(t *testing.T) {
	t.Cleanup(func() { osCreateTemp = os.CreateTemp })
	s := newTestStore(t)
	osCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("denied") }
	_, err := s.NewWriter("a")
	assert.ErrorIs(t, err, ErrUnsafeRoot)
	osCreateTemp = os.CreateTemp
	w, err := s.NewWriter("a")
	require.NoError(t, err, "the lock was released")
	w.Abort()
}

func TestDuckErr(t *testing.T) {
	assert.Equal(t, context.Canceled, duckErr("x", context.Canceled))
	assert.Equal(t, context.DeadlineExceeded, duckErr("x", context.DeadlineExceeded))
	assert.EqualError(t, duckErr("open", errors.New("boom")), "pipeline dataset: open: boom")
}
