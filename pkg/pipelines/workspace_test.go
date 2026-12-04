package pipelines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/openflange/openflange-go/errs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ctx = context.Background()

func TestOpenRefusesWhatItCannotServe(t *testing.T) {
	_, err := Open(Project{ID: "p", Dir: t.TempDir(), Store: struct{}{}}, Options{})
	assert.ErrorIs(t, err, ErrNoPipelinesStore)

	_, err = Open(Project{ID: "p", Store: filestore.NewProjectStore("p", t.TempDir())}, Options{})
	assert.ErrorContains(t, err, "not usable")

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "openflange.lock.yaml"), []byte("spec: nope\n"), 0o600))
	_, err = Open(Project{ID: "p", Dir: dir, Store: filestore.NewProjectStore("p", dir)}, Options{})
	assert.Error(t, err)
}

func TestOpenDefaultsTheCacheOutsideTheProject(t *testing.T) {
	dir := t.TempDir()
	w, err := Open(Project{ID: "p", Dir: dir, Store: filestore.NewProjectStore("p", dir)}, Options{})
	require.NoError(t, err)
	assert.NotContains(t, w.resolver.CacheDir, dir)
	assert.Contains(t, w.resolver.CacheDir, filepath.Join("datatug", "openflange-pipes"))

	previous := userCacheDir
	userCacheDir = func() (string, error) { return "", errors.New("no home") }
	t.Cleanup(func() { userCacheDir = previous })
	w, err = Open(Project{ID: "p", Dir: dir, Store: filestore.NewProjectStore("p", dir)}, Options{})
	require.NoError(t, err)
	assert.Contains(t, w.resolver.CacheDir, os.TempDir())
}

