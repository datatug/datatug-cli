package endpoints

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/dbcopy"
	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/julienschmidt/httprouter"
	"github.com/openflange/openflange-go/errs"
)

// OpenFlange pipelines over HTTP: the library of pipes, the pipelines of a
// project, their runs and the pipeline datasets. docs/pipelines-api.md is the
// contract; README.md lists the routes.

const (
	// maxPipelinesBody bounds a request body: a pipeline document or the
	// items of the inputs of a run.
	maxPipelinesBody = 8 << 20
	// maxRunWait is the longest a status request waits for a change. It is
	// well below the response write timeout of the server.
	maxRunWait = 20 * time.Second
	// codeTooManyRuns answers 429 when the host runs as many pipelines as it
	// allows at once.
	codeTooManyRuns apicontract.ErrorCode = "TOO_MANY_RUNS"
	// serverQueryRowsChunk is the number of rows handed to a node at once.
	serverQueryRowsChunk = 256
)

// Seams for tests.
var (
	pipelineRuns             = newServerRuns()
	pipelineDatasetsStoreFor = pipedatasets.OpenDefault
	pipelineRunQuery         = computeRunQueryWithOptions
	// pipelineDatasetsAvailable reports whether this build keeps pipeline
	// datasets (cgo builds).
	pipelineDatasetsAvailable = pipedatasets.Available
	pipelineRunWait           = maxRunWait
	// pipelineRegistry is the registry index searched and imported from;
	// empty is the registry of the environment or the public one.
	pipelineRegistry = ""
	// pipelineLocalGit accepts a registry pipe from a file:// repository: the
	// fixture registry of the tests.
	pipelineLocalGit = false
	// pipelineAllowPipes is the operator's allow-list of the server that
	// registered the routes.
	pipelineAllowPipes pipeallow.Config
)

// serverRunTimeout is the longest a pipeline run of a server lasts.
const serverRunTimeout = time.Hour

func newServerRuns() *pipelines.Manager {
	m := pipelines.NewManager()
	m.RunTimeout = serverRunTimeout
	return m
}

// StopPipelineRuns cancels the pipeline runs of the server, which starts no
// other, and waits until their processes have stopped or ctx is done. The
// server calls it when it shuts down.
func StopPipelineRuns(ctx context.Context) error {
	return pipelineRuns.Shutdown(ctx)
}

// refuseAgentDatasetWrites keeps the pipeline datasets of a project the
// people's: an agent does not delete one.
func refuseAgentDatasetWrites(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isAgentRequest(r) {
			writeContractError(w, r, contractErrAccessDenied("agents do not delete pipeline datasets"))
			return
		}
		next(w, r)
	}
}

// pipelinesRoutes registers the routes of pipes, pipelines, runs and
// pipeline datasets. A route that changes the project needs --allow-writes;
// a route that returns rows of data is refused to an agent.
func pipelinesRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	pipelineAllowPipes = caps.AllowPipes
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/pipes", pipesLibraryHandler)
		route(router, wrap, http.MethodGet, path+"/pipes/contract", pipeContractHandler)
		route(router, wrap, http.MethodGet, path+"/pipes/search", pipesSearchHandler)
		route(router, wrap, http.MethodPost, path+"/pipes/validate", pipesValidateHandler)
		// The results of a test carry the items its pipe produced.
		route(router, wrap, http.MethodPost, path+"/pipes/test", refuseAgentRows(pipesTestHandler))

		route(router, wrap, http.MethodGet, path+"/pipelines", pipelinesListHandler)
		route(router, wrap, http.MethodGet, path+"/pipelines/:id", pipelineGetHandler)
		route(router, wrap, http.MethodPost, path+"/pipelines/:id/validate", pipelineValidateHandler)
		route(router, wrap, http.MethodGet, path+"/pipelines/:id/runs", pipelineRunsListHandler)
		route(router, wrap, http.MethodPost, path+"/pipelines/:id/runs", pipelineRunStartHandler)
		route(router, wrap, http.MethodGet, path+"/pipelines/:id/runs/:run", pipelineRunStatusHandler)
		route(router, wrap, http.MethodDelete, path+"/pipelines/:id/runs/:run", pipelineRunCancelHandler)
		route(router, wrap, http.MethodGet, path+"/pipelines/:id/runs/:run/preview", refuseAgentRows(pipelineRunPreviewHandler))
		// Diagnostics can quote the items a node read.
		route(router, wrap, http.MethodGet, path+"/pipelines/:id/runs/:run/logs", refuseAgentRows(pipelineRunLogsHandler))

		route(router, wrap, http.MethodGet, path+"/pipeline-datasets", pipelineDatasetsListHandler)
		route(router, wrap, http.MethodGet, path+"/pipeline-datasets/:name", pipelineDatasetGetHandler)
		route(router, wrap, http.MethodGet, path+"/pipeline-datasets/:name/rows", refuseAgentRows(pipelineDatasetRowsHandler))
		route(router, wrap, http.MethodPost, path+"/pipeline-datasets/:name/refresh", pipelineDatasetRefreshHandler)
	}
	route(router, wrap, http.MethodPost, path+"/pipes/import", requireWriteCapability(caps, pipesImportHandler))
	route(router, wrap, http.MethodPut, path+"/pipelines/:id", requireWriteCapability(caps, pipelineSaveHandler))
	route(router, wrap, http.MethodPut, path+"/pipelines/:id/layout", requireWriteCapability(caps, pipelineLayoutHandler))
	route(router, wrap, http.MethodDelete, path+"/pipelines/:id", requireWriteCapability(caps, pipelineDeleteHandler))
	route(router, wrap, http.MethodDelete, path+"/pipeline-datasets/:name", requireWriteCapability(caps, refuseAgentDatasetWrites(pipelineDatasetDeleteHandler)))
}

