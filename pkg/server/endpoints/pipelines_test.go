package endpoints

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/julienschmidt/httprouter"
	"github.com/openflange/openflange-go/errs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const serverEmailPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers/all-customers, limit: 5}
  emails:
    pipe: std:map
    inputs: {in: {from: customers.outputs.records}}
    parameters: {expr: 'item["Email"]'}
  lowercase:
    pipe: ./pipes/lowercase
    inputs: {text: {from: emails.outputs.out}}
  mask:
    pipe: ./pipes/mask-email
    inputs: {email: {from: lowercase.outputs.text}}
outputs:
  masked: {from: mask.outputs.email}
  rejected: {from: mask.outputs.rejected}
`

// pipelinesAPI is a served project with the routes of pipelines registered.
type pipelinesAPI struct {
	t       *testing.T
	router  *httprouter.Router
	dir     string
	project string
	scope   apicontract.Scope
	agent   bool
}

func newPipelinesAPI(t *testing.T, caps Capabilities) *pipelinesAPI {
	t.Helper()
	dir, project := writeRunQueryTestProject(t)
	mustWriteFile(t, filepath.Join(dir, "queries", "customers", "all-customers.query.json"),
		`{"createdAt":"2026-01-01T00:00:00Z","id":"all-customers","title":"All customers","type":"TugQL"}`)
	mustWriteFile(t, filepath.Join(dir, "queries", "customers", "all-customers.query.tugql.yaml"), "from:\n  name: Customer\n")
	require.NoError(t, os.CopyFS(filepath.Join(dir, "pipes"), os.DirFS(filepath.Join("..", "..", "pipelines", "testdata", "email", "pipes"))))
	scope := configureSemanticSession(t, dir, project, "alice", []string{"admin"})
	restore(t, &pipelineRuns, pipelines.NewManager())
	restore(t, &pipelineAllowPipes, pipeallow.Config{})
	base := t.TempDir()
	restore(t, &pipelineDatasetsStoreFor, func(projectID, dir string) (*pipedatasets.Store, error) {
		return pipedatasets.Open(base, pipedatasets.ProjectKey(projectID, dir))
	})
	router := httprouter.New()
	registerRoutes("", router, nil, false, caps)
	return &pipelinesAPI{t: t, router: router, dir: dir, project: project, scope: scope}
}

// restore sets *target for the length of the test.
func restore[T any](t *testing.T, target *T, value T) {
	t.Helper()
	original := *target
	*target = value
	t.Cleanup(func() { *target = original })
}

// call sends one request; body is marshalled unless it is a string.
func (a *pipelinesAPI) call(method, path string, body any, headers ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	var reader *bytes.Reader
	switch v := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	case string:
		reader = bytes.NewReader([]byte(v))
	default:
		encoded, err := json.Marshal(v)
		require.NoError(a.t, err)
		reader = bytes.NewReader(encoded)
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	r := httptest.NewRequest(method, "/datatug"+path+separator+"project="+url.QueryEscape(a.project), reader)
	r.Host = "127.0.0.1:8989"
	if a.agent {
		r.Header.Set(agentHeader, "test-agent")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

// into decodes a response of the expected status.
func into[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	var value T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &value), w.Body.String())
	return value
}

// refused asserts an error envelope and returns it.
func refused(t *testing.T, w *httptest.ResponseRecorder, status int, code string) errorResponseEnvelope {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	var envelope struct {
		Error   apicontract.ErrorBody `json:"error"`
		Details json.RawMessage       `json:"details"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
	assert.Equal(t, code, string(envelope.Error.Code), w.Body.String())
	assert.NotEmpty(t, envelope.Error.RequestID)
	return errorResponseEnvelope{Error: envelope.Error, Details: envelope.Details}
}

func (a *pipelinesAPI) runBody(extra map[string]any) map[string]any {
	body := map[string]any{"environment": a.scope.Environment, "securityContextId": a.scope.SecurityContextID}
	for key, value := range extra {
		body[key] = value
	}
	return body
}

