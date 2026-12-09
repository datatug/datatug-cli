// Package pipedatasets keeps pipeline datasets: named snapshots of a stream
// that a pipeline materialised into DuckDB with the `builtin:datatug/dataset`
// sink, to be read back, joined and analysed with SQL.
//
// The word "dataset" already names a recordset definition of a DataTug project
// (`datatug dataset`), so the DuckDB materialisations are always called
// pipeline datasets, in code, in the CLI and in the API.
//
// A pipeline dataset is an explicit cache, never a transparent proxy: it holds
// what one run wrote and changes only when a run writes it again. Every
// dataset is one DuckDB file `<name>.duckdb` with the single table `data`, and
// a provenance sidecar `<name>.json` that says which pipeline, node and run
// wrote it, from which queries, when, and under which pipeline definition.
//
// The files hold rows a policy admitted for one person, so they live outside
// every Git repository, below ~/.datatug/pipeline-datasets/<project-key>/:
// directories are 0700 and files 0600, a root inside a Git repository or
// behind a link is refused, a dataset is written beside its final name and
// renamed into place, and one writer at a time holds the dataset's lock while
// readers keep reading the file they opened.
//
// DuckDB needs cgo. A build without it keeps every listing and provenance
// function and answers ErrRequiresCGO where rows would be written or read.
package pipedatasets

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/datatug/datatug-cli/pkg/gitpath"
	"github.com/datatug/datatug-cli/pkg/sessionstore"
	"github.com/gofrs/flock"
)

const (
	// DefaultDir is the root of every project's pipeline datasets, below the
	// user's home directory.
	DefaultDir = ".datatug/pipeline-datasets"
	// DefaultMaxBytes bounds the staged rows of one dataset.
	DefaultMaxBytes = 2 << 30
	// MaxDatasets bounds the datasets of one project.
	MaxDatasets = 500
	// TableName is the table of a dataset file.
	TableName = "data"
	// ValueColumn is the column that holds an item that is not a JSON object.
	ValueColumn = "value"

	dataSuffix  = ".duckdb"
	metaSuffix  = ".json"
	lockSuffix  = ".lock"
	stageMarker = ".stage-"
)

// Errors a caller can test for.
var (
	// ErrRequiresCGO is returned where DuckDB is needed in a build without cgo.
	ErrRequiresCGO = errors.New("pipeline datasets need DuckDB, which requires a cgo build of datatug (CGO_ENABLED=1)")
	// ErrNotFound is returned for a dataset that is not there.
	ErrNotFound = errors.New("pipeline dataset not found")
	// ErrBusy is returned when another run is writing the dataset.
	ErrBusy = errors.New("pipeline dataset is being written by another run")
	// ErrTooLarge is returned when a dataset would pass the store's size bound.
	ErrTooLarge = errors.New("pipeline dataset is larger than the store allows")
	// ErrInsideGit is returned for a root inside a Git repository.
	ErrInsideGit = errors.New("pipeline datasets must be stored outside Git repositories")
	// ErrUnsafeRoot is returned for a root that is a link, is not a directory,
	// or cannot be made private.
	ErrUnsafeRoot = errors.New("pipeline datasets root is not a private directory")
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidName reports whether name can name a pipeline dataset.
func ValidName(name string) bool { return namePattern.MatchString(name) }

func checkName(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid pipeline dataset name %q: must match %s", name, namePattern)
	}
	return nil
}

// TableIdentifier is the SQL name of a dataset in a query over datasets: the
// name with every `-` replaced by `_`.
func TableIdentifier(name string) string { return strings.ReplaceAll(name, "-", "_") }

// Seams for tests.
var (
	userHomeDir = os.UserHomeDir
	now         = time.Now
	osLstat     = os.Lstat
	osRename    = os.Rename
	osChmod     = os.Chmod
	// duckDBAvailable is Available; a test turns it off to reach the answers
	// of a build without cgo.
	duckDBAvailable = Available
	osCreateTemp    = os.CreateTemp
)