// pipelinesWorkspace opens the workspace of the project the request names.
// environment and securityContextID are what query nodes run with; both are
// empty on a route that runs nothing.
func pipelinesWorkspace(r *http.Request, environment, securityContextID string) (*pipelines.Workspace, error) {
	project := r.URL.Query().Get("project")
	if project == "" {
		return nil, newMissingParameter("project")
	}
	store, err := execRunProjectStoreFor(project)
	if err != nil {
		return nil, newInvalidRequest("project", err.Error())
	}
	dir, ok := api.ProjectDir(project)
	if !ok {
		return nil, newNotFound("unknown project")
	}
	// A server resolves what the project already has: it fetches and clones
	// only to import or search, which a person asks for.
	options := pipelines.Options{FetchOnlyToImport: true, Registry: pipelineRegistry, AllowLocalGit: pipelineLocalGit, Queries: serverQueryRunner{project: project, environment: environment,
		securityContextID: securityContextID, agent: isAgentRequest(r)}}
	// What may run with permissions is the operator's list for this project,
	// never nil here: a server takes no grants from a request.
	options.AllowPipes = pipelineAllowPipes.For(project, dir)
	// Pipeline datasets are read back under the session that wrote them; the
	// local owner of the project reads all of them, an agent never as owner.
	options.Access = pipelines.Access{Principal: api.SecurePrincipalID(), Context: api.SecurePolicyFingerprint(),
		Operator: api.SecureLocalProjectOwner() && !isAgentRequest(r)}
	if !pipelineDatasetsAvailable() {
		options.DatasetsUnavailable = pipedatasets.ErrRequiresCGO.Error()
	} else if datasets, storeErr := pipelineDatasetsStoreFor(project, dir); storeErr != nil {
		// The cause can name a folder of the host: it goes to the log only.
		log.Printf("pipelines: the pipeline datasets cannot be opened: %v", dbcopy.RedactError(storeErr))
		options.DatasetsUnavailable = "the pipeline datasets of this project cannot be opened"
	} else {
		options.Datasets = datasets
	}
	workspace, err := pipelines.Open(pipelines.Project{ID: project, Dir: dir, Store: store}, options)
	if err != nil {
		return nil, pipelinesError(err)
	}
	return workspace, nil
}

// serverQueryRunner runs the queries of `builtin:datatug/query` through the
// path of POST exec/run_query: the session, policies and labels of the
// server. Inline SQL is not run, as exec/run_query runs none.
type serverQueryRunner struct {
	project, environment, securityContextID string
	agent                                   bool
}

