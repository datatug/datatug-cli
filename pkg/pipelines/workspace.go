package pipelines

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage"
	openflange "github.com/openflange/openflange-go"
	"github.com/openflange/openflange-go/adapter"
	execadapter "github.com/openflange/openflange-go/adapter/exec"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
	"github.com/openflange/openflange-go/registry"
	"github.com/openflange/openflange-go/resolve"
)

// Project is the DataTug project a workspace serves.
type Project struct {
	// ID is the project's id; Dir its folder.
	ID  string
	Dir string
	// Store is the project's store. It must keep pipelines
	// (datatug.PipelinesStore), as the file store does.
	Store any
}

// Access is the session of a host, as far as pipeline datasets go. A dataset
// records the Access it was written under; its rows are read back only under
// the same Context, or by the Operator.
type Access struct {
	// Principal is the id of the session's principal, for people to read.
	Principal string
	// Context identifies the principal and the exact policies of the session
	// (accesspolicies.Fingerprint). Empty means the host has no session: it
	// then reads no rows unless it is the Operator.
	Context string
	// Operator is true for the local owner of the project: the person who
	// runs the host on their own machine with authority over the project
	// files. The operator reads every dataset of the project.
	Operator bool
}

// Options are what the host decides for a workspace.
type Options struct {
	// Queries runs project queries for `builtin:datatug/query`. When nil the
	// pipe is listed as unsupported, with QueriesUnavailable as the reason,
	// and a pipeline that uses it does not validate.
	Queries            QueryRunner
	QueriesUnavailable string
	// Datasets is the project's pipeline datasets. When nil the dataset pipes
	// are unsupported, with DatasetsUnavailable as the reason.
	Datasets            *pipedatasets.Store
	DatasetsUnavailable string
	// Registry is the location of the OpenFlange registry index: a path, a
	// file:// URL or an https URL. Empty means $OPENFLANGE_REGISTRY, then the
	// default registry.
	Registry string
	// Offline forbids every fetch: the registry index must then be a local
	// path, and an import can only use what is already cached.
	Offline bool
	// CacheDir holds fetched packages. Empty means a folder of the person's
	// cache directory, outside the repository.
	CacheDir string
	// AllowPipes, when not nil, is the operator's allow-list: the host takes
	// no grants from the caller of a run, and a pipe that needs a permission
	// runs only when the list allows it, with exactly the permissions its
	// manifest declares. Nil means the caller grants (the command line).
	AllowPipes *pipeallow.List
	// Access is the session the host reads and writes pipeline datasets under.
	Access Access
	// Secrets resolves `{$secret: REF}`. Nil means no secret is available: a
	// pipeline never reads the environment of the host for one.
	Secrets func(ref string) (string, bool)
	// Env resolves `{$env: NAME}` bindings. Nil means none is set.
	Env func(name string) (string, bool)

	// FetchOnlyToImport resolves references only from the project, the
	// cache and the lockfile, except within Import and Search: nothing else
	// fetches, clones or reads a remote registry index (not a validation, a
	// contract, the library, a save, a run or a test). A server sets it: it
	// fetches only when asked to import or search.
	FetchOnlyToImport bool

	// AllowLocalGit accepts a registry pipe distributed from a file://
	// repository of this machine. It is for tests and local fixtures; a host
	// never sets it from a request.
	AllowLocalGit bool
}

// Workspace is one project's OpenFlange engine and its pipelines. It reads
// the project's files when asked, so open one per request or command; a run
// keeps the plan it compiled.
type Workspace struct {
	Project Project
	Engine  *openflange.Engine

	store    datatug.PipelinesStore
	opts     Options
	resolver *resolve.Resolver
	lock     *resolve.Lockfile
	// drafts maps the folder of a draft under validation to the folder of the
	// pipeline it stands for.
	drafts map[string]string
	// noFetch is set while the workspace fetches nothing
	// (Options.FetchOnlyToImport).
	noFetch bool
}

// fetching lets the resolver fetch, as the host otherwise allows, until the
// returned function is called: an import or a search.
func (w *Workspace) fetching() (restore func()) {
	w.resolver.AllowNetwork, w.resolver.Offline, w.noFetch = !w.opts.Offline, w.opts.Offline, false
	return w.noFetching
}

// noFetching makes the resolver fetch nothing, on a host that fetches only
// to import (Options.FetchOnlyToImport).
func (w *Workspace) noFetching() {
	if w.opts.FetchOnlyToImport {
		w.resolver.AllowNetwork, w.resolver.Offline, w.noFetch = false, true, true
	}
}

// userCacheDir is a seam for tests.
var userCacheDir = os.UserCacheDir