// finish polls a run with since/wait until it ends.
func (a *pipelinesAPI) finish(status pipelines.RunStatus) pipelines.RunStatus {
	a.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !status.Terminal() {
		require.True(a.t, time.Now().Before(deadline), "the run did not end")
		w := a.call(http.MethodGet, "/pipelines/"+status.PipelineID+"/runs/"+status.RunID+"?wait=5&since="+itoa(status.Revision), nil)
		status = into[pipelines.RunStatus](a.t, w, http.StatusOK)
	}
	return status
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestPipelinesAPI_DesignValidateRunAndPreview(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})

	// The library: std, builtin and project pipes with their contracts.
	library := into[pipelines.Library](t, api.call(http.MethodGet, "/pipes", nil), http.StatusOK)
	require.Len(t, library.Project, 2)
	assert.Equal(t, "../../pipes/lowercase", library.Project[0].Ref)
	assert.NotEmpty(t, library.Std)
	assert.NotEmpty(t, library.Adapters)
	assert.NotEmpty(t, library.Features)
	for _, adapter := range library.Adapters {
		assert.False(t, filepath.IsAbs(adapter.Detail), "no path of the host: %s", adapter.Detail)
	}
	query := into[pipelines.PipeContract](t, api.call(http.MethodGet, "/pipes/contract?ref="+url.QueryEscape("builtin:datatug/query"), nil), http.StatusOK)
	assert.True(t, query.Supported)
	assert.Equal(t, "records", query.Outputs[0].Name)
	refused(t, api.call(http.MethodGet, "/pipes/contract", nil), http.StatusBadRequest, "MISSING_PARAMETER")
	notFound := refused(t, api.call(http.MethodGet, "/pipes/contract?ref=std:fliter", nil), http.StatusNotFound, "NOT_FOUND")
	assert.Contains(t, string(notFound.Details.(json.RawMessage)), "did you mean")

	// A draft is validated before it is saved: every problem has its place.
	draft := strings.Replace(serverEmailPipeline, "lowercase.outputs.text", "lowercase.outputs.txt", 1)
	validation := into[pipelines.Validation](t, api.call(http.MethodPost, "/pipelines/customer-emails/validate", map[string]any{"yaml": draft}), http.StatusOK)
	require.False(t, validation.OK)
	assert.Equal(t, "E_REF", validation.Errors[0].Code)
	assert.Equal(t, "mask", validation.Errors[0].Node)
	assert.Equal(t, "email", validation.Errors[0].Port)
	assert.Equal(t, "pipelines/customer-emails/pipeline.yaml", validation.Errors[0].File)
	assert.Equal(t, "nodes.mask.inputs.email.from", validation.Errors[0].Path)
	assert.Contains(t, validation.Errors[0].Hint, "lowercase.outputs.text")
	refused(t, api.call(http.MethodGet, "/pipelines/customer-emails", nil), http.StatusNotFound, "NOT_FOUND")

	// Saved with its layout; the answer carries the document model and the plan.
	saved := into[pipelines.Pipeline](t, api.call(http.MethodPut, "/pipelines/customer-emails", map[string]any{
		"yaml": serverEmailPipeline, "layout": map[string]any{"nodes": map[string]any{"customers": map[string]any{"x": 40, "y": 80}, "gone": map[string]any{"x": 1, "y": 2}}}}), http.StatusOK)
	require.True(t, saved.Validation.OK, "%+v", saved.Validation.Errors)
	assert.Len(t, saved.Document.Nodes, 4)
	assert.Equal(t, []string{"customers.outputs.records"}, saved.Document.Nodes[1].Inputs["in"])
	assert.Contains(t, saved.Layout.Nodes, "customers")
	assert.NotContains(t, saved.Layout.Nodes, "gone")
	assert.FileExists(t, filepath.Join(api.dir, "pipelines", "customer-emails", "pipeline.yaml"))
	assert.FileExists(t, filepath.Join(api.dir, "pipelines", "customer-emails", "pipeline.layout.yaml"))

	got := api.call(http.MethodGet, "/pipelines/customer-emails", nil)
	assert.Equal(t, `"`+saved.Hash+`"`, got.Header().Get("ETag"))
	assert.Equal(t, saved.Hash, into[pipelines.Pipeline](t, got, http.StatusOK).Hash)
	list := into[pipelinesListResponse](t, api.call(http.MethodGet, "/pipelines", nil), http.StatusOK)
	require.Len(t, list.Pipelines, 1)
	assert.Equal(t, 4, list.Pipelines[0].Nodes)

	// A lost update is a 409, by ifHash or by If-Match.
	stale := "0000"
	refused(t, api.call(http.MethodPut, "/pipelines/customer-emails", map[string]any{"yaml": serverEmailPipeline, "ifHash": stale}), http.StatusConflict, "REVISION_CONFLICT")
	refused(t, api.call(http.MethodPut, "/pipelines/customer-emails", map[string]any{"yaml": serverEmailPipeline}, "If-Match", `"0000"`), http.StatusConflict, "REVISION_CONFLICT")
	into[pipelines.Pipeline](t, api.call(http.MethodPut, "/pipelines/customer-emails", map[string]any{"document": saved.Document, "ifHash": saved.Hash}), http.StatusOK)
	into[pipelineChangeResponse](t, api.call(http.MethodPut, "/pipelines/customer-emails/layout", map[string]any{"nodes": map[string]any{"mask": map[string]any{"x": 5, "y": 6}}}), http.StatusOK)
	refused(t, api.call(http.MethodPut, "/pipelines/customer-emails/layout", map[string]any{"nodes": map[string]any{"mask": map[string]any{"x": "left"}}}), http.StatusBadRequest, "INVALID_REQUEST")

	// A pipeline that does not validate is refused with its findings ...
	strict := refused(t, api.call(http.MethodPut, "/pipelines/broken", map[string]any{"yaml": draft}), http.StatusBadRequest, "INVALID_REQUEST")
	var findings struct {
		Validation pipelines.Validation `json:"validation"`
	}
	require.NoError(t, json.Unmarshal(strict.Details.(json.RawMessage), &findings))
	require.NotEmpty(t, findings.Validation.Errors)
	assert.Equal(t, "E_REF", findings.Validation.Errors[0].Code)
	assert.Equal(t, "mask", findings.Validation.Errors[0].Node)
	assert.NoDirExists(t, filepath.Join(api.dir, "pipelines", "broken"))
	refused(t, api.call(http.MethodPut, "/pipelines/broken", map[string]any{"yaml": draft, "strict": false}), http.StatusBadRequest, "INVALID_REQUEST")
	// ... unless it is kept as a draft: stored, marked, and not run.
	kept := into[pipelines.Pipeline](t, api.call(http.MethodPut, "/pipelines/broken", map[string]any{"yaml": draft, "draft": true,
		"layout": map[string]any{"nodes": map[string]any{"mask": map[string]any{"x": 1, "y": 2}}, "extensions": map[string]any{"x-zoom": 2, "x-datatug-draft": false}}}), http.StatusOK)
	assert.True(t, kept.Draft)
	assert.False(t, kept.Validation.OK)
	assert.True(t, kept.Validation.Draft)
	assert.Equal(t, "W_DRAFT", kept.Validation.Warnings[0].Code)
	assert.Equal(t, map[string]any{"x-zoom": float64(2)}, kept.Layout.Extensions, "the mark is not part of the layout a client reads or writes")
	list = into[pipelinesListResponse](t, api.call(http.MethodGet, "/pipelines", nil), http.StatusOK)
	require.Len(t, list.Pipelines, 2)
	assert.Equal(t, "broken", list.Pipelines[0].ID)
	assert.True(t, list.Pipelines[0].Draft)
	assert.False(t, list.Pipelines[1].Draft)
	notRun := refused(t, api.call(http.MethodPost, "/pipelines/broken/runs", api.runBody(nil)), http.StatusBadRequest, "INVALID_REQUEST")
	assert.Contains(t, string(notRun.Details.(json.RawMessage)), "pipelines/broken is a draft: it does not run")
	assert.Empty(t, into[pipelineRunsResponse](t, api.call(http.MethodGet, "/pipelines/broken/runs", nil), http.StatusOK).Runs)
	// A layout save neither makes nor unmakes a draft.
	into[pipelineChangeResponse](t, api.call(http.MethodPut, "/pipelines/broken/layout", map[string]any{"nodes": map[string]any{"mask": map[string]any{"x": 9, "y": 9}}}), http.StatusOK)
	assert.True(t, into[pipelines.Pipeline](t, api.call(http.MethodGet, "/pipelines/broken", nil), http.StatusOK).Draft)
	into[pipelineChangeResponse](t, api.call(http.MethodPut, "/pipelines/customer-emails/layout", map[string]any{"extensions": map[string]any{"x-datatug-draft": true}}), http.StatusOK)
	assert.False(t, into[pipelines.Pipeline](t, api.call(http.MethodGet, "/pipelines/customer-emails", nil), http.StatusOK).Draft)
	// `draft: true` on a pipeline that validates stores it as a clean pipeline; a clean save clears the mark and keeps the layout.
	fixed := into[pipelines.Pipeline](t, api.call(http.MethodPut, "/pipelines/broken", map[string]any{"yaml": serverEmailPipeline, "draft": true}), http.StatusOK)
	assert.False(t, fixed.Draft)
	assert.True(t, fixed.Validation.OK)
	assert.Empty(t, fixed.Validation.Warnings)
	assert.Contains(t, fixed.Layout.Nodes, "mask")
	into[pipelineChangeResponse](t, api.call(http.MethodDelete, "/pipelines/broken", nil), http.StatusOK)

	// Run: 202 with the status, then polled until it ends.
	started := api.call(http.MethodPost, "/pipelines/customer-emails/runs", api.runBody(map[string]any{"previewLimit": 3}))
	status := into[pipelines.RunStatus](t, started, http.StatusAccepted)
	assert.Equal(t, "/datatug/pipelines/customer-emails/runs/"+status.RunID, started.Header().Get("Location"))
	assert.NotEmpty(t, started.Header().Get("ETag"))
	status = api.finish(status)
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	assert.EqualValues(t, 5, status.Outputs["masked"].Records)
	require.Len(t, status.Nodes, 4)
	assert.EqualValues(t, 5, status.Nodes[0].RecordsOut)
	runPath := "/pipelines/customer-emails/runs/" + status.RunID

	// Unchanged since the revision the client has: 304.
	etag := api.call(http.MethodGet, runPath, nil).Header().Get("ETag")
	assert.Equal(t, http.StatusNotModified, api.call(http.MethodGet, runPath, nil, "If-None-Match", etag).Code)
	assert.Equal(t, http.StatusOK, api.call(http.MethodGet, runPath+"?wait=1&since=999999", nil).Code, "an ended run never waits")

	// Previews: an edge inside the graph, with inferred columns, bounded.
	preview := into[pipelines.Preview](t, api.call(http.MethodGet, runPath+"/preview?node=customers&port=records", nil), http.StatusOK)
	assert.Len(t, preview.Items, 3)
	assert.True(t, preview.Truncated)
	assert.EqualValues(t, 5, preview.Records)
	assert.True(t, preview.Complete)
	names := []string{}
	for _, column := range preview.Columns {
		names = append(names, column.Name)
	}
	assert.Contains(t, names, "Email")
	masked := into[pipelines.Preview](t, api.call(http.MethodGet, runPath+"/preview?node=mask&direction=inputs&port=email", nil), http.StatusOK)
	assert.Equal(t, "lowercase.outputs.text", masked.From)
	assert.Equal(t, strings.ToLower(string(masked.Items[0])), string(masked.Items[0]))
	output := into[pipelines.Preview](t, api.call(http.MethodGet, runPath+"/preview?port=masked", nil), http.StatusOK)
	assert.Regexp(t, `^".\*+.@`, string(output.Items[0]))
	refused(t, api.call(http.MethodGet, runPath+"/preview?node=nope&port=x", nil), http.StatusNotFound, "NOT_FOUND")

	logs := into[pipelines.Logs](t, api.call(http.MethodGet, runPath+"/logs", nil), http.StatusOK)
	assert.Equal(t, status.RunID, logs.RunID)
	assert.NotNil(t, logs.Entries)
	refused(t, api.call(http.MethodGet, runPath+"/logs?since=x", nil), http.StatusBadRequest, "INVALID_REQUEST")
	// Diagnostics can carry values of rows: an agent reads them no more than a preview.
	api.agent = true
	refused(t, api.call(http.MethodGet, runPath+"/logs", nil), http.StatusForbidden, "FIELD_PROTECTION_RAW_REFUSED")
	api.agent = false
	runs := into[pipelineRunsResponse](t, api.call(http.MethodGet, "/pipelines/customer-emails/runs", nil), http.StatusOK)
	require.Len(t, runs.Runs, 1)
	assert.Equal(t, status.RunID, runs.Runs[0].RunID)

	// A run of another pipeline or project is not this one's.
	refused(t, api.call(http.MethodGet, "/pipelines/other/runs/"+status.RunID, nil), http.StatusNotFound, "NOT_FOUND")
	refused(t, api.call(http.MethodGet, "/pipelines/customer-emails/runs/run-nope", nil), http.StatusNotFound, "NOT_FOUND")
	refused(t, api.call(http.MethodGet, runPath+"?since=-1", nil), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodGet, runPath+"?wait=x", nil), http.StatusBadRequest, "INVALID_REQUEST")

	// An agent starts and follows runs, and reads no rows.
	api.agent = true
	refused(t, api.call(http.MethodGet, runPath+"/preview?port=masked", nil), http.StatusForbidden, "FIELD_PROTECTION_RAW_REFUSED")
	assert.Equal(t, http.StatusOK, api.call(http.MethodGet, runPath, nil).Code)
	api.agent = false

	into[pipelineChangeResponse](t, api.call(http.MethodDelete, "/pipelines/customer-emails", nil), http.StatusOK)
	refused(t, api.call(http.MethodDelete, "/pipelines/customer-emails", nil), http.StatusNotFound, "NOT_FOUND")
	assert.NoDirExists(t, filepath.Join(api.dir, "pipelines", "customer-emails"))
}