func TestLibraryListsEveryPipeWithItsContract(t *testing.T) {
	k := newKit(t, Options{})
	require.NoError(t, os.MkdirAll(filepath.Join(k.dir, "pipes", "broken"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(k.dir, "pipes", "broken", "OPENFLANGE.md"), []byte("---\nid: [\n---\n"), 0o600))
	lib, err := k.w.Library(ctx)
	require.NoError(t, err)
	assert.Greater(t, len(lib.Std), 10)
	require.Len(t, lib.Builtin, 3)
	require.Len(t, lib.Project, 3)
	assert.NotEmpty(t, lib.Adapters)
	assert.NotEmpty(t, lib.Registry)

	query := lib.Builtin[2]
	assert.Equal(t, BuiltinQuery, query.Ref)
	assert.Equal(t, "source", query.Kind)
	assert.True(t, query.Supported)
	assert.Equal(t, "local-go", query.Location)
	assert.Equal(t, "records", query.Outputs[0].Name)
	assert.Equal(t, "query", query.Parameters[0].Name)

	broken, lowercase, mask := lib.Project[0], lib.Project[1], lib.Project[2]
	assert.False(t, broken.Supported)
	require.NotEmpty(t, broken.Problems)
	assert.Equal(t, "pipes/broken/OPENFLANGE.md", broken.Problems[0].File)
	assert.Equal(t, "../../pipes/lowercase", lowercase.Ref)
	assert.Equal(t, "expression", lowercase.Implementation)
	assert.Equal(t, "starlark", lowercase.Language)
	assert.NotNil(t, lowercase.Inputs[0].Schema)
	assert.Contains(t, mask.Files, "mask.star")
	assert.Equal(t, "rejected", mask.Outputs[1].Name)
	assert.False(t, mask.Outputs[1].Required)
	assert.True(t, mask.Parameters[0].HasDefault)
}

func TestLibrarySaysWhyABuiltinIsUnsupported(t *testing.T) {
	k := newKit(t, Options{QueriesUnavailable: "start the server with --allow-live-connections", DatasetsUnavailable: "no store here"})
	query, err := k.w.Pipe(ctx, BuiltinQuery)
	require.NoError(t, err)
	assert.False(t, query.Supported)
	assert.Equal(t, "start the server with --allow-live-connections", query.Unsupported)
	assert.Contains(t, query.Documentation, "# DataTug query")
	dataset, err := k.w.Pipe(ctx, BuiltinDataset)
	require.NoError(t, err)
	assert.Equal(t, "no store here", dataset.Unsupported)

	validation := k.w.Validate(ctx, "x", ValidateRequest{YAML: ptr(emailPipeline)})
	require.False(t, validation.OK)
	assert.Equal(t, "E_UNSUPPORTED", validation.Errors[0].Code)
	assert.Equal(t, "customers", validation.Errors[0].Node)

	dir := t.TempDir()
	w, err := Open(Project{ID: "p", Dir: dir, Store: filestore.NewProjectStore("p", dir)}, Options{})
	require.NoError(t, err)
	query, err = w.Pipe(ctx, BuiltinQuery)
	require.NoError(t, err)
	assert.Equal(t, queryUnavailableDefault, query.Unsupported)
	source, err := w.Pipe(ctx, BuiltinDatasetSource)
	require.NoError(t, err)
	assert.Equal(t, datasetsUnavailableDefault, source.Unsupported)
	_, err = w.Dataset(ctx, "x")
	assert.ErrorContains(t, err, datasetsUnavailableDefault)
	assert.ErrorContains(t, w.DeleteDataset("x"), datasetsUnavailableDefault)
	list, err := w.Datasets(ctx)
	require.NoError(t, err)
	assert.Empty(t, list)
	lib, err := w.Library(ctx)
	require.NoError(t, err)
	assert.Empty(t, lib.Project)
}

func ptr[T any](v T) *T { return &v }

func TestPipeByReference(t *testing.T) {
	k := newKit(t, Options{})
	filter, err := k.w.Pipe(ctx, "std:filter")
	require.NoError(t, err)
	assert.Equal(t, PipeSourceStd, filter.Source)
	assert.Contains(t, filter.Documentation, "std:filter")

	_, err = k.w.Pipe(ctx, "std:fliter")
	require.Error(t, err)
	assert.True(t, IsNotFound(err))
	assert.Contains(t, errs.As(err, errs.Runtime).Hint, "std:filter")

	for _, ref := range []string{"mask-email", "../../pipes/mask-email", "./pipes/mask-email/"} {
		mask, err := k.w.Pipe(ctx, ref)
		require.NoError(t, err, ref)
		assert.Equal(t, PipeSourceProject, mask.Source)
		assert.Contains(t, mask.Documentation, "Mask")
		assert.Nil(t, mask.Imported)
	}
	_, err = k.w.Pipe(ctx, "Not A Pipe")
	assert.ErrorContains(t, err, "not a pipe of this project")
	_, err = k.w.Pipe(ctx, "mask-emial")
	assert.Contains(t, errs.As(err, errs.Runtime).Hint, "mask-email")
}

func TestSaveGetListDeletePipeline(t *testing.T) {
	k := newKit(t, Options{})
	_, err := k.w.SavePipeline(ctx, "Bad Id", SavePipelineRequest{YAML: ptr(emailPipeline)})
	assert.Equal(t, errs.Param, errs.CodeOf(err))
	_, err = k.w.SavePipeline(ctx, "emails", SavePipelineRequest{})
	assert.ErrorContains(t, err, "needs `yaml` or `document`")
	_, err = k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline), Document: &PipelineDocument{}})
	assert.ErrorContains(t, err, "not both")
	_, err = k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr("nodes: [")})
	assert.Error(t, err, "a file that cannot be read back is refused")
	_, err = k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline), IfHash: ptr("sha256-other")})
	assert.ErrorIs(t, err, ErrHashMismatch)

	manifestText := "---\nspec: openflange.org/pipe/v0.1\nid: emails\nversion: 0.1.0\ntitle: Customer e-mails\ndescription: Masks them.\nlicense: MIT\n" +
		"outputs:\n  masked: {kind: values}\n  invalid: {required: false}\n  rejected: {required: false}\n  valid: {required: false}\n" +
		"implementation: {type: pipeline, path: pipeline.yaml}\n---\nImplements the [OpenFlange](https://openflange.org/) specification.\n"
	layout := &Layout{Nodes: map[string]map[string]any{"mask": {"x": 10.0, "y": 20.5, "x-color": "red"}, "gone": {"x": 1.0, "y": 2.0}, "outputs.masked": {"x": 3.0, "y": 4.0}},
		Extensions: map[string]any{"x-datatug": map[string]any{"zoom": 1.5}}}
	saved, err := k.w.SavePipeline(ctx, "emails", SavePipelineRequest{YAML: ptr(emailPipeline), IfHash: ptr(""), Manifest: &manifestText, Layout: layout})
	require.NoError(t, err)
	require.True(t, saved.Validation.OK, "%+v", saved.Validation.Errors)
	assert.Equal(t, emailPipeline, saved.YAML)
	assert.Equal(t, manifestText, saved.Manifest)
	require.Len(t, saved.Document.Nodes, 5)
	assert.Equal(t, "customers", saved.Document.Nodes[0].ID)
	assert.Equal(t, []string{"customers.outputs.records"}, saved.Document.Nodes[1].Inputs["in"])
	assert.Equal(t, "mask.outputs.email", saved.Document.Outputs["masked"])
	require.NotNil(t, saved.Layout)
	assert.NotContains(t, saved.Layout.Nodes, "gone")
	assert.Equal(t, "red", saved.Layout.Nodes["mask"]["x-color"])
	assert.Contains(t, saved.Layout.Nodes, "outputs.masked")
	assert.Equal(t, map[string]any{"zoom": 1.5}, saved.Layout.Extensions["x-datatug"])
	assert.NotContains(t, string(saved.Validation.Plan), k.dir, "a plan does not say where the project is")
	stored, err := os.ReadFile(filepath.Join(k.dir, "pipelines", "emails", "pipeline.yaml"))
	require.NoError(t, err)
	assert.NotContains(t, string(stored), "layout")

	list, err := k.w.ListPipelines(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, PipelineSummary{ID: "emails", Title: "Customer e-mails", Description: "Masks them.", HasManifest: true, HasLayout: true, Nodes: 5, Hash: saved.Hash}, list[0])
	assert.Equal(t, saved.Hash, k.w.PipelineHash(ctx, "emails"))
	assert.Empty(t, k.w.PipelineHash(ctx, "nope"))

	// A conditional save on the stored hash; the manifest is removed, the layout kept.
	again, err := k.w.SavePipeline(ctx, "emails", SavePipelineRequest{Document: saved.Document, IfHash: &saved.Hash, Manifest: ptr("")})
	require.NoError(t, err)
	assert.Empty(t, again.Manifest)
	assert.NotNil(t, again.Layout)
	assert.NotEqual(t, saved.Hash, again.Hash)
	assert.True(t, again.Validation.OK, "%+v", again.Validation.Errors)
	assert.True(t, strings.HasPrefix(again.YAML, "spec: openflange.org/pipeline/v0.1\nnodes:\n  customers:\n"), again.YAML)

	// Work in progress is saved with its problems; a strict save refuses it.
	wip := "spec: openflange.org/pipeline/v0.1\nnodes:\n  mask:\n    pipe: ../../pipes/mask-email\n"
	saved = k.save("wip", wip)
	require.False(t, saved.Validation.OK)
	assert.Equal(t, "E_UNCONNECTED", saved.Validation.Errors[0].Code)
	assert.Equal(t, "mask", saved.Validation.Errors[0].Node)
	assert.Equal(t, "pipelines/wip/pipeline.yaml", saved.Validation.Errors[0].File)
	_, err = k.w.SavePipeline(ctx, "wip2", SavePipelineRequest{YAML: &wip})
	require.Error(t, err)
	validation, ok := ValidationOf(err)
	require.True(t, ok)
	assert.Equal(t, "pipelines/wip2/pipeline.yaml", validation.Errors[0].File)
	assert.Contains(t, err.Error(), "2 validation error(s)")
	_, ok = ValidationOf(errors.New("other"))
	assert.False(t, ok)
	// A strict save validates against the stored manifest when none is given.
	_, err = k.w.SavePipeline(ctx, "wip", SavePipelineRequest{YAML: ptr(emailPipeline)})
	require.NoError(t, err)

	_, err = k.w.SavePipeline(ctx, "wip", SavePipelineRequest{YAML: &wip, Layout: &Layout{Nodes: map[string]map[string]any{"mask": {"x": "left", "y": 1.0}}}})
	assert.ErrorContains(t, err, "numeric `x`")
	_, err = k.w.SavePipeline(ctx, "wip", SavePipelineRequest{YAML: ptr("spec: openflange.org/pipeline/v0.1\nnodes: {}\n" + strings.Repeat("# pad\n", 400_000))})
	assert.Equal(t, errs.Manifest, errs.CodeOf(err))

	broken := filepath.Join(k.dir, "pipelines", "broken")
	require.NoError(t, os.MkdirAll(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "pipeline.yaml"), []byte("nodes: ["), 0o600))
	list, err = k.w.ListPipelines(ctx)
	require.NoError(t, err)
	assert.Equal(t, -1, list[0].Nodes)
	got, err := k.w.GetPipeline(ctx, "broken")
	require.NoError(t, err)
	assert.Nil(t, got.Document)
	assert.False(t, got.Validation.OK)

	_, err = k.w.GetPipeline(ctx, "emials")
	require.Error(t, err)
	assert.True(t, IsNotFound(err))
	assert.Contains(t, errs.As(err, errs.Runtime).Hint, "emails")
	_, err = k.w.GetPipeline(ctx, "../x")
	assert.True(t, IsNotFound(err))
	assert.True(t, IsNotFound(k.w.DeletePipeline(ctx, "nope")))
	require.NoError(t, k.w.DeletePipeline(ctx, "wip"))
	_, err = k.w.GetPipeline(ctx, "wip")
	assert.True(t, IsNotFound(err))
}