// datasetsAvailable reports whether this build can keep pipeline datasets.
// It is a seam for tests.
var datasetsAvailable = pipedatasets.Available

// ErrNoPipelinesStore is returned for a project whose store keeps no pipelines.
var ErrNoPipelinesStore = errors.New("this project's store does not keep OpenFlange pipelines")

const (
	queryUnavailableDefault    = "this host does not open project connections"
	datasetsUnavailableDefault = "this host has no pipeline dataset store"
)

// Open builds the engine of a project: the standard library and default
// adapters of the OpenFlange SDK, the DataTug builtins, and a resolver rooted
// at the project folder that honours the project's lockfile.
func Open(project Project, o Options) (*Workspace, error) {
	store, ok := project.Store.(datatug.PipelinesStore)
	if !ok {
		return nil, ErrNoPipelinesStore
	}
	dir, err := filepath.Abs(project.Dir)
	if err != nil || project.Dir == "" {
		return nil, fmt.Errorf("project folder %q is not usable", project.Dir)
	}
	project.Dir = dir
	w := &Workspace{Project: project, Engine: openflange.New(), store: store, opts: o, drafts: map[string]string{}}
	if o.Datasets != nil && !datasetsAvailable() {
		w.opts.Datasets, w.opts.DatasetsUnavailable = nil, pipedatasets.ErrRequiresCGO.Error()
	}
	if err := registerBuiltins(w); err != nil {
		return nil, err
	}
	if o.AllowPipes != nil {
		// A process a server starts sees the base variables only (PATH,
		// HOME, LANG, TMPDIR): a variable a pipe declares has no value
		// there, because the operator configures none in this version.
		server := execadapter.New()
		server.Environ = serverEnviron
		w.Engine.Registry.Register(server)
	}
	lock, err := resolve.LoadLock(w.LockPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// The finding names the file inside the project, never the folder of the host.
		lockErr := *errs.As(err, errs.Lock)
		lockErr.File = resolve.LockFileName
		return nil, &lockErr
	}
	w.lock = lock
	cacheDir := o.CacheDir
	if cacheDir == "" {
		userCache, err := userCacheDir()
		if err != nil {
			userCache = os.TempDir()
		}
		cacheDir = filepath.Join(userCache, "datatug", "openflange-pipes")
	}
	w.resolver = &resolve.Resolver{
		Registry: w.Engine.Registry, Root: dir, CacheDir: cacheDir, AllowNetwork: !o.Offline,
		Lock: lock, AllowInsecureGit: o.AllowLocalGit,
		Index: func(ctx context.Context) (*registry.Index, error) { return w.loadIndex(ctx) },
	}
	w.Engine.Resolver = projectResolver{w: w}
	w.noFetching()
	return w, nil
}

// Access is the session the workspace reads and runs under.
func (w *Workspace) Access() Access { return w.opts.Access }

// LockPath is the project's OpenFlange lockfile, in the project root.
func (w *Workspace) LockPath() string { return filepath.Join(w.Project.Dir, resolve.LockFileName) }

// RegistryLocation is where the registry index is read from.
func (w *Workspace) RegistryLocation() string { return registry.Location(w.opts.Registry) }

func (w *Workspace) loadIndex(ctx context.Context) (*registry.Index, error) {
	location := w.RegistryLocation()
	if (w.opts.Offline || w.noFetch) && strings.Contains(location, "://") && !strings.HasPrefix(location, "file://") {
		return nil, errs.New(errs.Unsupported, "the registry index %s is not read while offline", location).
			WithHint("point --registry (or $%s) at a local copy of the index", registry.EnvVar)
	}
	return registry.Load(ctx, location)
}

// projectResolver resolves the references of a project's pipelines. Besides
// what the SDK resolver does, a reference `./pipes/<id>` that names nothing
// beside the referring file is taken from the project root, so a pipeline
// may name a project pipe the same way wherever it is stored; and a draft
// under validation resolves as the pipeline it stands for.
type projectResolver struct{ w *Workspace }

func (r projectResolver) Resolve(ctx context.Context, ref, fromDir string) (*pipeline.Resolved, error) {
	if real, isDraft := r.w.drafts[fromDir]; isDraft {
		fromDir = real
	}
	if strings.HasPrefix(ref, "./"+storage.PipesFolder+"/") && fromDir != r.w.Project.Dir {
		if _, err := os.Stat(filepath.Join(fromDir, filepath.FromSlash(ref))); err != nil {
			fromDir = r.w.Project.Dir
		}
	}
	return r.w.resolver.Resolve(ctx, ref, fromDir)
}

// pipelineDir is the folder of a pipeline.
func (w *Workspace) pipelineDir(id string) string {
	return filepath.Join(w.Project.Dir, storage.PipelinesFolder, id)
}

