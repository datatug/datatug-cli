package pipelines

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage"
	openflange "github.com/openflange/openflange-go"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/pipetest"
	"github.com/openflange/openflange-go/registry"
	"github.com/openflange/openflange-go/resolve"
)

// SearchQuery selects registry pipes.
type SearchQuery struct {
	Text              string
	Language          string
	Runtime           string
	License           string
	IncludeDeprecated bool
	// Limit is the most hits to return (default 50, at most 200).
	Limit int
}

// Search searches the registry index.
func (w *Workspace) Search(ctx context.Context, q SearchQuery) (*RegistrySearch, error) {
	index, err := w.loadIndex(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case q.Limit <= 0:
		q.Limit = 50
	case q.Limit > 200:
		q.Limit = 200
	}
	out := &RegistrySearch{Registry: w.RegistryLocation(), Pipes: []RegistryPipe{}}
	for _, hit := range index.Search(registry.Query{Text: q.Text, Language: q.Language, Runtime: q.Runtime, License: q.License,
		IncludeDeprecated: q.IncludeDeprecated, Limit: q.Limit}) {
		out.Pipes = append(out.Pipes, RegistryPipe{ID: hit.ID, Title: hit.Title, Description: hit.Description, License: hit.License,
			Keywords: hit.Keywords, Languages: hit.Languages, Runtimes: hit.Runtimes, Latest: hit.Latest,
			Distribution: hit.Distribution.Type, Deprecated: hit.Deprecated.Deprecated, Score: hit.Score})
	}
	return out, nil
}

// Import fetches a registry pipe, copies its files into the project's pipes/
// folder and pins it in the project's lockfile: the reference it came from,
// the exact distribution, its version and the integrity of its files.
func (w *Workspace) Import(ctx context.Context, req ImportRequest) (*ImportResult, error) {
	if _, _, _, ok := registry.SplitRef(req.Reference); !ok {
		return nil, errs.New(errs.Ref, "%q is not a registry reference", req.Reference).WithHint("a registry pipe is `<publisher>/<name>`, optionally with `@<range>`")
	}
	var warnings []string
	w.resolver.Warn = func(msg string) { warnings = append(warnings, w.scrub(msg)) }
	defer func() { w.resolver.Warn = nil }()
	resolved, err := w.resolver.Resolve(ctx, req.Reference, w.Project.Dir)
	if err != nil {
		return nil, err
	}
	m := resolved.Manifest
	id := req.As
	if id == "" {
		id = m.ID
	}
	if err := datatug.ValidatePipelineID("pipe", id); err != nil {
		return nil, errs.New(errs.Param, "%s", err.Error()).WithHint("choose the id of the project pipe with `as`")
	}
	if _, err := w.store.LoadPipe(ctx, id); err == nil && !req.Replace {
		return nil, errs.New(errs.Duplicate, "the project already has a pipe %q", id).WithHint("import it under another id (`as`), or replace it")
	}
	doc := &datatug.PipeDocument{ID: id}
	for _, file := range m.Files() {
		rel, err := filepath.Rel(m.Dir, file)
		if err != nil || strings.HasPrefix(rel, "..") {
			return nil, errs.New(errs.Path, "the pipe %s uses a file outside its own folder; it cannot be imported", req.Reference)
		}
		data, err := osReadFile(file)
		if err != nil {
			return nil, errs.New(errs.Runtime, "the fetched pipe %s is not readable", req.Reference)
		}
		doc.Files = append(doc.Files, datatug.PipeFile{Path: filepath.ToSlash(rel), Content: data})
	}
	if err := doc.Validate(); err != nil {
		return nil, errs.New(errs.Manifest, "%s", err.Error())
	}
	if err := w.store.SavePipe(ctx, doc); err != nil {
		return nil, err
	}
	integrity, err := pipeIntegrity(m)
	if err != nil {
		return nil, err
	}
	if w.lock == nil {
		w.lock = &resolve.Lockfile{Path: w.LockPath(), Dependencies: map[string]*resolve.Dependency{}}
		w.resolver.Lock = w.lock
	}
	publisher, name, _, _ := registry.SplitRef(req.Reference)
	key := publisher + "/" + name
	for existing, dep := range w.lock.Dependencies {
		if dep.Extra[lockImportedKey] == storage.PipesFolder+"/"+id {
			delete(w.lock.Dependencies, existing)
		}
	}
	_, revision, _ := strings.Cut(resolved.Location, "#")
	revision, _, _ = strings.Cut(revision, ":")
	w.lock.Dependencies[key] = &resolve.Dependency{Resolved: resolved.Location, Version: m.Version, Revision: revision, Integrity: integrity,
		Extra: map[string]any{lockImportedKey: storage.PipesFolder + "/" + id}}
	if err := w.lock.Save(); err != nil {
		return nil, errs.New(errs.Lock, "%s could not be written", resolve.LockFileName)
	}
	pipe, err := w.Pipe(ctx, id)
	if err != nil {
		return nil, err
	}
	return &ImportResult{Pipe: *pipe, Lockfile: resolve.LockFileName, Warnings: warnings}, nil
}

