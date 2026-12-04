package pipelines

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
	"github.com/openflange/openflange-go/stream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errStore = errors.New("the disk is gone")

// faultyStore is the store of a project that fails the calls named in fail.
type faultyStore struct {
	datatug.PipelinesStore
	fail map[string]bool
}

func (s *faultyStore) LoadPipelineBriefs(ctx context.Context) ([]datatug.PipelineBrief, error) {
	if s.fail["LoadPipelineBriefs"] {
		return nil, errStore
	}
	return s.PipelinesStore.LoadPipelineBriefs(ctx)
}

func (s *faultyStore) LoadPipeline(ctx context.Context, id string) (*datatug.PipelineDocument, error) {
	if s.fail["LoadPipeline"] {
		return nil, errStore
	}
	return s.PipelinesStore.LoadPipeline(ctx, id)
}

func (s *faultyStore) SavePipeline(ctx context.Context, doc *datatug.PipelineDocument) error {
	if s.fail["SavePipeline"] {
		return errStore
	}
	return s.PipelinesStore.SavePipeline(ctx, doc)
}

func (s *faultyStore) LoadPipeBriefs(ctx context.Context) ([]datatug.PipeBrief, error) {
	if s.fail["LoadPipeBriefs"] {
		return nil, errStore
	}
	return s.PipelinesStore.LoadPipeBriefs(ctx)
}

func (s *faultyStore) SavePipe(ctx context.Context, doc *datatug.PipeDocument) error {
	if s.fail["SavePipe"] {
		return errStore
	}
	err := s.PipelinesStore.SavePipe(ctx, doc)
	if s.fail["LoadPipeBriefs after SavePipe"] {
		s.fail["LoadPipeBriefs"] = true
	}
	return err
}

// A store that fails is reported as it failed, by every operation that reads or writes it.
func TestStoreFailuresAreReported(t *testing.T) {
	k := newKit(t, Options{})
	k.save("emails", emailPipeline)
	store := &faultyStore{PipelinesStore: k.w.store, fail: map[string]bool{}}
	k.w.store = store

	store.fail = map[string]bool{"LoadPipeBriefs": true}
	_, err := k.w.Library(ctx)
	assert.ErrorIs(t, err, errStore)
	_, err = k.w.Pipe(ctx, "lowercase")
	assert.ErrorIs(t, err, errStore)

	store.fail = map[string]bool{"LoadPipelineBriefs": true}
	_, err = k.w.ListPipelines(ctx)
	assert.ErrorIs(t, err, errStore)

	store.fail = map[string]bool{"LoadPipeline": true}
	_, err = k.w.GetPipeline(ctx, "emails")
	assert.ErrorIs(t, err, errStore)
	_, err = k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline)})
	assert.ErrorIs(t, err, errStore)
	assert.False(t, k.w.IsDraft(ctx, "emails"))

	store.fail = map[string]bool{"SavePipeline": true}
	_, err = k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline)})
	assert.ErrorIs(t, err, errStore)
}

func TestSaveRefusesWhatTheStoreWouldNotKeep(t *testing.T) {
	k := newKit(t, Options{})
	// A layout inside the pipeline file is refused, also for a draft.
	withLayout := emailPipeline + "layout: {nodes: {}}\n"
	_, err := k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: &withLayout, Draft: true})
	require.Error(t, err)
	assert.Equal(t, errs.Manifest, errs.CodeOf(err))
	assert.Contains(t, err.Error(), "pipeline.layout.yaml")

	// A save without a manifest validates against the stored one.
	manifestText := "---\nspec: openflange.org/pipe/v0.1\nid: emails\nversion: 0.1.0\ndescription: Masks.\nlicense: MIT\n" +
		"outputs:\n  masked: {kind: values}\n  invalid: {kind: records}\n  rejected: {kind: records}\n  valid: {kind: records}\n" +
		"implementation: {type: pipeline, path: pipeline.yaml}\n---\nImplements the [OpenFlange](https://openflange.org/) specification.\n"
	first, err := k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline), Manifest: &manifestText, Draft: true})
	require.NoError(t, err)
	second, err := k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline), Draft: true})
	require.NoError(t, err)
	assert.Equal(t, first.Validation.OK, second.Validation.OK)
	assert.Equal(t, manifestText, second.Manifest)
}