// pipeDir is the folder of a project pipe.
func (w *Workspace) pipeDir(id string) string {
	return filepath.Join(w.Project.Dir, storage.PipesFolder, id)
}

// ProjectPipeRef is the reference of a project pipe from a pipeline of the project.
func ProjectPipeRef(id string) string { return "../../" + storage.PipesFolder + "/" + id }

// rel is a path of the project as the contract shows it: relative, with `/`.
// A path outside the project is reduced to its base name.
func (w *Workspace) rel(p string) string {
	if p == "" {
		return ""
	}
	for draft, real := range w.drafts {
		if rest, ok := strings.CutPrefix(p, draft); ok {
			p = real + rest
		}
	}
	if r, err := filepath.Rel(w.Project.Dir, p); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	if !filepath.IsAbs(p) {
		return filepath.ToSlash(p)
	}
	return filepath.Base(p)
}

// placeOf fills the node and the port of a finding from its document path
// (`nodes.<id>.inputs.<port>...`) where the engine names only the path, so a
// designer can always mark the node.
func placeOf(node, port, path string) (string, string) {
	parts := strings.Split(path, ".")
	if len(parts) < 2 || parts[0] != "nodes" {
		return node, port
	}
	if node == "" {
		node = parts[1]
	}
	if port == "" && node == parts[1] && len(parts) >= 4 && (parts[2] == DirectionInputs || parts[2] == DirectionOutputs) {
		port = parts[3]
	}
	return node, port
}

// Problems lists the findings of an error a method of this package returned,
// in the contract's form. An error that is not a finding of the engine
// yields none.
func Problems(err error) []Problem {
	out := []Problem{}
	for _, e := range errs.Flatten(err, "") {
		if e.Code == "" {
			return []Problem{}
		}
		p := Problem{Code: string(e.Code), Severity: SeverityError, Message: e.Message, Node: e.Node, Port: e.Port,
			File: e.File, Line: e.Line, Column: e.Column, Path: e.Path, Hint: e.Hint}
		p.Node, p.Port = placeOf(p.Node, p.Port, p.Path)
		out = append(out, p)
	}
	return out
}

// problem turns an OpenFlange error into the contract's Problem.
func (w *Workspace) problem(e *errs.Error) Problem {
	p := Problem{Code: string(e.Code), Severity: SeverityError, Message: w.scrub(e.Message), Node: e.Node, Port: e.Port,
		File: w.rel(e.File), Line: e.Line, Column: e.Column, Path: e.Path, Hint: w.scrub(e.Hint)}
	if e.IsWarning() {
		p.Severity = SeverityWarning
	}
	p.Node, p.Port = placeOf(p.Node, p.Port, p.Path)
	if len(e.Details) > 0 {
		p.Details = map[string]any{}
		for k, v := range e.Details {
			if s, ok := v.(string); ok {
				v = w.scrub(s)
			}
			p.Details[k] = v
		}
	}
	return p
}

// scrub removes the absolute location of the project (and of a draft) from a
// message, so that nothing the contract carries says where the project is.
func (w *Workspace) scrub(s string) string {
	for draft, real := range w.drafts {
		s = strings.ReplaceAll(s, draft, real)
	}
	s = strings.ReplaceAll(s, w.Project.Dir+string(filepath.Separator), "")
	return strings.ReplaceAll(s, w.Project.Dir, ".")
}

func (w *Workspace) problems(err error) []Problem {
	list := errs.Flatten(err, errs.Runtime)
	out := make([]Problem, 0, len(list))
	for _, e := range list {
		out = append(out, w.problem(e))
	}
	return out
}

func portContracts(ports map[string]*manifest.Port, order []string) []PortContract {
	out := make([]PortContract, 0, len(order))
	for _, name := range order {
		port := ports[name]
		contract := PortContract{Name: name, Kind: string(port.Kind), Required: port.Required, Variadic: port.Variadic,
			Description: port.Description, MediaTypes: port.Media()}
		if port.Schema != nil {
			contract.Schema = port.Schema
		}
		out = append(out, contract)
	}
	return out
}