func TestSaveLayoutOnly(t *testing.T) {
	k := newKit(t, Options{})
	before := k.save("emails", emailPipeline)
	require.NoError(t, k.w.SaveLayout(ctx, "emails", Layout{Nodes: map[string]map[string]any{"mask": {"x": 1.0, "y": 2.0}, "old": {"x": 1.0, "y": 2.0}}}))
	after, err := k.w.GetPipeline(ctx, "emails")
	require.NoError(t, err)
	assert.Equal(t, before.Hash, after.Hash, "a layout does not change what the pipeline is")
	assert.Equal(t, map[string]map[string]any{"mask": {"x": 1, "y": 2}}, after.Layout.Nodes)
	assert.True(t, IsNotFound(k.w.SaveLayout(ctx, "nope", Layout{})))
	assert.ErrorContains(t, k.w.SaveLayout(ctx, "emails", Layout{Extensions: map[string]any{"zoom": 1}}), "unknown key")
	assert.ErrorContains(t, k.w.SaveLayout(ctx, "emails", Layout{Nodes: map[string]map[string]any{"mask": {"x": 1.0, "y": 2.0, "color": "red"}}}), "unknown key")
}

func TestValidateDraftsAndRequests(t *testing.T) {
	k := newKit(t, Options{})
	k.save("emails", emailPipeline)
	ok := k.w.Validate(ctx, "emails", ValidateRequest{})
	require.True(t, ok.OK)
	assert.Contains(t, string(ok.Plan), `"edges"`)

	// A draft is validated as if it were stored; nothing is written.
	draft := strings.Replace(emailPipeline, "lowercase.outputs.text", "lowercase.outputs.txt", 1)
	v := k.w.Validate(ctx, "emails", ValidateRequest{YAML: &draft})
	require.False(t, v.OK)
	require.Len(t, v.Errors, 2)
	assert.Equal(t, "nodes.mask.inputs.email.from", v.Errors[0].Path)
	assert.Equal(t, "pipelines/emails/pipeline.yaml", v.Errors[0].File)
	assert.Positive(t, v.Errors[0].Line)
	assert.NotContains(t, v.Errors[0].Message, os.TempDir())
	assert.Empty(t, k.w.drafts)
	stored, _ := k.w.GetPipeline(ctx, "emails")
	assert.Equal(t, emailPipeline, stored.YAML)

	unsaved := k.w.Validate(ctx, "new-one", ValidateRequest{YAML: ptr(emailPipeline)})
	assert.True(t, unsaved.OK, "%+v", unsaved.Errors)
	doc := k.w.Validate(ctx, "new-one", ValidateRequest{Document: stored.Document, Manifest: ptr("")})
	assert.True(t, doc.OK, "%+v", doc.Errors)

	for name, req := range map[string]ValidateRequest{
		"both":            {YAML: ptr("x"), Document: &PipelineDocument{}},
		"grant":           {Grants: []string{"teleport=yes"}},
		"manifest alone":  {Manifest: ptr("x")},
		"unknown param":   {Parameters: map[string]any{"nope": 1}},
		"coerced unknown": {Parameters: map[string]any{"nope": "1"}, CoerceParameters: true},
	} {
		v := k.w.Validate(ctx, "emails", req)
		assert.False(t, v.OK, name)
		assert.NotEmpty(t, v.Errors, name)
	}
	assert.Equal(t, "E_REF", k.w.Validate(ctx, "nope", ValidateRequest{}).Errors[0].Code)
	assert.Equal(t, "E_REF", k.w.Validate(ctx, "Bad Id", ValidateRequest{}).Errors[0].Code)

	previous := osMkdirTemp
	osMkdirTemp = func(string, string) (string, error) { return "", errors.New("full") }
	t.Cleanup(func() { osMkdirTemp = previous })
	assert.Contains(t, k.w.Validate(ctx, "emails", ValidateRequest{YAML: &draft}).Errors[0].Message, "temporary folder")
}