// DefaultBase is ~/.datatug/pipeline-datasets.
func DefaultBase() (string, error) {
	home, err := userHomeDir()
	if err != nil || home == "" {
		return "", ErrUnsafeRoot
	}
	return filepath.Join(home, filepath.FromSlash(DefaultDir)), nil
}

var keyUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// ProjectKey names the folder of a project's datasets: a readable form of the
// project id and a digest of the project's folder, so two checkouts of one
// project keep separate caches.
func ProjectKey(projectID, projectDir string) string {
	abs, _ := filepath.Abs(projectDir) // fails only without a working directory
	sum := sha256.Sum256([]byte(filepath.Clean(abs) + "\x00" + filepath.Base(projectDir)))
	label := strings.Trim(keyUnsafe.ReplaceAllString(strings.ToLower(projectID), "-"), "-")
	if len(label) > 40 {
		label = label[:40]
	}
	if label == "" {
		label = "project"
	}
	return label + "-" + hex.EncodeToString(sum[:6])
}

// Store is the pipeline datasets of one project.
type Store struct {
	dir string
	// MaxBytes bounds the staged rows of one dataset (DefaultMaxBytes when 0).
	MaxBytes int64
}

// OpenDefault opens the store of a project below DefaultBase.
func OpenDefault(projectID, projectDir string) (*Store, error) {
	base, err := DefaultBase()
	if err != nil {
		return nil, err
	}
	return Open(base, ProjectKey(projectID, projectDir))
}

// Open checks the folder base/projectKey without creating it: it must not lie
// inside a Git working tree or a bare repository, and must not be a link or
// anything but a directory (sessionstore.ResolvePrivateDirectory).
func Open(base, projectKey string) (*Store, error) {
	if base == "" || !namePattern.MatchString(projectKey) {
		return nil, ErrUnsafeRoot
	}
	abs := filepath.Join(base, projectKey)
	resolved, err := sessionstore.ResolvePrivateDirectory(abs)
	if err != nil {
		if inside, gitErr := gitpath.Inside(abs, osLstat); gitErr == nil && inside {
			return nil, ErrInsideGit
		}
		return nil, ErrUnsafeRoot
	}
	if inside, err := gitpath.Inside(resolved, osLstat); err != nil || inside {
		return nil, ErrInsideGit
	}
	return &Store{dir: resolved}, nil
}

// Dir is the folder of the store.
func (s *Store) Dir() string { return s.dir }

func (s *Store) maxBytes() int64 {
	if s.MaxBytes > 0 {
		return s.MaxBytes
	}
	return DefaultMaxBytes
}

// ensure creates the folder, private, and keeps an existing one private.
func (s *Store) ensure() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return ErrUnsafeRoot
	}
	info, err := osLstat(s.dir)
	if err != nil || !info.IsDir() {
		return ErrUnsafeRoot
	}
	if info.Mode().Perm() != 0o700 {
		if err := osChmod(s.dir, 0o700); err != nil {
			return ErrUnsafeRoot
		}
	}
	return nil
}

func (s *Store) dataPath(name string) string { return filepath.Join(s.dir, name+dataSuffix) }
func (s *Store) metaPath(name string) string { return filepath.Join(s.dir, name+metaSuffix) }