const serverEchoPipeline = "spec: openflange.org/pipeline/v0.1\nnodes:\n  lower:\n    pipe: ./pipes/lowercase\n    inputs: {text: {from: inputs.text}}\noutputs:\n  text: {from: lower.outputs.text}\n"

func (a *pipelinesAPI) save(id, yaml string) {
	a.t.Helper()
	into[pipelines.Pipeline](a.t, a.call(http.MethodPut, "/pipelines/"+id, map[string]any{"yaml": yaml}), http.StatusOK)
}

func (a *pipelinesAPI) run(id string, extra map[string]any) pipelines.RunStatus {
	a.t.Helper()
	return a.finish(into[pipelines.RunStatus](a.t, a.call(http.MethodPost, "/pipelines/"+id+"/runs", a.runBody(extra)), http.StatusAccepted))
}

func TestPipelinesAPI_CapabilitiesAndRefusals(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	writable := api.router
	api.router = httprouter.New()
	registerRoutes("", api.router, nil, false, Capabilities{})
	for _, change := range [][2]string{{http.MethodPut, "/pipelines/x"}, {http.MethodPut, "/pipelines/x/layout"}, {http.MethodDelete, "/pipelines/x"}, {http.MethodPost, "/pipes/import"}} {
		refused(t, api.call(change[0], change[1], map[string]any{}), http.StatusForbidden, "ACCESS_DENIED")
	}
	assert.Equal(t, http.StatusOK, api.call(http.MethodGet, "/pipelines", nil).Code, "reading needs no write capability")

	// A write-only registration has the changes and none of the reads.
	api.router = httprouter.New()
	registerRoutes("", api.router, nil, true, Capabilities{AllowWrites: true})
	for _, read := range []string{"/pipes", "/pipelines", "/pipeline-datasets"} {
		assert.Equal(t, http.StatusNotFound, api.call(http.MethodGet, read, nil).Code, read)
	}
	assert.Equal(t, http.StatusOK, api.call(http.MethodPut, "/pipelines/echo", `{"yaml":"nodes: {}","draft":true}`).Code)

	// Every route names its project; a project that is not served is not found.
	api.router = writable
	served := api.project
	api.project = ""
	refused(t, api.call(http.MethodGet, "/pipelines", nil), http.StatusBadRequest, "MISSING_PARAMETER")
	api.project = "not-served"
	for _, route := range [][2]string{{http.MethodGet, "/pipes"}, {http.MethodGet, "/pipes/contract?ref=std:map"}, {http.MethodGet, "/pipes/search"}, {http.MethodPost, "/pipes/validate"},
		{http.MethodPost, "/pipes/test"}, {http.MethodPost, "/pipes/import"}, {http.MethodGet, "/pipelines"}, {http.MethodGet, "/pipelines/x"}, {http.MethodPut, "/pipelines/x"},
		{http.MethodPut, "/pipelines/x/layout"}, {http.MethodDelete, "/pipelines/x"}, {http.MethodPost, "/pipelines/x/validate"}, {http.MethodGet, "/pipelines/x/runs"},
		{http.MethodGet, "/pipelines/x/runs/r"}, {http.MethodDelete, "/pipelines/x/runs/r"}, {http.MethodGet, "/pipelines/x/runs/r/preview"}, {http.MethodGet, "/pipelines/x/runs/r/logs"},
		{http.MethodGet, "/pipeline-datasets"}, {http.MethodGet, "/pipeline-datasets/d"}, {http.MethodGet, "/pipeline-datasets/d/rows"}, {http.MethodDelete, "/pipeline-datasets/d"}} {
		w := api.call(route[0], route[1], "{}")
		assert.Contains(t, []int{http.StatusNotFound, http.StatusBadRequest}, w.Code, "%v: %s", route, w.Body.String())
		assert.Contains(t, w.Body.String(), `"error"`, route)
	}
	api.project = served

	// Bodies: malformed, unknown and repeated keys, wrong types.
	for _, body := range []string{`{`, `{"yaml": 1}`, `{"nope": true}`, `{"yaml": "a", "yaml": "b"}`} {
		refused(t, api.call(http.MethodPut, "/pipelines/echo", body), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, api.call(http.MethodPost, "/pipelines/echo/validate", body), http.StatusBadRequest, "INVALID_REQUEST")
	}
	refused(t, api.call(http.MethodPut, "/pipelines/echo/layout", `{"nodes": 3}`), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodPost, "/pipes/import", `[`), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodPost, "/pipelines/echo/runs", `{"previewLimit": "many"}`), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodPut, "/pipelines/echo", strings.Repeat(" ", maxPipelinesBody+1)), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodPut, "/pipelines/echo", map[string]any{}), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodPut, "/pipelines/Bad%20Id", map[string]any{"yaml": serverEchoPipeline}), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodPut, "/pipelines/nope/layout", map[string]any{}), http.StatusNotFound, "NOT_FOUND")

	// A run needs the scope of the session, as exec/run_query does.
	api.save("echo", serverEchoPipeline)
	refused(t, api.call(http.MethodPost, "/pipelines/echo/runs", map[string]any{"securityContextId": api.scope.SecurityContextID}), http.StatusBadRequest, "MISSING_PARAMETER")
	refused(t, api.call(http.MethodPost, "/pipelines/echo/runs", map[string]any{"environment": "local"}), http.StatusBadRequest, "MISSING_PARAMETER")
	refused(t, api.call(http.MethodPost, "/pipelines/echo/runs", map[string]any{"environment": "local", "securityContextId": "stale"}), http.StatusConflict, "STALE_CONTEXT")
	refused(t, api.call(http.MethodPost, "/pipelines/nope/runs", api.runBody(nil)), http.StatusNotFound, "NOT_FOUND")
	invalid := refused(t, api.call(http.MethodPost, "/pipelines/echo/runs", api.runBody(map[string]any{"parameters": map[string]any{"nope": 1}})), http.StatusBadRequest, "INVALID_REQUEST")
	assert.Contains(t, string(invalid.Details.(json.RawMessage)), "E_PARAM")
	refused(t, api.call(http.MethodPost, "/pipelines/echo/runs", api.runBody(map[string]any{"inputs": map[string]any{"text": []any{}}, "grants": []string{"subprocess"}})), http.StatusForbidden, "ACCESS_DENIED")
	noGrants := refused(t, api.call(http.MethodPost, "/pipelines/echo/validate", map[string]any{"grants": []string{"subprocess"}}), http.StatusForbidden, "ACCESS_DENIED")
	assert.Contains(t, noGrants.Error.Message, "--allow-pipes")

	// Inputs travel in the body; numbers keep their digits.
	status := api.run("echo", map[string]any{"inputs": map[string]any{"text": []any{"ABC", "Def"}}})
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	preview := into[pipelines.Preview](t, api.call(http.MethodGet, "/pipelines/echo/runs/"+status.RunID+"/preview?port=text", nil), http.StatusOK)
	assert.Equal(t, []json.RawMessage{json.RawMessage(`"abc"`), json.RawMessage(`"def"`)}, preview.Items)
	input := into[pipelines.Preview](t, api.call(http.MethodGet, "/pipelines/echo/runs/"+status.RunID+"/preview?direction=inputs&port=text", nil), http.StatusOK)
	assert.Len(t, input.Items, 2)

	// A node that fails: the run fails, names the node, and keeps what was produced.
	status = api.run("echo", map[string]any{"inputs": map[string]any{"text": []any{"ok", 42}}})
	require.Equal(t, pipelines.StateFailed, status.State)
	require.NotNil(t, status.Error)
	assert.Equal(t, "lower", status.Error.Node)
	assert.Equal(t, pipelines.StateFailed, status.Nodes[0].State)
	require.NotNil(t, status.Nodes[0].Error)
}