// shoutManifest is a pipe whose output differs from what `lowercase` reads in
// media type (an alias) and in schema (not provably compatible), and that
// declares batch mode.
const shoutManifest = `---
spec: openflange.org/pipe/v0.1
id: shout
version: 0.1.0
title: Shout
description: Upper-cases every string of a stream.
license: Apache-2.0
scope: record
cardinality: one-to-one
batch:
  maxItems: 64
  maxWaitMs: 250
inputs:
  text:
    description: Strings.
outputs:
  text:
    description: The same strings in upper case.
    mediaTypes: [application/jsonl]
    schema:
      format: json-schema
      definition: {type: string, minLength: 1}
implementation:
  type: script
  language: starlark
  path: shout.star
---
# Shout

Implements the [OpenFlange](https://openflange.org/) specification.
`

func TestWarningsConversionsAndBatchAreReported(t *testing.T) {
	k := newKit(t, Options{})
	shout := filepath.Join(k.dir, "pipes", "shout")
	require.NoError(t, os.MkdirAll(shout, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(shout, "OPENFLANGE.md"), []byte(shoutManifest), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(shout, "shout.star"), []byte("def process_batch(items, params):\n    for item in items:\n        emit(\"text\", item.upper())\n"), 0o644))

	// The batch mode of the manifest is part of the contract, read-only.
	batch, err := k.w.Pipe(ctx, "shout")
	require.NoError(t, err)
	require.Empty(t, batch.Problems)
	assert.Equal(t, &BatchContract{MaxItems: 64, MaxWaitMs: 250}, batch.Batch)
	plain, err := k.w.Pipe(ctx, "lowercase")
	require.NoError(t, err)
	assert.Nil(t, plain.Batch)
	encoded, err := json.Marshal(batch)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"batch":{"maxItems":64,"maxWaitMs":250}`)

	// shout -> lowercase needs a media-type conversion and draws a schema warning.
	k.save("loud", "spec: openflange.org/pipeline/v0.1\nnodes:\n  shout:\n    pipe: ./pipes/shout\n    inputs: {text: {from: inputs.text}}\n"+
		"  lower:\n    pipe: ./pipes/lowercase\n    inputs: {text: {from: shout.outputs.text}}\noutputs:\n  text: {from: lower.outputs.text}\n")
	validation := k.w.Validate(ctx, "loud", ValidateRequest{})
	require.True(t, validation.OK, "%+v", validation.Errors)
	require.NotEmpty(t, validation.Warnings, "a schema that is not provably compatible is a warning")
	_, status := k.run("loud", RunRequest{Inputs: map[string][]json.RawMessage{"text": rawItems(`"Ab"`, `"cD"`)}})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	assert.NotEmpty(t, status.Conversions, "the run reports the conversion it made")
	assert.EqualValues(t, 2, status.Outputs["text"].Records)
	validated, err := k.w.ValidatePipe(ctx, "shout")
	require.NoError(t, err)
	assert.True(t, validated.OK, "%+v", validated.Errors)

	// A composite pipe with the same graph is valid, with the same warning.
	loud := filepath.Join(k.dir, "pipes", "loud")
	require.NoError(t, os.MkdirAll(loud, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(loud, "OPENFLANGE.md"), []byte("---\nspec: openflange.org/pipe/v0.1\nid: loud\nversion: 0.1.0\n"+
		"description: Shouts, then lower-cases.\nlicense: MIT\ninputs:\n  text: {}\noutputs:\n  text: {}\n"+
		"implementation: {type: pipeline, path: pipeline.yaml}\n---\nImplements the [OpenFlange](https://openflange.org/) specification.\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(loud, "pipeline.yaml"), []byte("spec: openflange.org/pipeline/v0.1\nnodes:\n  shout:\n    pipe: ../shout\n"+
		"    inputs: {text: {from: inputs.text}}\n  lower:\n    pipe: ../lowercase\n    inputs: {text: {from: shout.outputs.text}}\n"+
		"outputs:\n  text: {from: lower.outputs.text}\n"), 0o644))
	composite, err := k.w.ValidatePipe(ctx, "loud")
	require.NoError(t, err)
	assert.True(t, composite.OK, "%+v", composite.Errors)
	assert.NotEmpty(t, composite.Warnings, "%+v", composite)
}

func TestValidationFilesFindingsBySeverity(t *testing.T) {
	v := &Validation{}
	v.add([]Problem{{Code: "E_REF", Severity: SeverityError}, {Code: "W_SCHEMA", Severity: SeverityWarning}, {Code: "E_PARAM", Severity: SeverityError}})
	assert.Equal(t, []Problem{{Code: "E_REF", Severity: SeverityError}, {Code: "E_PARAM", Severity: SeverityError}}, v.Errors)
	assert.Equal(t, []Problem{{Code: "W_SCHEMA", Severity: SeverityWarning}}, v.Warnings)
}

// unavailableAdapter runs implementations of the type `fake`, which this
// machine cannot run.
type unavailableAdapter struct{ detail string }

func (unavailableAdapter) Name() string                                { return "fake" }
func (unavailableAdapter) Supports(impl *manifest.Implementation) bool { return impl.Type == "fake" }
func (unavailableAdapter) Location(*manifest.Implementation) adapter.Location {
	return adapter.Subprocess
}
func (a unavailableAdapter) Capabilities() []adapter.Capability {
	return []adapter.Capability{{Adapter: "fake", Type: "fake", Language: "other", Available: true},
		{Adapter: "fake", Type: "fake", Language: "cobol", Location: adapter.Subprocess, Detail: a.detail}}
}
func (unavailableAdapter) Check(context.Context, *adapter.Node) error            { return nil }
func (unavailableAdapter) Run(context.Context, *adapter.Node, *adapter.IO) error { return nil }

func TestSupportSaysWhyAPipeDoesNotRunHere(t *testing.T) {
	k := newKit(t, Options{})
	support := func(m manifest.Manifest) string {
		_, why := k.w.support(&m)
		return why
	}
	assert.Equal(t, `this host does not support the feature "gpu"`, support(manifest.Manifest{Requires: []string{"gpu"}}))
	assert.Equal(t, "builtin:nope is not a builtin of this host",
		support(manifest.Manifest{Implementation: manifest.Implementation{Type: manifest.ImplBuiltin, Name: "builtin:nope"}}))
	fake := manifest.Manifest{Implementation: manifest.Implementation{Type: "fake", Language: "cobol"}}
	assert.NotEmpty(t, support(fake), "no adapter runs it")

	k.w.Engine.Registry.Register(unavailableAdapter{})
	assert.Equal(t, "fake cobol: not available on this host", support(fake))
	other := newKit(t, Options{})
	other.w.Engine.Registry.Register(unavailableAdapter{detail: "cobc is not installed"})
	location, why := other.w.support(&fake)
	assert.Equal(t, "fake cobol: cobc is not installed", why)
	assert.Equal(t, string(adapter.Subprocess), location)
	_, why = other.w.support(&manifest.Manifest{Implementation: manifest.Implementation{Type: "fake", Language: "other"}})
	assert.Empty(t, why)

	// The library reports which reference schemes the host resolves.
	other.w.Engine.Registry.SetReference("npm", false)
	library, err := other.w.Library(ctx)
	require.NoError(t, err)
	supported, listed := library.References["npm"]
	assert.True(t, listed)
	assert.False(t, supported)
}

func TestGrantsOfAPlanSkipNodesWithoutAManifest(t *testing.T) {
	k := newKit(t, Options{AllowPipes: &pipeallow.List{}})
	script := &manifest.Manifest{Dir: filepath.Join(k.dir, "pipes", "score"), Implementation: manifest.Implementation{Type: manifest.ImplScript, Language: "python", Path: "score.py"}}
	plan := &pipeline.Plan{Nodes: []*pipeline.Node{
		{ID: "bare", Pipe: "std:map"},
		{ID: "score", Pipe: "./pipes/score", Manifest: script},
	}}
	_, err := k.w.grantsOfPlan(plan)
	require.Error(t, err)
	refused := errs.Flatten(err, errs.Runtime)
	require.Len(t, refused, 1)
	assert.Equal(t, "score", refused[0].Node)
	assert.Contains(t, refused[0].Hint, "--allow-pipes=python:pipes/score")

	// A pipe of the host that declares a permission is refused without a flag to offer.
	asking := &manifest.Manifest{Implementation: manifest.Implementation{Type: manifest.ImplScript, Language: "starlark", Path: "x.star"},
		Permissions: manifest.Permissions{Subprocess: true}}
	_, err = k.w.grantsOfPlan(&pipeline.Plan{Nodes: []*pipeline.Node{{ID: "star", Pipe: "./pipes/star", Manifest: asking}}})
	refused = errs.Flatten(err, errs.Runtime)
	require.Len(t, refused, 1)
	assert.Equal(t, "star", refused[0].Node)
	assert.Empty(t, refused[0].Hint)

	k.w.opts.AllowPipes = &pipeallow.List{Entries: []pipeallow.Entry{{Runtime: "python", Path: "pipes/score/score.py"}}}
	grants, err := k.w.grantsOfPlan(plan)
	require.NoError(t, err)
	assert.True(t, grants.Subprocess)
	assert.Empty(t, grants.Network, "nothing the manifest does not declare")
}

func TestDatasetsOfABuildWithoutThem(t *testing.T) {
	previous := datasetsAvailable
	datasetsAvailable = func() bool { return false }
	t.Cleanup(func() { datasetsAvailable = previous })
	k := newKit(t, Options{})
	if k.w.opts.Datasets != nil {
		t.Fatal("a build that cannot keep datasets keeps no dataset store")
	}
	library, err := k.w.Library(ctx)
	require.NoError(t, err)
	for _, builtin := range library.Builtin {
		if strings.Contains(builtin.Ref, "dataset") {
			assert.False(t, builtin.Supported, builtin.Ref)
		}
	}
}

// A row that cannot be written as JSON fails the query node, not the host.
func TestQueryNodeFailsOnARowItCannotEncode(t *testing.T) {
	rows := []map[string]any{{"id": int64(1), "email": make(chan int), "name": "x"}}
	k := newKit(t, Options{Queries: fakeQueries(rows, QueryResult{}, nil)})
	k.save("emails", emailPipeline)
	_, status := k.run("emails", RunRequest{})
	require.Equal(t, StateFailed, status.State)
	assert.Equal(t, "customers", status.Error.Node)
}

// The values of the secrets a node gets are kept out of everything a run reports.
func TestSecretsOfANodeAreRedacted(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("the fixture pipe is a shell script")
	}
	secret := `to"p-secret`
	k := newKit(t, Options{Secrets: func(ref string) (string, bool) {
		return map[string]string{"TEAM_TOKEN": secret, "EMPTY": ""}[ref], ref == "TEAM_TOKEN" || ref == "EMPTY"
	}})
	require.NoError(t, os.MkdirAll(filepath.Join(k.dir, "pipes", "tok"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(k.dir, "pipes", "tok", "OPENFLANGE.md"), []byte("---\nspec: openflange.org/pipe/v0.1\nid: tok\nversion: 0.1.0\n"+
		"description: Prints its secret.\nlicense: MIT\ninputs:\n  in: {}\noutputs:\n  out: {}\n"+
		"implementation: {type: executable, command: [\"sh\", \"-c\", \"cat; echo \\\"$API_TOKEN\\\" >&2; exit 3\"]}\npermissions: {subprocess: true, secrets: [API_TOKEN, OTHER]}\n"+
		"---\nImplements the [OpenFlange](https://openflange.org/) specification.\n"), 0o644))
	k.save("tok", "spec: openflange.org/pipeline/v0.1\nnodes:\n  t:\n    pipe: ./pipes/tok\n    inputs: {in: {from: inputs.x}}\n"+
		"    secrets: {API_TOKEN: {$secret: TEAM_TOKEN}, OTHER: {$secret: EMPTY}}\noutputs:\n  out: {from: t.outputs.out}\n")
	run, err := k.m.Start(ctx, k.w, "tok", RunRequest{Grants: []string{"subprocess", "secret=API_TOKEN", "secret=OTHER"},
		Inputs: map[string][]json.RawMessage{"x": {json.RawMessage(`"a"`)}}}, StartOptions{})
	require.NoError(t, err)
	<-run.Done()
	assert.ElementsMatch(t, []string{secret, `to\"p-secret`}, func() []string {
		var values []string
		for _, value := range run.secrets {
			values = append(values, string(value))
		}
		return values
	}(), "the value and its JSON form; an empty value is no secret")
	status, _ := json.Marshal(run.Status())
	logs, _ := json.Marshal(run.Logs("", 0))
	assert.NotContains(t, string(status)+string(logs), "p-secret")
}

// failingWriter and failingReader are the ends of a stream that fails.
type failingWriter struct{}

func (failingWriter) Write(context.Context, stream.Batch) error { return errStore }

type failingReader struct{}

func (failingReader) Read(context.Context) (stream.Batch, error) { return stream.Batch{}, errStore }

// A query node stops on the first batch it cannot deliver, full or last.
func TestQueryNodeStopsOnAStreamThatFails(t *testing.T) {
	rows := make([]map[string]any, stream.MaxBatchItems)
	for i := range rows {
		rows[i] = map[string]any{"id": int64(i), "email": "a@b.c", "name": "n"}
	}
	k := newKit(t, Options{Queries: fakeQueries(rows, QueryResult{}, nil)})
	out := adapter.NewIO("customers", nil, map[string]stream.Writer{"records": failingWriter{}})
	node := &adapter.Node{ID: "customers", Params: adapter.Params{"query": "customers", "limit": len(rows) + 1}}
	assert.ErrorIs(t, k.w.runQuery(ctx, node, out), errStore, "a full batch that cannot be written")
	k.w.opts.Queries = fakeQueries(rows[:1], QueryResult{}, nil)
	assert.ErrorIs(t, k.w.runQuery(ctx, node, out), errStore, "the last batch that cannot be written")
}

// An import that fails at any step says why, and a later step never runs.
func TestImportFailuresAreReported(t *testing.T) {
	k := newKit(t, Options{Registry: registryFixture(t), AllowLocalGit: true})
	importAs := func(as string) error {
		_, err := k.w.Import(ctx, ImportRequest{Reference: "acme/lowercase", As: as})
		return err
	}
	readFile, integrity := osReadFile, pipeIntegrity
	t.Cleanup(func() { osReadFile, pipeIntegrity = readFile, integrity })

	osReadFile = func(string) ([]byte, error) { return nil, errStore }
	err := importAs("unreadable")
	assert.Equal(t, errs.Runtime, errs.CodeOf(err))
	assert.Contains(t, err.Error(), "is not readable")
	osReadFile = func(string) ([]byte, error) { return make([]byte, 3<<20), nil }
	assert.Equal(t, errs.Manifest, errs.CodeOf(importAs("oversized")), "a file over the bound of the store")
	osReadFile = readFile
	assert.NoDirExists(t, filepath.Join(k.dir, "pipes", "oversized"))

	store := &faultyStore{PipelinesStore: k.w.store, fail: map[string]bool{"SavePipe": true}}
	k.w.store = store
	assert.ErrorIs(t, importAs("unsaved"), errStore)
	store.fail = map[string]bool{}
	pipeIntegrity = func(*manifest.Manifest) (string, error) { return "", errStore }
	assert.ErrorIs(t, importAs("unhashed"), errStore)
	pipeIntegrity = integrity
	store.fail = map[string]bool{"LoadPipeBriefs after SavePipe": true}
	assert.ErrorIs(t, importAs("unlisted"), errStore)
}

// The pin of an imported pipe is found by its folder: other project pipes
// have none and are not checked against the lockfile.
func TestOnlyImportedPipesArePinned(t *testing.T) {
	k := newKit(t, Options{Registry: registryFixture(t), AllowLocalGit: true})
	_, err := k.w.Import(ctx, ImportRequest{Reference: "acme/lowercase", As: "lower2"})
	require.NoError(t, err)
	own, err := k.w.Pipe(ctx, "lowercase")
	require.NoError(t, err)
	assert.Nil(t, own.Imported, "a pipe of the project is not an import")
	saved := k.save("both", "spec: openflange.org/pipeline/v0.1\nnodes:\n  a:\n    pipe: ./pipes/lowercase\n    inputs: {text: {from: inputs.text}}\n"+
		"  b:\n    pipe: ./pipes/lower2\n    inputs: {text: {from: a.outputs.text}}\noutputs:\n  text: {from: b.outputs.text}\n")
	assert.True(t, saved.Validation.OK, "%+v", saved.Validation.Errors)
}

// A dataset whose sidecar lists no sources or columns is answered with empty lists, never null.
func TestDatasetListsAreNeverNull(t *testing.T) {
	k := newKit(t, Options{})
	d := k.w.dataset(ctx, pipedatasets.Provenance{Name: "bare"})
	encoded, err := json.Marshal(d)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"sources":[]`)
	assert.Contains(t, string(encoded), `"columns":[]`)
}