// Column is one column of a dataset, with the DuckDB type it was given.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Source is one query a dataset was read from. It names the query and the
// connection by their project ids and never holds a credential or a URL.
type Source struct {
	// Node is the pipeline node that ran the query.
	Node string `json:"node"`
	// Kind is `query` (a saved query), `sql` or `tugql` (inline text).
	Kind        string `json:"kind"`
	QueryID     string `json:"queryId,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Connection is the id of the project database the query ran against.
	Connection string `json:"connection,omitempty"`
	// TextHash is the SHA-256 of an inline query text.
	TextHash string `json:"textHash,omitempty"`
}

// WrittenBy is the session a dataset was written under. A dataset holds the
// rows that session was allowed to read, so a host gives its rows back only
// to the same session (or to the local owner of the project).
type WrittenBy struct {
	// Principal is the id of the principal, for people to read; empty when
	// the session had none.
	Principal string `json:"principal,omitempty"`
	// Context identifies the principal together with the exact policies that
	// decided what it could read. It holds no policy text and no path.
	Context string `json:"context"`
}

// Provenance is the sidecar of a dataset: who wrote it, from what, and when.
type Provenance struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	// PipelineID, Node and RunID say which node of which run wrote the dataset.
	PipelineID string `json:"pipelineId"`
	Node       string `json:"node"`
	RunID      string `json:"runId"`
	// PipelineHash is the digest of the pipeline definition the run executed;
	// the dataset is stale when the definition no longer has it.
	PipelineHash string    `json:"pipelineHash,omitempty"`
	StartedAt    time.Time `json:"startedAt"`
	FinishedAt   time.Time `json:"finishedAt"`
	Rows         int64     `json:"rows"`
	// Bytes is the size of the rows as NDJSON; FileBytes of the DuckDB file.
	Bytes     int64    `json:"bytes"`
	FileBytes int64    `json:"fileBytes"`
	Columns   []Column `json:"columns"`
	// Wrapped is true when the items were not JSON objects and each was stored
	// as {"value": item}.
	Wrapped bool     `json:"wrapped,omitempty"`
	Sources []Source `json:"sources"`
	// WrittenBy is absent in a sidecar written before sessions were recorded.
	WrittenBy *WrittenBy `json:"writtenBy,omitempty"`
}

// ProvenanceVersion is the format marker of a sidecar.
const ProvenanceVersion = 1

func readProvenance(path string) (Provenance, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Provenance{}, ErrNotFound
		}
		return Provenance{}, fmt.Errorf("read pipeline dataset provenance: %w", errors.Unwrap(err))
	}
	var p Provenance
	if err := json.Unmarshal(data, &p); err != nil || p.Version != ProvenanceVersion {
		return Provenance{}, fmt.Errorf("pipeline dataset provenance is not a version %d sidecar", ProvenanceVersion)
	}
	return p, nil
}

// Get returns the provenance of a dataset. A dataset exists when both its
// sidecar and its DuckDB file do.
func (s *Store) Get(name string) (Provenance, error) {
	if err := checkName(name); err != nil {
		return Provenance{}, err
	}
	p, err := readProvenance(s.metaPath(name))
	if err != nil {
		return Provenance{}, err
	}
	if info, err := osLstat(s.dataPath(name)); err != nil || !info.Mode().IsRegular() {
		return Provenance{}, ErrNotFound
	}
	p.Name = name
	return p, nil
}

// List returns the provenance of every dataset, sorted by name. A sidecar
// that cannot be read is skipped: one bad file does not hide the others.
func (s *Store) List() ([]Provenance, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("list pipeline datasets: %w", errors.Unwrap(err))
	}
	var out []Provenance
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), metaSuffix)
		if !ok || !ValidName(name) {
			continue
		}
		if p, err := s.Get(name); err == nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Delete removes a dataset. A dataset that is not there is ErrNotFound; one
// that is being written is ErrBusy.
func (s *Store) Delete(name string) error {
	if _, err := s.Get(name); err != nil {
		return err
	}
	lock, err := s.lock(name)
	if err != nil {
		return err
	}
	defer unlock(lock)
	// The sidecar goes first: a dataset without one does not exist.
	for _, path := range []string{s.metaPath(name), s.dataPath(name)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("delete pipeline dataset: %w", errors.Unwrap(err))
		}
	}
	return nil
}

func (s *Store) lock(name string) (*flock.Flock, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(s.dir, name+lockSuffix), flock.SetPermissions(0o600))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, ErrUnsafeRoot
	}
	if !locked {
		return nil, ErrBusy
	}
	return lock, nil
}

func unlock(lock *flock.Flock) { _ = lock.Unlock() }

// Writer stages the rows of one dataset. Exactly one of Commit and Abort ends
// it; until Commit the stored dataset, if any, is untouched.
type Writer struct {
	store   *Store
	name    string
	lock    *flock.Flock
	stage   *os.File
	buf     *bufio.Writer
	rows    int64
	bytes   int64
	wrapped bool
	started time.Time
	done    bool
}

// NewWriter takes the dataset's lock and opens its stage. It fails with
// ErrRequiresCGO before anything is written in a build without DuckDB, and
// with ErrBusy while another run writes the same dataset.
func (s *Store) NewWriter(name string) (*Writer, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if !duckDBAvailable() {
		return nil, ErrRequiresCGO
	}
	lock, err := s.lock(name)
	if err != nil {
		return nil, err
	}
	if _, statErr := osLstat(s.metaPath(name)); statErr != nil {
		// A new dataset: the store's own bound applies.
		if existing, _ := s.List(); len(existing) >= MaxDatasets {
			unlock(lock)
			return nil, fmt.Errorf("%w: a project keeps at most %d pipeline datasets", ErrTooLarge, MaxDatasets)
		}
	}
	stage, err := osCreateTemp(s.dir, name+stageMarker+"*.ndjson")
	if err != nil {
		unlock(lock)
		return nil, ErrUnsafeRoot
	}
	return &Writer{store: s, name: name, lock: lock, stage: stage, buf: bufio.NewWriterSize(stage, 256<<10), started: now().UTC()}, nil
}

// Write stages one item, the bytes of one JSON value. An item that is not a
// JSON object is stored as {"value": item}.
func (w *Writer) Write(item []byte) error {
	line := item
	if len(item) == 0 || item[0] != '{' {
		w.wrapped = true
		line = make([]byte, 0, len(item)+12)
		line = append(line, `{"`+ValueColumn+`":`...)
		line = append(line, item...)
		line = append(line, '}')
	}
	w.bytes += int64(len(line)) + 1
	if w.bytes > w.store.maxBytes() {
		return fmt.Errorf("%w: more than %d bytes of rows", ErrTooLarge, w.store.maxBytes())
	}
	w.rows++
	if _, err := w.buf.Write(line); err != nil {
		return fmt.Errorf("stage pipeline dataset: %w", errors.Unwrap(err))
	}
	return w.buf.WriteByte('\n')
}

// Rows is the number of items staged so far.
func (w *Writer) Rows() int64 { return w.rows }

// Abort drops the stage and releases the lock. It is safe after Commit.
func (w *Writer) Abort() {
	if w.done {
		return
	}
	w.done = true
	_ = w.stage.Close()
	_ = os.Remove(w.stage.Name())
	unlock(w.lock)
}

// Commit builds the DuckDB file from the stage, writes the sidecar and puts
// both in place. p carries what the caller knows (pipeline, node, run,
// sources, pipeline hash); the store fills in the rest.
func (w *Writer) Commit(ctx context.Context, p Provenance) (Provenance, error) {
	if w.done {
		return Provenance{}, errors.New("pipeline dataset writer is closed")
	}
	defer w.Abort()
	if err := errors.Join(w.buf.Flush(), w.stage.Close()); err != nil {
		return Provenance{}, fmt.Errorf("stage pipeline dataset: %w", err)
	}
	stageDB := strings.TrimSuffix(w.stage.Name(), ".ndjson") + dataSuffix
	defer func() {
		_ = os.Remove(stageDB)
		_ = os.Remove(stageDB + ".wal")
	}()
	columns, err := materialize(ctx, stageDB, w.stage.Name(), w.rows)
	if err != nil {
		return Provenance{}, err
	}
	if err := osChmod(stageDB, 0o600); err != nil {
		return Provenance{}, ErrUnsafeRoot
	}
	info, err := osLstat(stageDB)
	if err != nil {
		return Provenance{}, ErrUnsafeRoot
	}
	p.Version, p.Name = ProvenanceVersion, w.name
	p.StartedAt, p.FinishedAt = w.started, now().UTC()
	p.Rows, p.Bytes, p.FileBytes, p.Columns, p.Wrapped = w.rows, w.bytes, info.Size(), columns, w.wrapped
	if p.Sources == nil {
		p.Sources = []Source{}
	}
	meta, _ := json.MarshalIndent(p, "", "  ") // Provenance holds nothing that cannot be encoded
	stageMeta := stageDB + metaSuffix
	if err := os.WriteFile(stageMeta, append(meta, '\n'), 0o600); err != nil {
		return Provenance{}, ErrUnsafeRoot
	}
	defer func() { _ = os.Remove(stageMeta) }()
	// The sidecar of the previous snapshot is removed first, and the new one is
	// put in place last, so a sidecar never describes rows it did not see.
	if err := os.Remove(w.store.metaPath(w.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Provenance{}, ErrUnsafeRoot
	}
	if err := osRename(stageDB, w.store.dataPath(w.name)); err != nil {
		return Provenance{}, ErrUnsafeRoot
	}
	if err := osRename(stageMeta, w.store.metaPath(w.name)); err != nil {
		return Provenance{}, ErrUnsafeRoot
	}
	return p, nil
}

// ReadOptions bound a read.
type ReadOptions struct {
	// Limit is the most rows to return; 0 is all of them.
	Limit int
	// Offset skips rows.
	Offset int
}

// Read calls emit with every row of a dataset as the bytes of one JSON
// object, in stored order. A dataset whose items were wrapped is returned
// unwrapped, as the items it was given.
func (s *Store) Read(ctx context.Context, name string, o ReadOptions, emit func(row []byte) error) error {
	p, err := s.Get(name)
	if err != nil {
		return err
	}
	if !duckDBAvailable() {
		return ErrRequiresCGO
	}
	if p.Rows == 0 {
		return nil
	}
	return readTable(ctx, s.dataPath(name), p.Wrapped, o, emit)
}

// Query runs one SELECT over the named datasets, each visible as a table
// named TableIdentifier(name), and calls emit with every result row as the
// bytes of one JSON object. The query runs in a DuckDB session that has the
// datasets attached read-only and no other access: no files, no network, no
// extensions, no configuration changes.
func (s *Store) Query(ctx context.Context, sqlText string, names []string, emit func(row []byte) error) error {
	if strings.TrimSpace(sqlText) == "" {
		return errors.New("the SQL of a query over pipeline datasets is empty")
	}
	if len(names) == 0 {
		return errors.New("a query over pipeline datasets names no dataset")
	}
	tables := make(map[string]string, len(names))
	for _, name := range names {
		if _, err := s.Get(name); err != nil {
			if errors.Is(err, ErrNotFound) {
				return fmt.Errorf("%w: %q", ErrNotFound, name)
			}
			return err
		}
		id := TableIdentifier(name)
		if _, taken := tables[id]; taken {
			return fmt.Errorf("pipeline datasets %q: two of them have the SQL name %q", names, id)
		}
		tables[id] = s.dataPath(name)
	}
	if !duckDBAvailable() {
		return ErrRequiresCGO
	}
	return queryTables(ctx, tables, sqlText, emit)
}

// Freshness says how old a dataset is and whether its pipeline changed since.
type Freshness struct {
	AgeSeconds int64 `json:"ageSeconds"`
	// Stale is true when the pipeline that wrote the dataset no longer has
	// the definition it had then, or is gone.
	Stale  bool   `json:"stale"`
	Reason string `json:"reason,omitempty"`
}

// Stale reasons.
const (
	StalePipelineChanged = "pipeline-changed"
	StalePipelineMissing = "pipeline-missing"
)

// FreshnessOf judges p against the current digest of its pipeline's
// definition; currentHash is "" when the pipeline is gone.
func FreshnessOf(p Provenance, currentHash string) Freshness {
	f := Freshness{AgeSeconds: int64(now().Sub(p.FinishedAt) / time.Second)}
	if f.AgeSeconds < 0 {
		f.AgeSeconds = 0
	}
	switch {
	case currentHash == "":
		f.Stale, f.Reason = true, StalePipelineMissing
	case p.PipelineHash != "" && p.PipelineHash != currentHash:
		f.Stale, f.Reason = true, StalePipelineChanged
	}
	return f
}