func TestProblemsCarryNoAbsolutePath(t *testing.T) {
	k := newKit(t, Options{})
	e := errs.New(errs.WarnSchema, "see %s", filepath.Join(k.dir, "pipes", "x")).At(filepath.Join(k.dir, "pipes", "x", "OPENFLANGE.md"), 3, 4).
		WithDetail("where", k.dir).WithDetail("count", 2).WithHint("look in %s", k.dir)
	p := k.w.problem(e)
	assert.Equal(t, Problem{Code: "W_SCHEMA", Severity: SeverityWarning, Message: "see pipes/x", File: "pipes/x/OPENFLANGE.md", Line: 3, Column: 4,
		Hint: "look in .", Details: map[string]any{"where": ".", "count": 2}}, p)
	assert.Empty(t, k.w.rel(""))
	assert.Equal(t, "a/b", k.w.rel(filepath.Join("a", "b")))
	assert.Equal(t, "passwd", k.w.rel("/etc/passwd"))
}

func TestValidateProjectPipe(t *testing.T) {
	k := newKit(t, Options{})
	v, err := k.w.ValidatePipe(ctx, "mask-email")
	require.NoError(t, err)
	assert.True(t, v.OK, "%+v", v.Errors)
	assert.NotContains(t, string(v.Plan), k.dir)
	_, err = k.w.ValidatePipe(ctx, "std:filter")
	assert.ErrorContains(t, err, "not a pipe of this project")
	_, err = k.w.ValidatePipe(ctx, "nope")
	assert.True(t, IsNotFound(err))
	script := filepath.Join(k.dir, "pipes", "mask-email", "mask.star")
	require.NoError(t, os.WriteFile(script, []byte("def broken(:\n"), 0o600))
	v, err = k.w.ValidatePipe(ctx, "mask-email")
	require.NoError(t, err)
	require.False(t, v.OK)
	assert.Equal(t, "pipes/mask-email/mask.star", v.Errors[0].File)
}