// TestPipes runs the portable tests of one project pipe, or of all of them
// when id is "".
func (w *Workspace) TestPipes(ctx context.Context, id string, onResult func(TestCase)) (*TestResult, error) {
	target := filepath.Join(w.Project.Dir, storage.PipesFolder)
	if id != "" {
		pipe, err := w.Pipe(ctx, id)
		if err != nil {
			return nil, err
		}
		if pipe.Source != PipeSourceProject {
			return nil, errs.New(errs.Ref, "%s is not a pipe of this project; only project pipes carry tests here", id)
		}
		target = w.pipeDir(pipe.ID)
	} else if _, err := os.Stat(target); err != nil {
		return &TestResult{Results: []TestCase{}}, nil
	}
	testCase := func(r pipetest.Result) TestCase {
		c := TestCase{File: w.rel(r.File), Name: r.Name, Line: r.Line, Passed: r.Passed, DurationMs: r.DurationMs, Status: r.Status, Error: r.Error}
		for _, failure := range r.Failures {
			c.Failures = append(c.Failures, TestFailure{Port: failure.Port, Message: w.scrub(failure.Message), Diff: failure.Diff})
		}
		return c
	}
	options := pipetest.Options{Registry: w.Engine.Registry, Resolver: w.Engine.Resolver, EvalExpr: openflange.EvalExpr}
	if onResult != nil {
		options.OnResult = func(r pipetest.Result) { onResult(testCase(r)) }
	}
	summary, err := pipetest.Run(ctx, target, options)
	if err != nil {
		return nil, err
	}
	out := &TestResult{Passed: summary.Passed, Failed: summary.Failed, Files: summary.Files, Results: []TestCase{}}
	for _, r := range summary.Results {
		out.Results = append(out.Results, testCase(r))
	}
	return out, nil
}

func (w *Workspace) datasets() (*pipedatasets.Store, error) {
	if w.opts.Datasets == nil {
		reason := w.opts.DatasetsUnavailable
		if reason == "" {
			reason = datasetsUnavailableDefault
		}
		return nil, errs.New(errs.Unsupported, "pipeline datasets are not available: %s", reason)
	}
	return w.opts.Datasets, nil
}

func (w *Workspace) dataset(ctx context.Context, p pipedatasets.Provenance) Dataset {
	if p.Sources == nil {
		p.Sources = []pipedatasets.Source{}
	}
	if p.Columns == nil {
		p.Columns = []pipedatasets.Column{}
	}
	d := Dataset{Provenance: p, Freshness: pipedatasets.FreshnessOf(p, w.PipelineHash(ctx, p.PipelineID)), Table: pipedatasets.TableIdentifier(p.Name)}
	if err := w.mayReadRows(p); err != nil {
		d.Unreadable = errs.As(err, errs.Permission).Message
	}
	d.Readable = d.Unreadable == ""
	return d
}

