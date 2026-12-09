package pipelines

import (
	"context"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage"
	openflange "github.com/openflange/openflange-go"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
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
	defer w.fetching()()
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
	defer w.fetching()()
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
	if entry := w.allowedByPath(id); entry != "" {
		return nil, errs.New(errs.Permission, "the operator allows %s/%s by its path (`%s`): an import does not put other files there", storage.PipesFolder, id, entry).
			WithHint("import it under another id (`as`); to replace the pipe, the operator removes the entry first")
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

// allowedByPath is the entry of the operator's allow-list that names the
// folder of the project pipe id, or a file in it; "" when none does. Such an
// entry trusts whatever is at that path.
func (w *Workspace) allowedByPath(id string) string {
	if w.opts.AllowPipes == nil {
		return ""
	}
	folder := storage.PipesFolder + "/" + id
	for _, entry := range w.opts.AllowPipes.Entries {
		if entry.Path == folder || strings.HasPrefix(entry.Path, folder+"/") {
			return entry.String()
		}
	}
	return ""
}

// TestPipes runs the portable tests of one project pipe, or of all of them
// when id is "". A test case is granted what the person who runs the tests
// grants (grants, as `--grant` takes them) on the command line, or what the
// operator's allow-list allows on a server, which takes no grants: never what
// its test file writes. On a server a case gets no environment variable and
// no secret, and it does not read or write project data.
func (w *Workspace) TestPipes(ctx context.Context, id string, grants []string, onResult func(TestCase)) (*TestResult, error) {
	if w.opts.AllowPipes != nil && len(grants) > 0 {
		return nil, errs.New(errs.Permission, "this host takes no grants: its operator allows pipes")
	}
	granted, err := grantsOf(grants)
	if err != nil {
		return nil, err
	}
	if cwd, err := osGetwd(); err == nil {
		granted = granted.Rebase(cwd)
	}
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
	files, err := pipetestDiscover(target)
	if err != nil {
		return nil, err
	}
	testCase := func(r pipetest.Result) TestCase {
		c := TestCase{File: w.rel(r.File), Name: r.Name, Line: r.Line, Passed: r.Passed, DurationMs: r.DurationMs, Status: r.Status, Error: r.Error}
		for _, failure := range r.Failures {
			c.Failures = append(c.Failures, TestFailure{Port: failure.Port, Message: w.scrub(failure.Message), Diff: failure.Diff})
		}
		return c
	}
	// A test keeps at most MaxTestItems items of each output in memory.
	options := pipetest.Options{Registry: w.Engine.Registry, Resolver: w.Engine.Resolver, EvalExpr: openflange.EvalExpr, MaxItems: MaxTestItems}
	out := &TestResult{Results: []TestCase{}}
	var loadErrs errs.List
	for _, path := range files {
		f, err := pipetest.Load(path)
		if err != nil {
			loadErrs = append(loadErrs, errs.Flatten(err, errs.Manifest)...)
			continue
		}
		out.Files++
		for _, c := range f.Tests {
			var r pipetest.Result
			if judged := w.grantTestCase(ctx, f, c, granted); judged != nil {
				r = *judged
			} else {
				r = pipetest.RunFile(ctx, &pipetest.File{Path: f.Path, Pipe: f.Pipe, Tests: []*pipetest.Case{c}}, options)[0]
			}
			result := testCase(r)
			if result.Passed {
				out.Passed++
			} else {
				out.Failed++
			}
			out.Results = append(out.Results, result)
			if onResult != nil {
				onResult(result)
			}
		}
	}
	if err := loadErrs.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// MaxTestItems is the number of items a pipe test keeps of each output.
const MaxTestItems = 10_000

// Seams for tests.
var (
	osGetwd          = os.Getwd
	pipetestDiscover = pipetest.Discover
)

// testTarget is the pipe a test file tests: a local reference is relative
// to the folder of the file.
func testTarget(f *pipetest.File) string {
	if pipeline.IsLocalRef(f.Pipe) && !filepath.IsAbs(f.Pipe) {
		return filepath.Join(filepath.Dir(f.Path), filepath.FromSlash(f.Pipe))
	}
	return f.Pipe
}

// grantTestCase replaces the grants of a test case with what this host
// grants and judges the case before it runs: it returns the result of a case
// that does not run, or nil. It fails closed. A case runs only when its
// documents write no grants (judged from the files, before anything
// compiles) and a compile with the inputs of the real run succeeds; a case
// that does not compile is judged from that compile, and nothing of it runs.
// The test runner compiles once more, with the environment of the host (it
// takes no other): the grants decide what that compile may read, and on a
// server they grant no `environment` and no secret, so it reads none.
func (w *Workspace) grantTestCase(ctx context.Context, f *pipetest.File, c *pipetest.Case, granted manifest.Permissions) *pipetest.Result {
	c.Grants = granted
	target := testTarget(f)
	dir := filepath.Dir(f.Path)
	server := w.opts.AllowPipes != nil
	if server && filepath.IsAbs(target) && !w.inProject(target) {
		return notRun(f, c, "the pipe under test lies outside the project; a test on this host tests a pipe of the project")
	}
	if found := targetGrants(target); len(found) > 0 {
		return notRun(f, c, w.scrub(found[0].Message)+"; "+grantsHint)
	}
	o := openflange.CompileOptions{Params: c.Parameters, BaseDir: dir, Batch: c.Batch, Env: os.LookupEnv, Secrets: os.LookupEnv}
	for name, in := range c.Inputs {
		if in.Disconnected {
			o.DisconnectedInputs = append(o.DisconnectedInputs, name)
		}
	}
	for name, out := range c.Expect.Outputs {
		if out.Disabled {
			o.DisabledOutputs = append(o.DisabledOutputs, name)
		}
	}
	if server {
		// What the operator allows, judged on the plan of every node.
		o.Env, o.Secrets = deny, deny
		judged := o
		judged.Trusted, judged.ValidateOnly = true, true
		plan, err := w.Engine.Compile(ctx, target, judged)
		if err != nil {
			return w.compileFailure(f, c, err)
		}
		if refusal := serverTestRefusal(plan); refusal != "" {
			return notRun(f, c, refusal)
		}
		if granted, err = w.grantsOfPlan(plan); err != nil {
			return notRun(f, c, w.scrub(errs.Flatten(err, errs.Permission)[0].Message))
		}
		c.Grants = granted
	}
	o.Grants = c.Grants.Rebase(dir)
	plan, err := w.Engine.Compile(ctx, target, o)
	if err != nil {
		return w.compileFailure(f, c, err)
	}
	if found := nestedGrants(plan); len(found) > 0 {
		return notRun(f, c, w.scrub(found[0].Message)+"; "+grantsHint)
	}
	return nil
}

// serverTestRefusal says why a test does not run on a server: it uses a pipe
// that reads or writes project data.
func serverTestRefusal(plan *pipeline.Plan) string {
	refusal := ""
	plan.Walk(func(_ string, n *pipeline.Node) {
		if refusal == "" && n.Manifest != nil && strings.HasPrefix(n.Pipe, "builtin:datatug/") {
			refusal = fmt.Sprintf("the test uses %s; a pipe test on this host does not read or write project data", n.Pipe)
		}
	})
	return refusal
}

// notRun is the result of a case that does not run, and why.
func notRun(f *pipetest.File, c *pipetest.Case, reason string) *pipetest.Result {
	return &pipetest.Result{File: f.Path, Name: c.Name, Line: c.Line, Status: "not run", Failures: []pipetest.Failure{{Message: reason}}}
}

// compileFailure judges a case whose target does not compile, as the test
// runner judges it (a failed status, the expected error), without running it.
func (w *Workspace) compileFailure(f *pipetest.File, c *pipetest.Case, err error) *pipetest.Result {
	r := &pipetest.Result{File: f.Path, Name: c.Name, Line: c.Line, Status: "failed", Error: string(errs.CodeOf(err))}
	found := errs.Flatten(err, errs.Runtime)
	lines := make([]string, 0, len(found))
	for _, e := range found {
		lines = append(lines, "  "+string(e.Code)+": "+w.scrub(e.Message))
	}
	diff := strings.Join(lines, "\n")
	switch {
	case c.Expect.Status != "failed": // Load sets it: completed by default
		r.Failures = append(r.Failures, pipetest.Failure{Message: fmt.Sprintf("expected status %s, got failed", c.Expect.Status), Diff: diff})
	case c.Expect.ErrorCode != "" && !slices.ContainsFunc(found, func(e *errs.Error) bool {
		return string(e.Code) == c.Expect.ErrorCode && (c.Expect.ErrorNode == "" || e.Node == c.Expect.ErrorNode) &&
			(c.Expect.ErrorPort == "" || e.Port == c.Expect.ErrorPort)
	}):
		r.Failures = append(r.Failures, pipetest.Failure{Message: fmt.Sprintf("expected error code %s, got %s", c.Expect.ErrorCode, r.Error), Diff: diff})
	}
	r.Passed = len(r.Failures) == 0
	return r
}

// inProject reports whether a path lies inside the project folder, symbolic
// links resolved.
func (w *Workspace) inProject(path string) bool {
	root := w.Project.Dir
	for _, p := range []*string{&root, &path} {
		if physical, err := filepath.EvalSymlinks(*p); err == nil {
			*p = physical
		}
	}
	r, _ := filepath.Rel(root, path) // both are absolute
	return r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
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
		// What its rows are like is what a session that may not read them
		// does not learn: their number, columns and sources, and its writer.
		d.Rows, d.Bytes, d.FileBytes, d.Wrapped = 0, 0, 0, false
		d.Columns, d.Sources, d.WrittenBy = []pipedatasets.Column{}, []pipedatasets.Source{}, nil
	}
	d.Readable = d.Unreadable == ""
	return d
}

// datasetOwnersHint says who may use a dataset another session wrote.
const datasetOwnersHint = "only the session that wrote it (the same principal and policies), or the owner of the project, reads it, writes it again or deletes it"

// mayWrite refuses to replace or delete a dataset whose rows this session
// may not read: another session's snapshot is not this session's to destroy.
func (w *Workspace) mayWrite(p pipedatasets.Provenance, action string) error {
	if w.mayReadRows(p) != nil {
		return errs.New(errs.Permission, "the pipeline dataset %q was written under another session; this session does not %s it", p.Name, action).
			WithHint("%s", datasetOwnersHint)
	}
	return nil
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
			WithHint("the owner of the project refreshes or deletes it")
	case access.Context == "" || access.Context != p.WrittenBy.Context:
		return errs.New(errs.Permission, "the pipeline dataset %q was written under another principal or other policies; this session does not read its rows", p.Name).
			WithHint("%s", datasetOwnersHint)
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
	if !d.Readable {
		return nil, errs.New(errs.Permission, "%s", d.Unreadable).WithHint("%s", datasetOwnersHint)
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

// DeleteDataset removes a pipeline dataset: one this session wrote, or any
// for the owner of the project.
func (w *Workspace) DeleteDataset(name string) error {
	store, err := w.datasets()
	if err != nil {
		return err
	}
	p, err := store.Get(name)
	if err != nil {
		return w.datasetNotFound(err, name)
	}
	if err := w.mayWrite(p, "delete"); err != nil {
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
	if !d.Readable {
		return nil, errs.New(errs.Permission, "the pipeline dataset %q was written under another session; this session does not refresh it", name).
			WithHint("%s", datasetOwnersHint)
	}
	if w.PipelineHash(ctx, d.PipelineID) == "" {
		return nil, errs.New(errs.Ref, "the pipeline %q that wrote the dataset %q is no longer in the project", d.PipelineID, name).
			WithHint("the dataset keeps its last snapshot; delete it, or restore the pipeline")
	}
	return m.Start(ctx, w, d.PipelineID, req, StartOptions{})
}