// contract describes a pipe for the library.
func (w *Workspace) contract(m *manifest.Manifest, ref, source string, withBody bool) PipeContract {
	c := PipeContract{
		Ref: ref, Source: source, ID: m.ID, Version: m.Version, Title: m.Title, Description: m.Description, License: m.License,
		Keywords: m.Keywords, Maturity: m.Maturity, Kind: m.PipeKind(), Cardinality: m.Cardinality, Deterministic: m.Deterministic,
		Inputs: portContracts(m.Inputs, m.InputOrder), Outputs: portContracts(m.Outputs, m.OutputOrder),
		Parameters: make([]ParameterContract, 0, len(m.ParameterOrder)), Implementation: m.Implementation.Type, Language: m.Implementation.Language,
		Supported: true,
	}
	for _, name := range m.ParameterOrder {
		p := m.Parameters[name]
		c.Parameters = append(c.Parameters, ParameterContract{Name: name, Type: p.Type, Required: p.Required, HasDefault: p.HasDefault, Default: p.Default,
			Description: p.Description, Enum: p.Enum, Minimum: p.Minimum, Maximum: p.Maximum, MinLength: p.MinLength, MaxLength: p.MaxLength, Pattern: p.Pattern})
	}
	if required := pipeline.RequiredPermissions(m); !required.IsZero() {
		c.Permissions = required
	}
	if withBody {
		c.Documentation = m.Body
	}
	c.Location, c.Unsupported = w.support(m)
	c.Supported = c.Unsupported == ""
	c.Runtime = pipeallow.RuntimeOf(m.Implementation.Type, m.Implementation.Language)
	if b := m.Batch; b != nil {
		c.Batch = &BatchContract{MaxItems: b.MaxItems, MaxWaitMs: b.MaxWaitMs, Delivery: b.Delivery}
	}
	c.NotRunnable = c.Unsupported
	if c.Supported && w.opts.AllowPipes != nil {
		c.NotRunnable, c.AllowWith = w.notAllowed(m)
		if c.NotRunnable == "" && w.derivesPermissions(m) {
			c.NotRunnable = derivedReason
		}
	}
	c.Runnable = c.NotRunnable == ""
	return c
}

// placeOfPipe is the folder and the script file of a pipe relative to the
// project root, or empty strings for a pipe that lies outside the project.
func (w *Workspace) placeOfPipe(m *manifest.Manifest) (dir, script string) {
	r, err := filepath.Rel(w.Project.Dir, m.Dir)
	if m.Dir == "" || err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", ""
	}
	dir = filepath.ToSlash(r)
	if m.Implementation.Type == manifest.ImplScript && m.Implementation.Path != "" {
		script = path.Join(dir, filepath.ToSlash(m.Implementation.Path))
	}
	return dir, script
}

// notAllowed says why the operator's allow-list keeps a pipe from running,
// and the flag that would allow it; both are empty for a pipe that needs no
// permission or is on the list. A composite is judged by the pipes inside
// it, when a pipeline that uses it is compiled.
func (w *Workspace) notAllowed(m *manifest.Manifest) (reason, flag string) {
	need := pipeline.RequiredPermissions(m)
	if need.IsZero() || m.Implementation.Type == manifest.ImplPipeline {
		return "", ""
	}
	runtime := pipeallow.RuntimeOf(m.Implementation.Type, m.Implementation.Language)
	dir, script := w.placeOfPipe(m)
	if w.opts.AllowPipes.Allows(runtime, dir, script) {
		return "", ""
	}
	needs := strings.Join(manifest.Permissions{}.Missing(need, m.Dir), ", ")
	if !slices.Contains(pipeallow.Runtimes(), runtime) {
		// A pipe that runs inside the host but declares a permission (a
		// Starlark script that asks for the network, say) is not one an
		// entry can name: it runs where the person who runs the pipeline
		// grants it, on the command line.
		return fmt.Sprintf("it runs as %s and declares %s; a pipe of this runtime runs with permissions only where the person who runs the pipeline grants them (`datatug pipeline run --grant`)", runtime, needs), ""
	}
	flag = "--" + pipeallow.FlagName + "=" + pipeallow.Suggest(runtime, dir)
	return fmt.Sprintf("it runs as %s and needs %s; the operator of this host has not allowed it", runtime, needs), flag
}

// allowedGrants is what a run of target is granted on a host with an
// allow-list: the declared permissions of the pipes the list allows, and
// nothing a caller asked for. A node whose pipe needs a permission and is
// not on the list is an error, found before anything starts.
func (w *Workspace) allowedGrants(ctx context.Context, target string, o openflange.CompileOptions) (manifest.Permissions, error) {
	o.Trusted, o.ValidateOnly, o.Grants = true, true, manifest.Permissions{}
	plan, err := w.Engine.Compile(ctx, target, o)
	if err != nil {
		// Not a valid pipeline: the compile that follows reports why.
		return manifest.Permissions{}, nil
	}
	return w.grantsOfPlan(plan)
}

// serverEnviron is the environment of a process a server starts: its base
// variables, which the exec adapter passes on, and nothing a pipe declares.
func serverEnviron() []string {
	var out []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains([]string{"PATH", "HOME", "LANG", "TMPDIR"}, name) {
			out = append(out, kv)
		}
	}
	return out
}

