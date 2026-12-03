package pipelines

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage"
	openflange "github.com/openflange/openflange-go"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
	"github.com/openflange/openflange-go/resolve"
)

func deny(string) (string, bool) { return "", false }

// grantsOf parses run-wide grants written as on the command line.
func grantsOf(grants []string) (manifest.Permissions, error) {
	var all manifest.Permissions
	for _, grant := range grants {
		parsed, err := manifest.ParseGrant(grant)
		if err != nil {
			return all, errs.New(errs.Param, "%s", err.Error())
		}
		all = all.Union(parsed)
	}
	return all, nil
}

// compiled is a pipeline compiled into a plan.
type compiled struct {
	plan *pipeline.Plan
	hash string
}

// Seams for tests.
var (
	osMkdirTemp = os.MkdirTemp
	osReadFile  = os.ReadFile
	// pipeIntegrity is the integrity of the files of a pipe.
	pipeIntegrity = resolve.Integrity
)

// compile compiles the stored pipeline id, or the draft given in its place.
// A draft is written to a private temporary folder outside the project and
// resolved as if it were stored, so nothing of the project changes.
func (w *Workspace) compile(ctx context.Context, id string, draftYAML, draftManifest *string, params map[string]any, coerce bool, grantList []string, validateOnly, trusted bool) (*compiled, error) {
	if err := datatug.ValidatePipelineID("pipeline", id); err != nil {
		return nil, errs.New(errs.Ref, "%s", err.Error())
	}
	grants, err := grantsOf(grantList)
	if err != nil {
		return nil, err
	}
	target := w.pipelineDir(id)
	var text, manifestText []byte
	if draftYAML == nil {
		stored, err := w.loadPipeline(ctx, id)
		if err != nil {
			return nil, err
		}
		text, manifestText = stored.Pipeline, stored.Manifest
		if draftManifest != nil {
			return nil, errs.New(errs.Param, "a draft `manifest` needs the draft pipeline with it")
		}
	} else {
		text = []byte(*draftYAML)
		if draftManifest != nil {
			manifestText = []byte(*draftManifest)
		} else if stored, err := w.store.LoadPipeline(ctx, id); err == nil {
			manifestText = stored.Manifest
		}
		draft, err := osMkdirTemp("", "datatug-pipeline-draft-")
		if err != nil {
			return nil, errs.New(errs.Runtime, "no temporary folder for the draft")
		}
		defer func() { _ = os.RemoveAll(draft) }()
		// The lexical and the physical name of the folder may differ.
		if physical, err := filepath.EvalSymlinks(draft); err == nil {
			draft = physical
		}
		_ = os.WriteFile(filepath.Join(draft, datatug.PipelineFileName), text, 0o600)
		if len(manifestText) > 0 {
			_ = os.WriteFile(filepath.Join(draft, datatug.PipeManifestFileName), manifestText, 0o600)
		}
		w.drafts[draft] = target
		defer delete(w.drafts, draft)
		target = draft
	}
	env, secrets := w.opts.Env, w.opts.Secrets
	if env == nil {
		env = deny
	}
	if secrets == nil {
		secrets = deny
	}
	options := openflange.CompileOptions{Params: params, CoerceParams: coerce, Grants: grants, ValidateOnly: validateOnly, Env: env, Secrets: secrets}
	// A save asks only whether the pipeline is well-formed: what may run is
	// decided when it runs.
	options.Trusted = trusted
	// Grants written in the pipeline file grant nothing in DataTug: such a
	// file does not validate, so it is neither saved as clean nor run.
	if f, _ := pipeline.Parse(text, datatug.PipelineFileName); f != nil {
		err = documentGrants(f, filepath.Join(w.pipelineDir(id), datatug.PipelineFileName)).Err()
	}
	// On a host with an allow-list a run or a validation is granted what the
	// list allows and never what its caller asks for.
	if err == nil && w.opts.AllowPipes != nil && !trusted {
		options.Grants, err = w.allowedGrants(ctx, target, options)
	}
	var plan *pipeline.Plan
	if err == nil {
		plan, err = w.Engine.Compile(ctx, target, options)
	}
	if err == nil {
		err = nestedGrants(plan).Err()
	}
	if err != nil {
		// Located while the draft is still mapped to its pipeline.
		located := errs.List{}
		for _, e := range errs.Flatten(err, errs.Runtime) {
			relocated := *e
			relocated.File, relocated.Message, relocated.Hint = w.rel(e.File), w.scrub(e.Message), w.scrub(e.Hint)
			located = append(located, &relocated)
		}
		return nil, located
	}
	if err := w.verifyImports(plan); err != nil {
		return nil, err
	}
	return &compiled{plan: plan, hash: pipelineHash(text, manifestText)}, nil
}