func TestPipelinesAPI_QueryNodesRunThroughThePolicyPath(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	node := func(parameters string) string {
		return "spec: openflange.org/pipeline/v0.1\nnodes:\n  q:\n    pipe: builtin:datatug/query\n    parameters: " + parameters + "\noutputs:\n  rows: {from: q.outputs.records}\n"
	}
	rows := func(status pipelines.RunStatus) []json.RawMessage {
		return into[pipelines.Preview](t, api.call(http.MethodGet, "/pipelines/"+status.PipelineID+"/runs/"+status.RunID+"/preview?port=rows", nil), http.StatusOK).Items
	}

	// A saved query with a variable, bound from a parameter of the run.
	api.save("invoices", "spec: openflange.org/pipeline/v0.1\nparameters:\n  vars: {type: object, default: {CustomerId: 2}}\nnodes:\n  q:\n    pipe: builtin:datatug/query\n"+
		"    parameters: {query: customers/customer-invoices, variables: {$param: vars}}\noutputs:\n  rows: {from: q.outputs.records}\n")
	status := api.run("invoices", map[string]any{"parameters": map[string]any{"vars": map[string]any{"CustomerId": 5}}})
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	items := rows(status)
	require.Len(t, items, 1)
	assert.Contains(t, string(items[0]), `"CustomerId":5`)

	// Inline TugQL against a named source.
	api.save("genres", node(`{tugql: "from: {name: Genre}\n", database: chinook, limit: 2}`))
	status = api.run("genres", nil)
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	assert.Len(t, rows(status), 2)

	// Inline SQL is not run by the server.
	api.save("sql", node(`{sql: "select 1", database: chinook}`))
	status = api.run("sql", nil)
	require.Equal(t, pipelines.StateFailed, status.State)
	assert.Equal(t, "E_UNSUPPORTED", status.Error.Code)
	assert.Equal(t, "q", status.Error.Node)

	// Refusals of the read path keep their meaning; an unclassified failure says nothing.
	api.save("missing", node(`{query: nope}`))
	status = api.run("missing", nil)
	require.Equal(t, pipelines.StateFailed, status.State)
	assert.Contains(t, []string{"E_REF", "E_PARAM"}, status.Error.Code, status.Error.Message)
	api.save("lists", node(`{query: customers/customer-invoices, variables: {CustomerId: [1, 2], Flag: true, Name: "x", Ratio: 1.5, Nothing: null}}`))
	status = api.run("lists", nil)
	require.Equal(t, pipelines.StateFailed, status.State, "undeclared variables are refused by the query path")
	api.save("nested", node(`{query: customers/customer-invoices, variables: {CustomerId: {a: 1}}}`))
	status = api.run("nested", nil)
	assert.Equal(t, "E_PARAM", status.Error.Code)
	api.save("nested-list", node(`{query: customers/customer-invoices, variables: {CustomerId: [[1]]}}`))
	status = api.run("nested-list", nil)
	assert.Equal(t, "E_PARAM", status.Error.Code)

	api.save("all", node(`{query: customers/all-customers}`))
	for cause, code := range map[error]string{
		contractErrAccessDenied("policy semantic-test denies the read"): "E_PERMISSION",
		newInvalidRequest("limit", "out of range"):                      "E_PARAM",
		newSourceUnavailable("the source did not answer"):               "E_RUNTIME",
		secureread.ErrAccessDenied:                                      "E_PERMISSION",
		errors.New("dial tcp 10.0.0.1: secret detail"):                  "E_RUNTIME",
	} {
		restore(t, &pipelineRunQuery, func(context.Context, apicontract.ExecutionRequest, runQueryOptions) (apicontract.Result, error) {
			return apicontract.Result{}, cause
		})
		status = api.run("all", nil)
		require.Equal(t, pipelines.StateFailed, status.State)
		assert.Equal(t, code, status.Error.Code, cause)
		assert.NotContains(t, status.Error.Message, "secret detail")
	}

	// Limitations of the policy are logged on the node; values keep their types.
	restore(t, &pipelineRunQuery, func(_ context.Context, req apicontract.ExecutionRequest, o runQueryOptions) (apicontract.Result, error) {
		assert.Equal(t, 7, o.rowLimit)
		return apicontract.Result{Truncated: true, Provenance: apicontract.Provenance{Source: "chinook"},
			Limitations: []apicontract.Limitation{{Policy: "support", RowsFiltered: true, HiddenColumns: []string{"Email"}}},
			Recordset: apicontract.Recordset{Columns: []apicontract.Column{{Name: "id"}, {Name: "big"}, {Name: "ok"}, {Name: "ratio"}, {Name: "day"}, {Name: "none"}},
				Rows: [][]apicontract.TypedValue{{apicontract.NewIntegerValue("7"), apicontract.NewIntegerValue("123456789012345678901234567890"), apicontract.NewBooleanValue(true),
					apicontract.NewNumberValue(1.5), apicontract.NewDateValue("2026-12-03"), apicontract.NewNullValue()}}}}, nil
	})
	api.save("typed", node(`{query: customers/all-customers, limit: 7}`))
	status = api.run("typed", nil)
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	assert.JSONEq(t, `{"id":7,"big":"123456789012345678901234567890","ok":true,"ratio":1.5,"day":"2026-12-03","none":null}`, string(rows(status)[0]))
	logs := into[pipelines.Logs](t, api.call(http.MethodGet, "/pipelines/typed/runs/"+status.RunID+"/logs?node=q", nil), http.StatusOK)
	text := ""
	for _, entry := range logs.Entries {
		text += entry.Message + "\n"
	}
	assert.Contains(t, text, "policy support: rows filtered: hidden columns Email")
}