func (q serverQueryRunner) RunQuery(ctx context.Context, req pipelines.QueryRequest, emit func([]string, []map[string]any) error) (pipelines.QueryResult, error) {
	if req.SQL != "" {
		return pipelines.QueryResult{}, errs.New(errs.Unsupported, "the server does not run the inline SQL of a pipeline node").
			WithHint("save the SQL as a query of the project and name it with `query`, or use `tugql`")
	}
	environment := req.Environment
	if environment == "" {
		environment = q.environment
	}
	exec := apicontract.ExecutionRequest{Project: q.project, Environment: environment, SecurityContextID: q.securityContextID,
		QueryID: req.QueryID, TugQL: req.TugQL, Source: req.Database, Mode: apicontract.ProvenanceModeLive,
		Parameters: map[string]apicontract.TypedValueOrSet{}, BindingOrigins: []apicontract.BindingOriginEntry{}}
	names := make([]string, 0, len(req.Variables))
	for name := range req.Variables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value, ok := typedValueOf(req.Variables[name])
		if !ok {
			return pipelines.QueryResult{}, errs.New(errs.Param, "the variable %q is not a scalar or a list of scalars", name)
		}
		exec.Parameters[name] = value
		exec.BindingOrigins = append(exec.BindingOrigins, apicontract.BindingOriginEntry{ParameterID: name, Origin: "manual"})
	}
	result, err := pipelineRunQuery(withAgentContext(ctx, q.agent), exec, runQueryOptions{rowLimit: req.Limit})
	if err != nil {
		return pipelines.QueryResult{}, queryNodeError(err)
	}
	out := pipelines.QueryResult{QueryID: req.QueryID, Environment: environment, Connection: result.Provenance.Source, Truncated: result.Truncated}
	for _, limitation := range result.Limitations {
		note := "policy " + limitation.Policy
		if limitation.RowsFiltered {
			note += ": rows filtered"
		}
		if len(limitation.HiddenColumns) > 0 {
			note += ": hidden columns " + strings.Join(limitation.HiddenColumns, ", ")
		}
		out.Limitations = append(out.Limitations, note)
	}
	columns := make([]string, len(result.Recordset.Columns))
	for i, column := range result.Recordset.Columns {
		columns[i] = column.Name
	}
	rows := result.Recordset.Rows
	for start := 0; start < len(rows) || start == 0; start += serverQueryRowsChunk {
		end := min(start+serverQueryRowsChunk, len(rows))
		chunk := make([]map[string]any, 0, end-start)
		for _, row := range rows[start:end] {
			record := make(map[string]any, len(columns))
			for i, value := range row {
				if i < len(columns) {
					record[columns[i]] = plainValue(value)
				}
			}
			chunk = append(chunk, record)
		}
		if err := emit(columns, chunk); err != nil {
			return out, err
		}
	}
	return out, nil
}

// queryNodeError gives a failure of the query path its OpenFlange code. The
// message is the one exec/run_query would answer, never an unclassified one.
func queryNodeError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var ce *contractError
	if !errors.As(err, &ce) {
		if errors.Is(err, secureread.ErrAccessDenied) {
			return errs.New(errs.Permission, "%s", err.Error())
		}
		return errs.New(errs.Runtime, "the query failed; the server log has the cause")
	}
	code := errs.Runtime
	switch ce.Code {
	case apicontract.ErrCodeAccessDenied, apicontract.ErrCodeUnauthenticated, apicontract.ErrCodeUnsupportedProtectedExecution:
		code = errs.Permission
	case apicontract.ErrCodeNotFound:
		code = errs.Ref
	case apicontract.ErrCodeInvalidRequest, apicontract.ErrCodeMissingParameter, apicontract.ErrCodeTypeMismatch,
		apicontract.ErrCodeAmbiguousBinding, apicontract.ErrCodeTargetRequired:
		code = errs.Param
	}
	message := ce.Message
	if ce.Field != "" {
		message = ce.Field + ": " + message
	}
	return errs.New(code, "%s (%s)", message, ce.Code)
}

// typedValueOf is the contract value of a variable of a query node.
func typedValueOf(value any) (apicontract.TypedValueOrSet, bool) {
	if list, ok := value.([]any); ok {
		values := make([]apicontract.TypedValue, 0, len(list))
		for _, item := range list {
			scalar, ok := scalarValueOf(item)
			if !ok {
				return apicontract.TypedValueOrSet{}, false
			}
			values = append(values, scalar)
		}
		set, err := apicontract.NewTypedValueSet(values...)
		if err != nil {
			return apicontract.TypedValueOrSet{}, false
		}
		return apicontract.SetValue(set), true
	}
	scalar, ok := scalarValueOf(value)
	return apicontract.ScalarValue(scalar), ok
}