// verifyImports checks every imported project pipe the plan uses against the
// integrity the lockfile pins it to.
func (w *Workspace) verifyImports(plan *pipeline.Plan) error {
	if w.lock == nil {
		return nil
	}
	pinned := map[string]*resolve.Dependency{}
	for _, dep := range w.lock.Dependencies {
		if folder, ok := dep.Extra[lockImportedKey].(string); ok {
			pinned[filepath.Join(w.Project.Dir, filepath.FromSlash(folder))] = dep
		}
	}
	var problems errs.List
	checked := map[string]bool{}
	plan.Walk(func(path string, n *pipeline.Node) {
		if n.Manifest == nil || checked[n.Manifest.Dir] {
			return
		}
		checked[n.Manifest.Dir] = true
		dep, imported := pinned[n.Manifest.Dir]
		if !imported {
			return
		}
		if integrity, err := pipeIntegrity(n.Manifest); err != nil || integrity != dep.Integrity {
			id := filepath.Base(n.Manifest.Dir)
			problems = append(problems, errs.New(errs.Lock, "the imported pipe %s/%s no longer matches %s", storage.PipesFolder, id, resolve.LockFileName).
				WithNode(path).WithHint("import it again (`datatug pipe import --replace`), or restore its files"))
		}
	})
	return problems.Err()
}

// Validate reports every error and warning of the stored pipeline, or of the
// draft in the request, and its plan when there is no error. The returned
// error is nil unless the request itself is unusable.
func (w *Workspace) Validate(ctx context.Context, id string, req ValidateRequest) *Validation {
	v := &Validation{Errors: []Problem{}, Warnings: []Problem{}}
	if !req.forSave {
		defer w.offlineCheck()()
	}
	if req.YAML == nil && req.Document == nil && w.IsDraft(ctx, id) {
		v.Draft = true
		v.Warnings = append(v.Warnings, Problem{Code: CodeDraft, Severity: SeverityWarning, File: w.rel(filepath.Join(w.pipelineDir(id), datatug.PipelineFileName)),
			Message: "the pipeline is stored as a draft: it does not run", Hint: "save it again without `draft` once it validates"})
	}
	text, err := content(req.YAML, req.Document)
	var c *compiled
	if err == nil {
		var draft *string
		if text != nil {
			s := string(text)
			draft = &s
		}
		c, err = w.compile(ctx, id, draft, req.Manifest, req.Parameters, req.CoerceParameters, req.Grants, true, req.forSave)
	}
	if err != nil {
		v.add(w.problems(err))
		return v
	}
	for _, warning := range c.plan.Warnings {
		v.Warnings = append(v.Warnings, w.problem(warning))
	}
	v.OK = true
	plan, _ := json.Marshal(c.plan) // a plan holds nothing that cannot be encoded
	v.Plan = json.RawMessage(w.scrub(string(plan)))
	return v
}

// add files findings under errors or warnings by their severity.
func (v *Validation) add(problems []Problem) {
	for _, p := range problems {
		if p.Severity == SeverityWarning {
			v.Warnings = append(v.Warnings, p)
		} else {
			v.Errors = append(v.Errors, p)
		}
	}
}

// ValidatePipe validates one pipe of the project's pipes/ folder on its own:
// its manifest, its implementation and, for a composite, its graph.
func (w *Workspace) ValidatePipe(ctx context.Context, id string) (*Validation, error) {
	pipe, err := w.Pipe(ctx, id)
	if err != nil {
		return nil, err
	}
	if pipe.Source != PipeSourceProject {
		return nil, errs.New(errs.Ref, "%s is not a pipe of this project", id)
	}
	v := &Validation{Errors: []Problem{}, Warnings: []Problem{}}
	plan, err := w.Engine.Compile(ctx, w.pipeDir(pipe.ID), openflange.CompileOptions{ValidateOnly: true, AssumeTargetGrants: true, Env: deny, Secrets: deny})
	if err != nil {
		v.add(w.problems(err))
		return v, nil
	}
	for _, warning := range plan.Warnings {
		v.Warnings = append(v.Warnings, w.problem(warning))
	}
	v.OK = true
	encoded, _ := json.Marshal(plan) // a plan holds nothing that cannot be encoded
	v.Plan = json.RawMessage(w.scrub(string(encoded)))
	return v, nil
}