func TestPipelinesAPI_CancelAndRunLimit(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	entered := make(chan struct{}, pipelines.MaxActiveRuns+1)
	restore(t, &pipelineRunQuery, func(ctx context.Context, _ apicontract.ExecutionRequest, _ runQueryOptions) (apicontract.Result, error) {
		entered <- struct{}{}
		<-ctx.Done() // a query that never answers
		return apicontract.Result{}, ctx.Err()
	})
	api.save("slow", "spec: openflange.org/pipeline/v0.1\nnodes:\n  q:\n    pipe: builtin:datatug/query\n    parameters: {query: customers/all-customers}\noutputs:\n  rows: {from: q.outputs.records}\n")
	var started []pipelines.RunStatus
	for range pipelines.MaxActiveRuns {
		started = append(started, into[pipelines.RunStatus](t, api.call(http.MethodPost, "/pipelines/slow/runs", api.runBody(nil)), http.StatusAccepted))
		<-entered
	}
	busy := refused(t, api.call(http.MethodPost, "/pipelines/slow/runs", api.runBody(nil)), http.StatusTooManyRequests, "TOO_MANY_RUNS")
	assert.Contains(t, busy.Error.Message, "at most")

	// A status request waits for a change no longer than it is told to.
	restore(t, &pipelineRunWait, 30*time.Millisecond)
	first := started[0]
	current := into[pipelines.RunStatus](t, api.call(http.MethodGet, "/pipelines/slow/runs/"+first.RunID, nil), http.StatusOK)
	begin := time.Now()
	waited := into[pipelines.RunStatus](t, api.call(http.MethodGet, "/pipelines/slow/runs/"+first.RunID+"?wait=20&since="+itoa(current.Revision+1000), nil), http.StatusOK)
	assert.Less(t, time.Since(begin), 5*time.Second)
	assert.Equal(t, pipelines.StateRunning, waited.State)

	for _, run := range started {
		cancelled := into[pipelines.RunStatus](t, api.call(http.MethodDelete, "/pipelines/slow/runs/"+run.RunID, nil), http.StatusOK)
		assert.Equal(t, pipelines.StateCancelled, cancelled.State)
		assert.NotNil(t, cancelled.FinishedAt)
	}
	refused(t, api.call(http.MethodDelete, "/pipelines/slow/runs/run-nope", nil), http.StatusNotFound, "NOT_FOUND")
	again := into[pipelines.RunStatus](t, api.call(http.MethodDelete, "/pipelines/slow/runs/"+first.RunID, nil), http.StatusOK)
	assert.Equal(t, pipelines.StateCancelled, again.State, "cancelling an ended run changes nothing")
}