func scalarValueOf(value any) (apicontract.TypedValue, bool) {
	switch v := value.(type) {
	case nil:
		return apicontract.NewNullValue(), true
	case string:
		return apicontract.NewStringValue(v), true
	case bool:
		return apicontract.NewBooleanValue(v), true
	case int:
		return apicontract.NewIntegerValue(strconv.Itoa(v)), true
	case int64:
		return apicontract.NewIntegerValue(strconv.FormatInt(v, 10)), true
	case float64:
		if v == float64(int64(v)) {
			return apicontract.NewIntegerValue(strconv.FormatInt(int64(v), 10)), true
		}
		return apicontract.NewNumberValue(v), true
	}
	return apicontract.TypedValue{}, false
}

// plainValue is the JSON value of a typed value of a recordset: an integer
// keeps every digit, a decimal, a date and a datetime stay text.
func plainValue(value apicontract.TypedValue) any {
	switch value.Type {
	case apicontract.ValueTypeNull:
		return nil
	case apicontract.ValueTypeBoolean:
		return value.Bool
	case apicontract.ValueTypeNumber:
		return value.Num
	case apicontract.ValueTypeInteger:
		if n, err := strconv.ParseInt(value.Str, 10, 64); err == nil {
			return n
		}
	}
	return value.Str
}

// pipelinesError turns an error of the pipelines package into a contract
// error: 404 for what does not exist, 409 for a lost update, 403 for a
// refusal, 429 for too many runs, and 400 with every finding in
// details.problems for anything else the engine reports.
func pipelinesError(err error) error {
	var ce *contractError
	if err == nil || errors.As(err, &ce) {
		return err
	}
	if errors.Is(err, pipelines.ErrHashMismatch) {
		return newContractError(apicontract.ErrCodeRevisionConflict, "the pipeline was changed since it was read; read it again", "ifHash")
	}
	if errors.Is(err, pipelines.ErrNoPipelinesStore) {
		return newInvalidRequest("project", "the store of this project does not keep pipelines")
	}
	if errors.Is(err, pipedatasets.ErrBusy) {
		return newContractError(apicontract.ErrCodeRevisionConflict, "the pipeline dataset is being written", "")
	}
	if validation, ok := pipelines.ValidationOf(err); ok {
		failed := newInvalidRequest("", "the pipeline is not valid")
		failed.Details = map[string]any{"validation": validation}
		return failed
	}
	problems := pipelines.Problems(err)
	if len(problems) == 0 {
		return err
	}
	first := problems[0]
	var out *contractError
	switch {
	case pipelines.IsNotFound(err):
		out = newNotFound(first.Message)
	case first.Code == string(errs.Permission):
		out = contractErrAccessDenied(first.Message)
	case first.Code == string(errs.Resource):
		out = newContractError(codeTooManyRuns, first.Message, "")
	default:
		out = newInvalidRequest("", first.Message)
	}
	out.Details = map[string]any{"problems": problems}
	return out
}

// decodePipelinesBody reads a JSON body into v. Numbers keep their digits; an
// unknown or a repeated key is refused. An empty body is an empty object.
func decodePipelinesBody(w http.ResponseWriter, r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPipelinesBody))
	if err != nil {
		return newInvalidRequest("", "the request body cannot be read or is larger than 8 MiB")
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := checkNoDuplicateKeys(body, reflect.TypeOf(v)); err != nil {
		return newInvalidRequest("", "invalid JSON body: a key is repeated or the document is malformed")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(v); err != nil {
		return newInvalidRequest("", "invalid JSON body: "+jsonErrorText(err))
	}
	return nil
}

// jsonErrorText is the text of a decoding error without the Go type names.
func jsonErrorText(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return fmt.Sprintf("the value of %q has the wrong type", typeErr.Field)
	}
	text := err.Error()
	if field, ok := strings.CutPrefix(text, "json: unknown field "); ok {
		return "unknown field " + field
	}
	return "the document is malformed"
}

// plainNumbers turns the numbers of a decoded JSON value into int64 where
// they are whole and float64 otherwise, as the engine types parameters.
func plainNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return n
		}
		f, _ := v.Float64()
		return f
	case map[string]any:
		for key, item := range v {
			v[key] = plainNumbers(item)
		}
	case []any:
		for i, item := range v {
			v[i] = plainNumbers(item)
		}
	}
	return value
}