// grantsOfPlan judges every node of a plan, nested ones too, against the
// operator's allow-list: what its pipe declares and what follows from its
// parameters. A node is granted only what its own pipe needs, so the run-wide
// grants are what the allowed pipes declare; a pipe whose permissions follow
// from its parameters is not one an entry can name.
func (w *Workspace) grantsOfPlan(plan *pipeline.Plan) (manifest.Permissions, error) {
	var grants manifest.Permissions
	var refused errs.List
	plan.Walk(func(nodePath string, n *pipeline.Node) {
		if n.Manifest == nil {
			return
		}
		reason, flag := w.notAllowed(n.Manifest)
		if reason == "" && (w.derivesPermissions(n.Manifest) || !derivedPermissions(n).IsZero()) {
			reason = derivedReason
		}
		if reason != "" {
			problem := errs.New(errs.Permission, "node %q: the pipe %s does not run on this host: %s", nodePath, n.Pipe, w.scrub(reason)).
				WithNode(strings.Split(nodePath, "/")[0])
			if flag != "" {
				problem = problem.WithHint("the operator allows it by starting the server with `%s`, or with `server.allowPipes` in the settings file; a request cannot", flag)
			}
			refused = append(refused, problem)
			return
		}
		grants = grants.Union(pipeline.RequiredPermissions(n.Manifest).Rebase(n.Manifest.Dir))
	})
	// A server passes on no secret: the operator configures none in this
	// version (a pipe that needs one does not compile), and the test runner
	// would read them from the server's environment. A declared variable is
	// granted, and has no value there (serverEnviron).
	grants.Secrets = nil
	if len(refused) > 0 {
		return grants, refused
	}
	return grants, nil
}

// support says where a pipe runs and, when this host cannot run it, why.
func (w *Workspace) support(m *manifest.Manifest) (location, unsupported string) {
	impl := &m.Implementation
	for _, feature := range m.Requires {
		if !w.Engine.Registry.HasFeature(feature) {
			return "", fmt.Sprintf("this host does not support the feature %q", feature)
		}
	}
	if impl.Type == manifest.ImplBuiltin {
		builtin, found := w.Engine.Registry.Builtin(impl.Name)
		switch {
		case !found:
			return "", fmt.Sprintf("%s is not a builtin of this host", impl.Name)
		case builtin.Unavailable != "":
			return string(adapter.LocalGo), builtin.Unavailable
		}
		return string(adapter.LocalGo), ""
	}
	a, err := w.Engine.Registry.Lookup(impl)
	if err != nil {
		return "", errs.As(err, errs.Unsupported).Message
	}
	location = string(a.Location(impl))
	for _, capability := range a.Capabilities() {
		if capability.Type == impl.Type && capability.Language == impl.Language && !capability.Available {
			detail := capability.Detail
			if detail == "" {
				detail = "not available on this host"
			}
			return location, fmt.Sprintf("%s %s: %s", impl.Type, impl.Language, detail)
		}
	}
	return location, ""
}

// Library lists every pipe a pipeline of the project can use, with its
// contract and whether this host can run it.
func (w *Workspace) Library(ctx context.Context) (*Library, error) {
	lib := &Library{Std: []PipeContract{}, Builtin: []PipeContract{}, Project: []PipeContract{}, Adapters: []AdapterCapability{},
		Features: map[string]bool{}, References: map[string]bool{}, Registry: w.RegistryLocation()}
	if list := w.opts.AllowPipes; list != nil {
		lib.AllowPipesEnforced = true
		for _, entry := range list.Entries {
			lib.AllowPipes = append(lib.AllowPipes, AllowedPipes{Entry: entry.String(), Source: entry.Source, Scope: entry.Scope})
		}
	}
	for _, prefix := range []string{"std:", "builtin:"} {
		for _, name := range w.Engine.Registry.BuiltinNames(prefix) {
			builtin, _ := w.Engine.Registry.Builtin(name)
			if prefix == "std:" {
				lib.Std = append(lib.Std, w.contract(builtin.Manifest, name, PipeSourceStd, false))
			} else {
				lib.Builtin = append(lib.Builtin, w.contract(builtin.Manifest, name, PipeSourceBuiltin, false))
			}
		}
	}
	briefs, err := w.store.LoadPipeBriefs(ctx)
	if err != nil {
		return nil, err
	}
	for _, brief := range briefs {
		lib.Project = append(lib.Project, w.projectPipe(brief, false))
	}
	capabilities := w.Engine.Capabilities()
	for _, c := range capabilities.Adapters {
		lib.Adapters = append(lib.Adapters, AdapterCapability{Adapter: c.Adapter, Type: c.Type, Language: c.Language,
			Location: string(c.Location), Available: c.Available, Detail: c.Detail})
	}
	for name, supported := range capabilities.Features {
		lib.Features[name] = supported
	}
	for scheme, supported := range capabilities.References {
		lib.References[scheme] = supported
	}
	return lib, nil
}