// mayReadRows decides whether this host's session reads the rows of a
// dataset: the operator always, anyone else only the datasets written under
// the same principal and policies. A dataset keeps what its writer was
// allowed to read, so it must not widen what another session sees.
func (w *Workspace) mayReadRows(p pipedatasets.Provenance) error {
	access := w.opts.Access
	switch {
	case access.Operator:
		return nil
	case p.WrittenBy == nil || p.WrittenBy.Context == "":
		return errs.New(errs.Permission, "the pipeline dataset %q does not record the session that wrote it; only the owner of the project reads it", p.Name).
			WithHint("refresh the dataset to write it under this session")
	case access.Context == "" || access.Context != p.WrittenBy.Context:
		return errs.New(errs.Permission, "the pipeline dataset %q was written under another principal or other policies; this session does not read its rows", p.Name).
			WithHint("refresh the dataset to write it under this session")
	}
	return nil
}

// mayReadDatasets is mayReadRows for the datasets a node names. A dataset
// that does not exist is left to the read, which reports it.
func (w *Workspace) mayReadDatasets(names []string) error {
	for _, name := range names {
		p, err := w.opts.Datasets.Get(name)
		if err != nil {
			continue
		}
		if err := w.mayReadRows(p); err != nil {
			return err
		}
	}
	return nil
}

// Datasets lists the project's pipeline datasets, sorted by name. A host
// without a dataset store has none.
func (w *Workspace) Datasets(ctx context.Context) ([]Dataset, error) {
	out := []Dataset{}
	if w.opts.Datasets == nil {
		return out, nil
	}
	list, err := w.opts.Datasets.List()
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		out = append(out, w.dataset(ctx, p))
	}
	return out, nil
}

// Dataset returns one pipeline dataset.
func (w *Workspace) Dataset(ctx context.Context, name string) (*Dataset, error) {
	store, err := w.datasets()
	if err != nil {
		return nil, err
	}
	p, err := store.Get(name)
	if err != nil {
		return nil, w.datasetNotFound(err, name)
	}
	d := w.dataset(ctx, p)
	return &d, nil
}

func (w *Workspace) datasetNotFound(err error, name string) error {
	if !errors.Is(err, pipedatasets.ErrNotFound) {
		return err
	}
	var names []string
	if list, listErr := w.opts.Datasets.List(); listErr == nil {
		for _, p := range list {
			names = append(names, p.Name)
		}
	}
	return notFound("pipeline dataset", name, names)
}

// DatasetPreview returns the first rows of a pipeline dataset (default 100,
// at most MaxPreviewLimit).
func (w *Workspace) DatasetPreview(ctx context.Context, name string, limit int) (*DatasetPreview, error) {
	d, err := w.Dataset(ctx, name)
	if err != nil {
		return nil, err
	}
	switch {
	case limit <= 0:
		limit = DefaultPreviewLimit
	case limit > MaxPreviewLimit:
		limit = MaxPreviewLimit
	}
	if err := w.mayReadRows(d.Provenance); err != nil {
		return nil, err
	}
	p := &DatasetPreview{Name: name, Items: []json.RawMessage{}, Limit: limit, Rows: d.Rows, Freshness: d.Freshness}
	err = w.opts.Datasets.Read(ctx, name, pipedatasets.ReadOptions{Limit: limit}, func(row []byte) error {
		p.Items = append(p.Items, json.RawMessage(append([]byte(nil), row...)))
		return nil
	})
	if err != nil {
		return nil, err
	}
	p.Truncated = d.Rows > int64(len(p.Items))
	p.Columns = inferColumns(p.Items)
	return p, nil
}

// DeleteDataset removes a pipeline dataset.
func (w *Workspace) DeleteDataset(name string) error {
	store, err := w.datasets()
	if err != nil {
		return err
	}
	return w.datasetNotFound(store.Delete(name), name)
}

// Refresh starts a run of the pipeline that wrote a pipeline dataset: a
// dataset is refreshed only by running its pipeline again.
func (m *Manager) Refresh(ctx context.Context, w *Workspace, name string, req RunRequest) (*Run, error) {
	d, err := w.Dataset(ctx, name)
	if err != nil {
		return nil, err
	}
	if w.PipelineHash(ctx, d.PipelineID) == "" {
		return nil, errs.New(errs.Ref, "the pipeline %q that wrote the dataset %q is no longer in the project", d.PipelineID, name).
			WithHint("the dataset keeps its last snapshot; delete it, or restore the pipeline")
	}
	return m.Start(ctx, w, d.PipelineID, req, StartOptions{})
}