func plainParameters(parameters map[string]any) map[string]any {
	plainNumbers(parameters)
	return parameters
}

func pathParam(r *http.Request, name string) string {
	return httprouter.ParamsFromContext(r.Context()).ByName(name)
}

func queryInt(r *http.Request, name string, fallback int) (int, error) {
	text := r.URL.Query().Get(name)
	if text == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 0 {
		return 0, newInvalidRequest(name, "must be a whole number that is not negative")
	}
	return n, nil
}

func queryInt64(r *http.Request, name string) (int64, error) {
	text := r.URL.Query().Get(name)
	if text == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n < 0 {
		return 0, newInvalidRequest(name, "must be a whole number that is not negative")
	}
	return n, nil
}

// --- pipes ---

func pipesLibraryHandler(w http.ResponseWriter, r *http.Request) {
	var library *pipelines.Library
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		library, err = workspace.Library(r.Context())
	}
	if err == nil {
		// The detail of an interpreter is its path on the host: only its name leaves.
		for i, adapter := range library.Adapters {
			if filepath.IsAbs(adapter.Detail) {
				library.Adapters[i].Detail = filepath.Base(adapter.Detail)
			}
		}
	}
	writeContractResponse(w, r, pipelinesError(err), library)
}

func pipeContractHandler(w http.ResponseWriter, r *http.Request) {
	var contract *pipelines.PipeContract
	workspace, err := pipelinesWorkspace(r, "", "")
	ref := r.URL.Query().Get("ref")
	if err == nil && ref == "" {
		err = newMissingParameter("ref")
	}
	if err == nil {
		contract, err = workspace.Pipe(r.Context(), ref)
	}
	writeContractResponse(w, r, pipelinesError(err), contract)
}

func pipesSearchHandler(w http.ResponseWriter, r *http.Request) {
	var found *pipelines.RegistrySearch
	query := r.URL.Query()
	workspace, err := pipelinesWorkspace(r, "", "")
	limit := 0
	if err == nil {
		limit, err = queryInt(r, "limit", 0)
	}
	if err == nil {
		found, err = workspace.Search(r.Context(), pipelines.SearchQuery{Text: query.Get("q"), Language: query.Get("language"),
			Runtime: query.Get("runtime"), License: query.Get("license"), IncludeDeprecated: query.Get("deprecated") == "true", Limit: limit})
	}
	writeContractResponse(w, r, pipelinesError(err), found)
}

// pipesValidationResponse answers POST pipes/validate.
type pipesValidationResponse struct {
	OK    bool                             `json:"ok"`
	Pipes map[string]*pipelines.Validation `json:"pipes"`
}

func pipesValidateHandler(w http.ResponseWriter, r *http.Request) {
	response := pipesValidationResponse{OK: true, Pipes: map[string]*pipelines.Validation{}}
	workspace, err := pipelinesWorkspace(r, "", "")
	ids := r.URL.Query()["id"]
	if err == nil && len(ids) == 0 {
		var library *pipelines.Library
		if library, err = workspace.Library(r.Context()); err == nil {
			for _, pipe := range library.Project {
				ids = append(ids, pipe.ID)
			}
		}
	}
	for _, id := range ids {
		if err != nil {
			break
		}
		var validation *pipelines.Validation
		if validation, err = workspace.ValidatePipe(r.Context(), id); err == nil {
			response.Pipes[id] = validation
			response.OK = response.OK && validation.OK
		}
	}
	writeContractResponse(w, r, pipelinesError(err), response)
}

func pipesTestHandler(w http.ResponseWriter, r *http.Request) {
	var result *pipelines.TestResult
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		// The processes of a test stop with the server, as those of a run.
		var ctx context.Context
		var done func()
		if ctx, done, err = pipelineRuns.Track(r.Context()); err == nil {
			defer done()
			result, err = workspace.TestPipes(ctx, r.URL.Query().Get("id"), nil, nil)
		}
	}
	writeContractResponse(w, r, pipelinesError(err), result)
}