// A pipeline that does not validate is stored only as a draft: marked in its
// layout file, shown as one, and cleared by the first save that validates.
func TestDraftsAreMarkedListedAndCleared(t *testing.T) {
	k := newKit(t, Options{})
	wip := "spec: openflange.org/pipeline/v0.1\nnodes:\n  mask:\n    pipe: ../../pipes/mask-email\n"
	assert.False(t, k.w.IsDraft(ctx, "wip"), "a pipeline that does not exist")
	assert.Empty(t, Drafts(k.dir))

	_, err := k.w.SavePipeline(ctx, "wip", SavePipelineRequest{YAML: &wip})
	require.Error(t, err)
	assert.NoDirExists(t, filepath.Join(k.dir, "pipelines", "wip"), "a refused save writes nothing")

	saved, err := k.w.SavePipeline(ctx, "wip", SavePipelineRequest{YAML: &wip, Draft: true,
		Layout: &Layout{Nodes: map[string]map[string]any{"mask": {"x": 1, "y": 2}}, Extensions: map[string]any{"x-zoom": 2, layoutDraftKey: false}}})
	require.NoError(t, err)
	assert.True(t, saved.Draft)
	assert.True(t, saved.Validation.Draft)
	assert.Equal(t, CodeDraft, saved.Validation.Warnings[0].Code)
	assert.Equal(t, "pipelines/wip/pipeline.yaml", saved.Validation.Warnings[0].File)
	assert.Equal(t, map[string]any{"x-zoom": 2}, saved.Layout.Extensions)
	stored, err := os.ReadFile(filepath.Join(k.dir, "pipelines", "wip", "pipeline.layout.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(stored), "x-datatug-draft: true")
	assert.True(t, k.w.IsDraft(ctx, "wip"))
	assert.Equal(t, []string{"wip"}, Drafts(k.dir))
	list, err := k.w.ListPipelines(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.True(t, list[0].Draft)
	// A draft that is validated as it would be after an edit is not the stored draft.
	assert.False(t, k.w.Validate(ctx, "wip", ValidateRequest{YAML: ptr(emailPipeline)}).Draft)

	// A draft saved without a layout of its own is marked too, and has no other layout content.
	bare, err := k.w.SavePipeline(ctx, "bare", SavePipelineRequest{YAML: &wip, Draft: true})
	require.NoError(t, err)
	assert.True(t, bare.Draft)
	assert.Nil(t, bare.Layout.Extensions)
	assert.Empty(t, bare.Layout.Nodes)
	assert.Equal(t, []string{"bare", "wip"}, Drafts(k.dir))

	// A layout neither unmakes a draft nor makes one.
	require.NoError(t, k.w.SaveLayout(ctx, "wip", Layout{Nodes: map[string]map[string]any{"mask": {"x": 5, "y": 6}}}))
	assert.True(t, k.w.IsDraft(ctx, "wip"))
	require.NoError(t, k.w.SaveLayout(ctx, "bare", Layout{Extensions: map[string]any{layoutDraftKey: false}}))
	assert.True(t, k.w.IsDraft(ctx, "bare"))

	// A save that validates clears the mark and keeps the stored layout.
	fixed, err := k.w.SavePipeline(ctx, "wip", SavePipelineRequest{YAML: ptr(emailPipeline), Draft: true})
	require.NoError(t, err)
	assert.False(t, fixed.Draft)
	assert.True(t, fixed.Validation.OK)
	assert.Empty(t, fixed.Validation.Warnings)
	assert.Contains(t, fixed.Layout.Nodes, "mask")
	assert.False(t, k.w.IsDraft(ctx, "wip"))
	require.NoError(t, k.w.SaveLayout(ctx, "wip", Layout{Extensions: map[string]any{layoutDraftKey: true}}))
	assert.False(t, k.w.IsDraft(ctx, "wip"))
	assert.Equal(t, []string{"bare"}, Drafts(k.dir))

	// A layout file that cannot be read is no mark.
	require.NoError(t, os.Remove(filepath.Join(k.dir, "pipelines", "bare", "pipeline.layout.yaml")))
	require.NoError(t, os.Mkdir(filepath.Join(k.dir, "pipelines", "bare", "pipeline.layout.yaml"), 0o755))
	assert.Empty(t, Drafts(k.dir))
}