func TestPipelinesAPI_PipesValidateTestSearchImport(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	all := into[pipesValidationResponse](t, api.call(http.MethodPost, "/pipes/validate", nil), http.StatusOK)
	assert.True(t, all.OK)
	assert.Len(t, all.Pipes, 2)
	tests := into[pipelines.TestResult](t, api.call(http.MethodPost, "/pipes/test?id=lowercase", nil), http.StatusOK)
	assert.Zero(t, tests.Failed)
	assert.NotZero(t, tests.Passed)
	refused(t, api.call(http.MethodPost, "/pipes/test?id=nope", nil), http.StatusNotFound, "NOT_FOUND")
	refused(t, api.call(http.MethodPost, "/pipes/validate?id=nope", nil), http.StatusNotFound, "NOT_FOUND")
	// The results of a test carry the items its pipe produced: not for an agent.
	api.agent = true
	refused(t, api.call(http.MethodPost, "/pipes/test?id=lowercase", nil), http.StatusForbidden, "FIELD_PROTECTION_RAW_REFUSED")
	api.agent = false

	mustWriteFile(t, filepath.Join(api.dir, "pipes", "mask-email", "mask.star"), "def broken(:\n")
	one := into[pipesValidationResponse](t, api.call(http.MethodPost, "/pipes/validate?id=mask-email&id=lowercase", nil), http.StatusOK)
	assert.False(t, one.OK)
	assert.False(t, one.Pipes["mask-email"].OK)
	assert.Equal(t, "pipes/mask-email/mask.star", one.Pipes["mask-email"].Errors[0].File)
	assert.True(t, one.Pipes["lowercase"].OK)

	index := filepath.Join(t.TempDir(), "index.json")
	mustWriteFile(t, index, `{"spec":"openflange.org/registry/v0.1","generatedAt":"2026-12-03T12:00:00Z","pipes":[
{"id":"acme/lowercase","spec":"openflange.org/registry/v0.1","publisher":"acme","name":"lowercase","description":"Lower-cases strings","keywords":[],"languages":["starlark"],"runtimes":[],"mediaTypes":[],
 "distribution":{"type":"git","url":"https://example.invalid/acme/pipes","path":"pipes/lowercase"},"latest":"0.1.0","versions":[{"version":"0.1.0","manifest":"https://example.invalid/OPENFLANGE.md"}]}]}`)
	restore(t, &pipelineRegistry, index)
	found := into[pipelines.RegistrySearch](t, api.call(http.MethodGet, "/pipes/search?q=lower&language=starlark&limit=5&deprecated=true", nil), http.StatusOK)
	require.Len(t, found.Pipes, 1)
	assert.Equal(t, "acme/lowercase", found.Pipes[0].ID)
	refused(t, api.call(http.MethodGet, "/pipes/search?limit=x", nil), http.StatusBadRequest, "INVALID_REQUEST")
	library := into[pipelines.Library](t, api.call(http.MethodGet, "/pipes", nil), http.StatusOK)
	assert.Equal(t, index, library.Registry)

	refused(t, api.call(http.MethodPost, "/pipes/import", map[string]any{}), http.StatusBadRequest, "MISSING_PARAMETER")
	refused(t, api.call(http.MethodPost, "/pipes/import", map[string]any{"reference": "not a reference"}), http.StatusNotFound, "NOT_FOUND")
	restore(t, &pipelineRegistry, filepath.Join(t.TempDir(), "missing.json"))
	failed := api.call(http.MethodGet, "/pipes/search", nil)
	assert.GreaterOrEqual(t, failed.Code, 400)
	assert.NotContains(t, failed.Body.String(), api.dir)
}