func pipesImportHandler(w http.ResponseWriter, r *http.Request) {
	var request pipelines.ImportRequest
	var result *pipelines.ImportResult
	err := decodePipelinesBody(w, r, &request)
	var workspace *pipelines.Workspace
	if err == nil {
		workspace, err = pipelinesWorkspace(r, "", "")
	}
	if err == nil && request.Reference == "" {
		err = newMissingParameter("reference")
	}
	if err == nil {
		result, err = workspace.Import(r.Context(), request)
	}
	writeContractResponse(w, r, pipelinesError(err), result)
}

// --- pipelines ---

// pipelinesListResponse answers GET pipelines.
type pipelinesListResponse struct {
	Pipelines []pipelines.PipelineSummary `json:"pipelines"`
}

func pipelinesListHandler(w http.ResponseWriter, r *http.Request) {
	response := pipelinesListResponse{Pipelines: []pipelines.PipelineSummary{}}
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		var list []pipelines.PipelineSummary
		if list, err = workspace.ListPipelines(r.Context()); list != nil {
			response.Pipelines = list
		}
	}
	writeContractResponse(w, r, pipelinesError(err), response)
}

func pipelineGetHandler(w http.ResponseWriter, r *http.Request) {
	var pipeline *pipelines.Pipeline
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		pipeline, err = workspace.GetPipeline(r.Context(), pathParam(r, "id"))
	}
	if err == nil {
		w.Header().Set("ETag", `"`+pipeline.Hash+`"`)
	}
	writeContractResponse(w, r, pipelinesError(err), pipeline)
}

func pipelineSaveHandler(w http.ResponseWriter, r *http.Request) {
	var request pipelines.SavePipelineRequest
	var pipeline *pipelines.Pipeline
	err := decodePipelinesBody(w, r, &request)
	var workspace *pipelines.Workspace
	if err == nil {
		workspace, err = pipelinesWorkspace(r, "", "")
	}
	if err == nil {
		// If-Match is the same condition as ifHash, for a client that keeps the ETag.
		if match := strings.Trim(r.Header.Get("If-Match"), `"`); match != "" && request.IfHash == nil {
			request.IfHash = &match
		}
		pipeline, err = workspace.SavePipeline(r.Context(), pathParam(r, "id"), request)
	}
	if err == nil {
		w.Header().Set("ETag", `"`+pipeline.Hash+`"`)
	}
	writeContractResponse(w, r, pipelinesError(err), pipeline)
}

// pipelineChangeResponse answers a change that returns no document.
type pipelineChangeResponse struct {
	OK bool `json:"ok"`
}

func pipelineLayoutHandler(w http.ResponseWriter, r *http.Request) {
	var layout pipelines.Layout
	err := decodePipelinesBody(w, r, &layout)
	var workspace *pipelines.Workspace
	if err == nil {
		workspace, err = pipelinesWorkspace(r, "", "")
	}
	if err == nil {
		err = workspace.SaveLayout(r.Context(), pathParam(r, "id"), layout)
	}
	writeContractResponse(w, r, pipelinesError(err), pipelineChangeResponse{OK: true})
}

func pipelineDeleteHandler(w http.ResponseWriter, r *http.Request) {
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		err = workspace.DeletePipeline(r.Context(), pathParam(r, "id"))
	}
	writeContractResponse(w, r, pipelinesError(err), pipelineChangeResponse{OK: true})
}

func pipelineValidateHandler(w http.ResponseWriter, r *http.Request) {
	var request pipelines.ValidateRequest
	var validation *pipelines.Validation
	err := decodePipelinesBody(w, r, &request)
	var workspace *pipelines.Workspace
	if err == nil {
		workspace, err = pipelinesWorkspace(r, "", "")
	}
	if err == nil && len(request.Grants) > 0 {
		err = errNoGrants()
	}
	if err == nil {
		request.Parameters = plainParameters(request.Parameters)
		validation = workspace.Validate(r.Context(), pathParam(r, "id"), request)
	}
	writeContractResponse(w, r, pipelinesError(err), validation)
}

// --- runs ---

// pipelineRunRequest is the body of POST pipelines/:id/runs and of POST
// pipeline-datasets/:name/refresh: what to run with, and the session scope
// the query nodes read under.
type pipelineRunRequest struct {
	pipelines.RunRequest
	Environment       string `json:"environment"`
	SecurityContextID string `json:"securityContextId"`
}