// projectPipe describes one pipe of the project's pipes/ folder. A manifest
// that is not valid still gives an entry, with its problems.
func (w *Workspace) projectPipe(brief datatug.PipeBrief, withBody bool) PipeContract {
	ref := ProjectPipeRef(brief.ID)
	m, err := manifest.Load(w.pipeDir(brief.ID), manifest.LoadOptions{})
	if err != nil {
		return PipeContract{Ref: ref, Source: PipeSourceProject, ID: brief.ID, Files: brief.Files, Inputs: []PortContract{}, Outputs: []PortContract{},
			Parameters: []ParameterContract{}, Unsupported: "the manifest is not valid", Problems: w.problems(err)}
	}
	c := w.contract(m, ref, PipeSourceProject, withBody)
	c.Files = brief.Files
	c.Imported = w.imported(brief.ID, m)
	return c
}

// Pipe returns one pipe by its reference: `std:<name>`, `builtin:<name>`, the
// id of a project pipe, or a project pipe's reference.
func (w *Workspace) Pipe(ctx context.Context, ref string) (*PipeContract, error) {
	if strings.HasPrefix(ref, "std:") || strings.HasPrefix(ref, "builtin:") {
		name, _ := pipeline.SplitVersion(ref)
		builtin, found := w.Engine.Registry.Builtin(name)
		if !found {
			names := append(w.Engine.Registry.BuiltinNames("std:"), w.Engine.Registry.BuiltinNames("builtin:")...)
			return nil, errs.New(errs.Ref, "unknown pipe %q", ref).WithHint("%s", errs.DidYouMean(name, names))
		}
		source := PipeSourceBuiltin
		if strings.HasPrefix(name, "std:") {
			source = PipeSourceStd
		}
		c := w.contract(builtin.Manifest, name, source, true)
		return &c, nil
	}
	id := path.Base(strings.TrimSuffix(filepath.ToSlash(ref), "/"))
	if err := datatug.ValidatePipelineID("pipe", id); err != nil {
		return nil, errs.New(errs.Ref, "%q is not a pipe of this project", ref).WithHint("a project pipe is named by its id, such as `mask-email`")
	}
	briefs, err := w.store.LoadPipeBriefs(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, brief := range briefs {
		if brief.ID == id {
			c := w.projectPipe(brief, true)
			return &c, nil
		}
		ids = append(ids, brief.ID)
	}
	return nil, notFound("pipe", id, ids)
}

// imported is the lockfile pin of a project pipe that came from the registry.
func (w *Workspace) imported(id string, m *manifest.Manifest) *ImportedPipe {
	if w.lock == nil {
		return nil
	}
	for _, reference := range sortedKeys(w.lock.Dependencies) {
		dep := w.lock.Dependencies[reference]
		if dep.Extra[lockImportedKey] != storage.PipesFolder+"/"+id {
			continue
		}
		pin := &ImportedPipe{Reference: reference, Resolved: dep.Resolved, Version: dep.Version, Revision: dep.Revision, Integrity: dep.Integrity}
		if integrity, err := pipeIntegrity(m); err != nil || integrity != dep.Integrity {
			pin.Modified = true
		}
		return pin
	}
	return nil
}

// lockImportedKey is the lockfile extension key that says into which folder
// of the project a registry pipe was imported.
const lockImportedKey = "x-datatug-imported"

// ListPipelines lists the project's pipelines, sorted by id.
func (w *Workspace) ListPipelines(ctx context.Context) ([]PipelineSummary, error) {
	briefs, err := w.store.LoadPipelineBriefs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PipelineSummary, 0, len(briefs))
	for _, brief := range briefs {
		summary := PipelineSummary{ID: brief.ID, HasManifest: brief.HasManifest, HasLayout: brief.HasLayout, Nodes: -1}
		if doc, err := w.store.LoadPipeline(ctx, brief.ID); err == nil {
			summary.Hash = pipelineHash(doc.Pipeline, doc.Manifest)
			if doc.Layout != nil {
				_, summary.Draft = clientLayout(doc.Layout)
			}
			if f, _ := pipeline.Parse(doc.Pipeline, datatug.PipelineFileName); f != nil {
				summary.Nodes = len(f.Nodes)
			}
			if len(doc.Manifest) > 0 {
				if m, _ := manifest.Parse(doc.Manifest, manifest.ParseOptions{SkipAttribution: true}); m != nil {
					summary.Title, summary.Description = m.Title, m.Description
				}
			}
		}
		out = append(out, summary)
	}
	return out, nil
}