func TestPipelinesAPI_Helpers(t *testing.T) {
	assert.Equal(t, map[string]any{"n": int64(5), "f": 1.5, "list": []any{int64(1), "x"}, "deep": map[string]any{"n": int64(2)}},
		plainNumbers(map[string]any{"n": json.Number("5"), "f": json.Number("1.5"), "list": []any{json.Number("1"), "x"}, "deep": map[string]any{"n": json.Number("2")}}))
	for value, kind := range map[any]apicontract.ValueType{int(1): apicontract.ValueTypeInteger, int64(1): apicontract.ValueTypeInteger, float64(2): apicontract.ValueTypeInteger,
		1.5: apicontract.ValueTypeNumber, "s": apicontract.ValueTypeString, true: apicontract.ValueTypeBoolean} {
		typed, ok := typedValueOf(value)
		require.True(t, ok)
		assert.Equal(t, kind, typed.Scalar.Type)
	}
	_, ok := typedValueOf(struct{}{})
	assert.False(t, ok)
	_, ok = typedValueOf([]any{})
	assert.False(t, ok, "an empty set is not a value")
	assert.NoError(t, pipelinesError(nil))
	plain := errors.New("disk failure at /srv/secret")
	assert.Equal(t, plain, pipelinesError(plain), "an unclassified error stays one and is answered as 500")
	assert.Equal(t, "the document is malformed", jsonErrorText(errors.New("anything")))
	var ce *contractError
	require.ErrorAs(t, pipelinesError(pipelines.ErrNoPipelinesStore), &ce)
	assert.Equal(t, apicontract.ErrCodeInvalidRequest, ce.Code)
	require.ErrorAs(t, pipelinesError(pipedatasets.ErrBusy), &ce)
	assert.Equal(t, apicontract.ErrCodeRevisionConflict, ce.Code)
	require.ErrorAs(t, pipelinesError(errs.New(errs.Permission, "the pipe needs the grant subprocess")), &ce)
	assert.Equal(t, apicontract.ErrCodeAccessDenied, ce.Code)
	assert.Equal(t, http.StatusTooManyRequests, httpStatusFor(codeTooManyRuns))
}