// runScope reads and checks the body of a request that starts a run.
func runScope(w http.ResponseWriter, r *http.Request) (pipelineRunRequest, *pipelines.Workspace, error) {
	var request pipelineRunRequest
	if err := decodePipelinesBody(w, r, &request); err != nil {
		return request, nil, err
	}
	if err := validateScope(apicontract.Scope{Project: r.URL.Query().Get("project"), Environment: request.Environment,
		SecurityContextID: request.SecurityContextID}); err != nil {
		return request, nil, err
	}
	if len(request.Grants) > 0 {
		return request, nil, errNoGrants()
	}
	request.Parameters = plainParameters(request.Parameters)
	workspace, err := pipelinesWorkspace(r, request.Environment, request.SecurityContextID)
	return request, workspace, err
}

// errNoGrants refuses a request that carries grants. A grant lets a pipe
// start a process, reach the network or read files of the host: the person
// who operates the host decides that, never a request.
func errNoGrants() error {
	return contractErrAccessDenied("this server takes no grants from a request; its operator allows pipes with `datatug serve --" + pipeallow.FlagName + "` or `server.allowPipes` of the settings file")
}

// runContext outlives the request that starts a run and keeps its values.
func runContext(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

func writeRunStatus(w http.ResponseWriter, r *http.Request, status int, run pipelines.RunStatus) {
	w.Header().Set("ETag", runETag(run))
	writeContractResponseStatus(w, r, status, run)
}

func runETag(status pipelines.RunStatus) string {
	return `"` + status.RunID + "-" + strconv.FormatInt(status.Revision, 10) + `"`
}

func pipelineRunStartHandler(w http.ResponseWriter, r *http.Request) {
	request, workspace, err := runScope(w, r)
	var run *pipelines.Run
	if err == nil {
		run, err = pipelineRuns.Start(runContext(r), workspace, pathParam(r, "id"), request.RunRequest, pipelines.StartOptions{})
	}
	if err != nil {
		writeContractError(w, r, pipelinesError(err))
		return
	}
	w.Header().Set("Location", r.URL.Path+"/"+run.ID())
	writeRunStatus(w, r, http.StatusAccepted, run.Status())
}

// pipelineRunsResponse answers GET pipelines/:id/runs.
type pipelineRunsResponse struct {
	Runs []pipelines.RunStatus `json:"runs"`
}

func pipelineRunsListHandler(w http.ResponseWriter, r *http.Request) {
	response := pipelineRunsResponse{Runs: []pipelines.RunStatus{}}
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		response.Runs = pipelineRuns.ListProject(r.URL.Query().Get("project"), pathParam(r, "id"), workspace.Access())
	}
	writeContractResponse(w, r, err, response)
}

// runOf is the run the request names, of the project and pipeline it names.
func runOf(r *http.Request) (*pipelines.Run, error) {
	workspace, err := pipelinesWorkspace(r, "", "")
	if err != nil {
		return nil, err
	}
	// A run of another session is not this session's to see: its rows were
	// read under other policies.
	run, err := pipelineRuns.Get(pathParam(r, "run"))
	if err != nil || run.PipelineID() != pathParam(r, "id") || run.Project() != r.URL.Query().Get("project") || !run.MayRead(workspace.Access()) {
		return nil, newNotFound("no such run; the server keeps the latest runs since it started")
	}
	return run, nil
}