// notFound is the error of a pipeline, pipe or run that is not there.
func notFound(kind, id string, known []string) *errs.Error {
	sort.Strings(known)
	return errs.New(errs.Ref, "the project has no %s %q", kind, id).WithHint("%s", errs.DidYouMean(id, known))
}

// IsNotFound reports whether err says that what was asked for is not there.
func IsNotFound(err error) bool {
	return errs.CodeOf(err) == errs.Ref || errors.Is(err, fs.ErrNotExist) || errors.Is(err, pipedatasets.ErrNotFound)
}

func (w *Workspace) loadPipeline(ctx context.Context, id string) (*datatug.PipelineDocument, error) {
	if err := datatug.ValidatePipelineID("pipeline", id); err != nil {
		return nil, errs.New(errs.Ref, "%s", err.Error())
	}
	doc, err := w.store.LoadPipeline(ctx, id)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		briefs, _ := w.store.LoadPipelineBriefs(ctx)
		ids := make([]string, 0, len(briefs))
		for _, brief := range briefs {
			ids = append(ids, brief.ID)
		}
		return nil, notFound("pipeline", id, ids)
	}
	return doc, nil
}

// PipelineHash is the digest of the stored definition of a pipeline, or ""
// when the pipeline is not there.
func (w *Workspace) PipelineHash(ctx context.Context, id string) string {
	doc, err := w.loadPipeline(ctx, id)
	if err != nil {
		return ""
	}
	return pipelineHash(doc.Pipeline, doc.Manifest)
}

// GetPipeline returns a pipeline as stored, its structured form, its layout
// and the result of validating it.
func (w *Workspace) GetPipeline(ctx context.Context, id string) (*Pipeline, error) {
	doc, err := w.loadPipeline(ctx, id)
	if err != nil {
		return nil, err
	}
	p := &Pipeline{ID: id, YAML: string(doc.Pipeline), Manifest: string(doc.Manifest), Hash: pipelineHash(doc.Pipeline, doc.Manifest)}
	if f, _ := pipeline.Parse(doc.Pipeline, datatug.PipelineFileName); f != nil {
		p.Document = documentOf(f, doc.Pipeline)
	}
	if doc.Layout != nil {
		p.Layout, p.Draft = clientLayout(doc.Layout)
	}
	p.Validation = w.Validate(ctx, id, ValidateRequest{})
	return p, nil
}

// DeletePipeline removes a pipeline. Its pipeline datasets are kept: they
// are then reported as stale.
func (w *Workspace) DeletePipeline(ctx context.Context, id string) error {
	defer w.lockPipeline(id)()
	if _, err := w.loadPipeline(ctx, id); err != nil {
		return err
	}
	return w.store.DeletePipeline(ctx, id)
}

// ErrHashMismatch is returned by a conditional save whose condition does not hold.
var ErrHashMismatch = errors.New("the pipeline was changed by someone else")

// content is the pipeline file a request carries: YAML as given, or the
// canonical YAML of a document.
func content(yamlText *string, doc *PipelineDocument) ([]byte, error) {
	switch {
	case yamlText != nil && doc != nil:
		return nil, errs.New(errs.Param, "give either `yaml` or `document`, not both")
	case yamlText != nil:
		return []byte(*yamlText), nil
	case doc != nil:
		return doc.YAML(), nil
	}
	return nil, nil
}

// pipelineLocks serialises the changes to one pipeline folder within this
// process, so that a save checks its ifHash and writes with no other change
// in between.
var pipelineLocks sync.Map // folder -> *sync.Mutex