func pipelineRunStatusHandler(w http.ResponseWriter, r *http.Request) {
	run, err := runOf(r)
	var since int64
	wait := 0
	if err == nil {
		since, err = queryInt64(r, "since")
	}
	if err == nil {
		wait, err = queryInt(r, "wait", 0)
	}
	if err != nil {
		writeContractError(w, r, err)
		return
	}
	status := run.Status()
	if r.URL.Query().Get("since") != "" && wait > 0 && status.Revision <= since && !status.Terminal() {
		limit := min(time.Duration(wait)*time.Second, pipelineRunWait)
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		status = run.Wait(ctx, since)
		cancel()
	}
	if match := r.Header.Get("If-None-Match"); match != "" && match == runETag(status) {
		writeCORSOrigin(w, r)
		w.Header().Set("ETag", match)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeRunStatus(w, r, http.StatusOK, status)
}

func pipelineRunCancelHandler(w http.ResponseWriter, r *http.Request) {
	run, err := runOf(r)
	if err != nil {
		writeContractError(w, r, err)
		return
	}
	run.Cancel()
	awaitRunEnd(r.Context(), run.Done(), runCancelWait)
	writeRunStatus(w, r, http.StatusOK, run.Status())
}

// runCancelWait bounds how long a cancel waits for its run to end before it
// answers with the status the run has then.
var runCancelWait = 2 * time.Second

// awaitRunEnd waits until done is closed, limit has passed, or ctx ends.
func awaitRunEnd(ctx context.Context, done <-chan struct{}, limit time.Duration) {
	select {
	case <-done:
	case <-time.After(limit):
	case <-ctx.Done():
	}
}

func pipelineRunPreviewHandler(w http.ResponseWriter, r *http.Request) {
	var preview *pipelines.Preview
	run, err := runOf(r)
	if err == nil {
		query := r.URL.Query()
		direction := query.Get("direction")
		if direction == "" {
			direction = pipelines.DirectionOutputs
		}
		preview, err = run.Preview(query.Get("node"), direction, query.Get("port"))
	}
	writeContractResponse(w, r, pipelinesError(err), preview)
}

func pipelineRunLogsHandler(w http.ResponseWriter, r *http.Request) {
	var logs pipelines.Logs
	run, err := runOf(r)
	var since int64
	if err == nil {
		since, err = queryInt64(r, "since")
	}
	if err == nil {
		logs = run.Logs(r.URL.Query().Get("node"), since)
	}
	writeContractResponse(w, r, err, logs)
}

// --- pipeline datasets ---

// pipelineDatasetsResponse answers GET pipeline-datasets.
type pipelineDatasetsResponse struct {
	Datasets []pipelines.Dataset `json:"datasets"`
	// Available is false where the host cannot keep datasets; Unavailable
	// says why.
	Available   bool   `json:"available"`
	Unavailable string `json:"unavailable,omitempty"`
}

func pipelineDatasetsListHandler(w http.ResponseWriter, r *http.Request) {
	response := pipelineDatasetsResponse{Datasets: []pipelines.Dataset{}}
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		response.Datasets, err = workspace.Datasets(r.Context())
	}
	if err == nil {
		var sink *pipelines.PipeContract
		if sink, err = workspace.Pipe(r.Context(), pipelines.BuiltinDataset); err == nil {
			response.Available, response.Unavailable = sink.Supported, sink.Unsupported
		}
	}
	writeContractResponse(w, r, pipelinesError(err), response)
}

func pipelineDatasetGetHandler(w http.ResponseWriter, r *http.Request) {
	var dataset *pipelines.Dataset
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		dataset, err = workspace.Dataset(r.Context(), pathParam(r, "name"))
	}
	writeContractResponse(w, r, pipelinesError(err), dataset)
}

func pipelineDatasetRowsHandler(w http.ResponseWriter, r *http.Request) {
	var preview *pipelines.DatasetPreview
	workspace, err := pipelinesWorkspace(r, "", "")
	limit := 0
	if err == nil {
		limit, err = queryInt(r, "limit", pipelines.DefaultPreviewLimit)
	}
	if err == nil {
		preview, err = workspace.DatasetPreview(r.Context(), pathParam(r, "name"), min(limit, pipelines.MaxPreviewLimit))
	}
	writeContractResponse(w, r, pipelinesError(err), preview)
}

func pipelineDatasetRefreshHandler(w http.ResponseWriter, r *http.Request) {
	request, workspace, err := runScope(w, r)
	var run *pipelines.Run
	if err == nil {
		run, err = pipelineRuns.Refresh(runContext(r), workspace, pathParam(r, "name"), request.RunRequest)
	}
	if err != nil {
		writeContractError(w, r, pipelinesError(err))
		return
	}
	status := run.Status()
	w.Header().Set("Location", strings.TrimSuffix(r.URL.Path, "/pipeline-datasets/"+pathParam(r, "name")+"/refresh")+
		"/pipelines/"+status.PipelineID+"/runs/"+status.RunID)
	writeRunStatus(w, r, http.StatusAccepted, status)
}

func pipelineDatasetDeleteHandler(w http.ResponseWriter, r *http.Request) {
	workspace, err := pipelinesWorkspace(r, "", "")
	if err == nil {
		err = workspace.DeleteDataset(pathParam(r, "name"))
	}
	writeContractResponse(w, r, pipelinesError(err), pipelineChangeResponse{OK: true})
}