// lockPipeline holds the lock of a pipeline folder until the returned
// function is called.
func (w *Workspace) lockPipeline(id string) (unlock func()) {
	mu, _ := pipelineLocks.LoadOrStore(w.pipelineDir(id), &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// SavePipeline validates and writes a pipeline. It refuses a file that
// does not validate, unless the request keeps it as a draft: a draft is
// stored with a mark in its layout file and does not run.
func (w *Workspace) SavePipeline(ctx context.Context, id string, req SavePipelineRequest) (*Pipeline, error) {
	if err := datatug.ValidatePipelineID("pipeline", id); err != nil {
		return nil, errs.New(errs.Param, "%s", err.Error())
	}
	text, err := content(req.YAML, req.Document)
	if err != nil {
		return nil, err
	}
	if text == nil {
		return nil, errs.New(errs.Param, "a pipeline to save needs `yaml` or `document`")
	}
	defer w.lockPipeline(id)()
	stored, loadErr := w.store.LoadPipeline(ctx, id)
	if loadErr != nil && !errors.Is(loadErr, fs.ErrNotExist) {
		return nil, loadErr
	}
	if req.IfHash != nil {
		current := ""
		if stored != nil {
			current = pipelineHash(stored.Pipeline, stored.Manifest)
		}
		if current != *req.IfHash {
			return nil, ErrHashMismatch
		}
	}
	parsed, parseErr := pipeline.Parse(text, datatug.PipelineFileName)
	if parsed == nil {
		return nil, parseErr
	}
	doc := &datatug.PipelineDocument{ID: id, Pipeline: text}
	if req.Manifest != nil {
		doc.Manifest = []byte(*req.Manifest)
	}
	layout := &Layout{}
	switch {
	case req.Layout != nil:
		if err := req.Layout.Validate(); err != nil {
			return nil, err
		}
		layout = req.Layout
	case stored != nil && stored.Layout != nil:
		layout = parseLayout(stored.Layout)
	}
	layout.prune(documentOf(parsed, text))
	manifestText := req.Manifest
	if manifestText == nil && stored != nil && stored.Manifest != nil {
		existing := string(stored.Manifest)
		manifestText = &existing
	}
	yamlText := string(text)
	validation := w.Validate(ctx, id, ValidateRequest{YAML: &yamlText, Manifest: manifestText, forSave: true})
	if !validation.OK && !req.Draft {
		return nil, validationError{validation}
	}
	// The mark is the host's: a client neither sets nor clears it directly.
	delete(layout.Extensions, layoutDraftKey)
	if !validation.OK {
		if layout.Extensions == nil {
			layout.Extensions = map[string]any{}
		}
		layout.Extensions[layoutDraftKey] = true
	}
	if req.Layout != nil || (stored != nil && stored.Layout != nil) || !validation.OK {
		doc.Layout = layout.YAML()
	}
	if err := doc.Validate(); err != nil {
		return nil, errs.New(errs.Manifest, "%s", err.Error())
	}
	if err := w.store.SavePipeline(ctx, doc); err != nil {
		return nil, err
	}
	return w.GetPipeline(ctx, id)
}

// layoutDraftKey marks a pipeline stored as a draft, in its layout file: the
// pipeline file stays the canonical OpenFlange document.
const layoutDraftKey = "x-datatug-draft"

// clientLayout is a stored layout as a client sees it, and whether it marks
// the pipeline as a draft.
func clientLayout(data []byte) (*Layout, bool) {
	layout := parseLayout(data)
	draft, _ := layout.Extensions[layoutDraftKey].(bool)
	delete(layout.Extensions, layoutDraftKey)
	if len(layout.Extensions) == 0 {
		layout.Extensions = nil
	}
	return layout, draft
}

// IsDraft reports whether the stored pipeline id is marked as a draft.
func (w *Workspace) IsDraft(ctx context.Context, id string) bool {
	doc, err := w.store.LoadPipeline(ctx, id)
	if err != nil || doc.Layout == nil {
		return false
	}
	_, draft := clientLayout(doc.Layout)
	return draft
}

// Drafts lists the ids of the pipelines of the project in dir that are
// stored as drafts, sorted. It reads the layout files only, so that a
// validation of the whole project can flag them.
func Drafts(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "pipelines", "*", "pipeline.layout.yaml"))
	var ids []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if _, draft := clientLayout(data); draft {
			ids = append(ids, filepath.Base(filepath.Dir(file)))
		}
	}
	sort.Strings(ids)
	return ids
}

// validationError carries the validation that refused a strict save.
type validationError struct{ validation *Validation }

func (e validationError) Error() string {
	return fmt.Sprintf("the pipeline has %d validation error(s)", len(e.validation.Errors))
}

// ValidationOf returns the validation behind an error of a strict save.
func ValidationOf(err error) (*Validation, bool) {
	var ve validationError
	if errors.As(err, &ve) {
		return ve.validation, true
	}
	return nil, false
}

// SaveLayout writes only the layout of a pipeline that exists.
func (w *Workspace) SaveLayout(ctx context.Context, id string, layout Layout) error {
	defer w.lockPipeline(id)()
	doc, err := w.loadPipeline(ctx, id)
	if err != nil {
		return err
	}
	if err := layout.Validate(); err != nil {
		return err
	}
	if f, _ := pipeline.Parse(doc.Pipeline, datatug.PipelineFileName); f != nil {
		layout.prune(documentOf(f, doc.Pipeline))
	}
	// A layout never makes or unmakes a draft.
	delete(layout.Extensions, layoutDraftKey)
	if doc.Layout != nil {
		if _, draft := clientLayout(doc.Layout); draft {
			if layout.Extensions == nil {
				layout.Extensions = map[string]any{}
			}
			layout.Extensions[layoutDraftKey] = true
		}
	}
	return w.store.SavePipelineLayout(ctx, id, layout.YAML())
}
