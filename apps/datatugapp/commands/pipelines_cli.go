package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/datatug/datatug-cli/pkg/accesspolicies"
	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/openflange/openflange-go/errs"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const (
	pipelinesProjectFlag  = "project"
	pipelinesJSONFlag     = "json"
	pipelinesRegistryFlag = "registry"
	pipelinesOfflineFlag  = "offline"
	// exitCodePipelineFailed is the exit code of a pipeline or pipe that does
	// not validate, a run that fails and a test that fails.
	exitCodePipelineFailed = 1
	// exitCodeInterrupted is the exit code of a run stopped with Ctrl-C.
	exitCodeInterrupted = 130
)

// pipelineDatasetsStore opens the pipeline datasets of a project; a seam for tests.
var pipelineDatasetsStore = pipedatasets.OpenDefault

// Seams for tests: whether this build keeps pipeline datasets, and whether a
// registry pipe may come from a file:// repository of this machine (the
// fixture registry of the tests; never a flag).
var (
	pipelineDatasetsAvailable = pipedatasets.Available
	pipelinesAllowLocalGit    = false
)

// writerIsTerminal is whether w is an interactive terminal; a seam for tests.
var writerIsTerminal = func(w io.Writer) bool {
	file, ok := w.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// addPipelinesFlags adds the flags every pipes/pipelines command has.
func addPipelinesFlags(cmd *cobra.Command) {
	cmd.Flags().StringP(pipelinesProjectFlag, "p", ".", "Project folder or registered project ID. Defaults to the current folder")
	cmd.Flags().Bool(pipelinesJSONFlag, false, "Write the result as one JSON document on stdout")
}

// addPipelinesRegistryFlags adds the flags of the commands that read the registry.
func addPipelinesRegistryFlags(cmd *cobra.Command) {
	cmd.Flags().String(pipelinesRegistryFlag, "", "Registry index: a path, a file:// URL or an https URL (default: $OPENFLANGE_REGISTRY, then the public registry)")
	cmd.Flags().Bool(pipelinesOfflineFlag, false, "Fetch nothing: use a local registry index and what is already cached")
}

// addPipelinesSessionFlags adds the flags of the commands that read project
// data: who reads, exactly as `datatug query run` takes them.
func addPipelinesSessionFlags(cmd *cobra.Command) {
	cmd.Flags().String(queryAsFlag, "", "Principal the pipeline's queries run as (see `datatug query run --help`)")
	cmd.Flags().StringArray(queryRoleFlag, nil, "Role of the principal (repeatable)")
	cmd.Flags().StringArray(queryGroupFlag, nil, "Group of the principal (repeatable)")
	cmd.Flags().String(queryEnvFlag, "", "Environment for query nodes that name none")
	cmd.Flags().Bool(serveAllowOpaqueSQLFlag, false, "Let query nodes run native SQL where a policy grants it")
}

// pipelinesJSON reports whether --json was given.
func pipelinesJSON(cmd *cobra.Command) bool {
	asJSON, _ := cmd.Flags().GetBool(pipelinesJSONFlag)
	return asJSON
}

// openPipelinesWorkspace opens the project named by --project with the
// engine of a command-line session: its queries run through the same path
// as `datatug query run`, and its datasets are the person's own.
func openPipelinesWorkspace(cmd *cobra.Command) (*pipelines.Workspace, error) {
	project, _ := cmd.Flags().GetString(pipelinesProjectFlag)
	projectDir, projectID, projStore, err := resolveQueryProjectRef(project)
	if err != nil {
		return nil, Exit(err.Error(), exitCodeUsage)
	}
	options := pipelines.Options{Env: os.LookupEnv, AllowLocalGit: pipelinesAllowLocalGit}
	if flag := cmd.Flags().Lookup(pipelinesRegistryFlag); flag != nil {
		options.Registry = flag.Value.String()
		options.Offline, _ = cmd.Flags().GetBool(pipelinesOfflineFlag)
	}
	runner := &cliQueryRunner{projectDir: projectDir, projStore: projStore, base: queryOptions{project: project, quiet: true, format: "json"}}
	if cmd.Flags().Lookup(queryAsFlag) != nil {
		runner.base.as, _ = cmd.Flags().GetString(queryAsFlag)
		runner.base.roles, _ = cmd.Flags().GetStringArray(queryRoleFlag)
		runner.base.groups, _ = cmd.Flags().GetStringArray(queryGroupFlag)
		runner.base.env, _ = cmd.Flags().GetString(queryEnvFlag)
		runner.base.allowOpaqueSQL, _ = cmd.Flags().GetBool(serveAllowOpaqueSQLFlag)
	}
	options.Queries = runner
	options.Access = pipelinesAccess(projectDir, runner.base)
	if !pipelineDatasetsAvailable() {
		options.DatasetsUnavailable = pipedatasets.ErrRequiresCGO.Error()
	} else if store, storeErr := pipelineDatasetsStore(projectID, projectDir); storeErr != nil {
		options.DatasetsUnavailable = storeErr.Error()
	} else {
		options.Datasets = store
	}
	workspace, err := pipelines.Open(pipelines.Project{ID: projectID, Dir: projectDir, Store: projStore}, options)
	if err != nil {
		return nil, Exit(err.Error(), exitCodeUsage)
	}
	return workspace, nil
}

// pipelinesAccess is the session of the command as far as pipeline datasets
// go: the principal and policies `query run` would read under with the same
// flags. A session that cannot be resolved reads no rows of a dataset; the
// query path reports why when a node runs.
func pipelinesAccess(projectDir string, o queryOptions) pipelines.Access {
	session, err := resolveServeSession(projectDir, serveFlags{projectDir: projectDir, as: o.as, roles: o.roles, groups: o.groups})
	if err != nil {
		return pipelines.Access{}
	}
	access := pipelines.Access{Operator: session.LocalProjectOwner,
		Context: accesspolicies.Fingerprint(session.Policies, session.DatabaseProfile.PolicyFreeReads(), session.Principal)}
	if session.Principal != nil && session.Principal.ID != nil {
		access.Principal = fmt.Sprint(session.Principal.ID)
	}
	return access
}

// cliQueryRunner runs the queries of `builtin:datatug/query` through the
// path of `datatug query run`: the same session, policies and labels.
type cliQueryRunner struct {
	projectDir string
	projStore  datatug.ProjectStore
	base       queryOptions
}

// queryRowsChunk is the number of rows handed to a node at once.
const queryRowsChunk = 256

func (r *cliQueryRunner) RunQuery(ctx context.Context, req pipelines.QueryRequest, emit func([]string, []map[string]any) error) (pipelines.QueryResult, error) {
	o := r.base
	o.query = req.QueryID
	if req.Environment != "" {
		o.env = req.Environment
	}
	var inline *datatug.QueryDef
	if req.QueryID == "" {
		inline = &datatug.QueryDef{Type: datatug.QueryTypeSQL, Text: req.SQL, Targets: []datatug.QueryDefTarget{{Catalog: req.Database}}}
		inline.ID = "pipeline-node-" + req.Node
		if req.TugQL != "" {
			// Inline TugQL is the structured YAML document, as in exec/run_query.
			inline.Type, inline.Text, inline.StructuredBody = datatug.QueryTypeTugQL, req.TugQL, true
		}
	}
	variables := req.Variables
	if variables == nil {
		variables = map[string]any{}
	}
	var notes bytes.Buffer
	prepared, err := prepareSavedQuery(ctx, &notes, r.projectDir, r.projStore, o, inline, variables)
	if err != nil {
		return pipelines.QueryResult{}, pipelineQueryError(err)
	}
	result, err := prepared.run(ctx, &notes, r.projStore, r.projectDir, o)
	if err != nil {
		return pipelines.QueryResult{}, pipelineQueryError(err)
	}
	return emitQueryResult(prepared, result, &notes, emit)
}

// emitQueryResult hands the rows of a query to a node, in chunks, and says
// where they came from and which policies limited them.
func emitQueryResult(prepared *preparedSavedQuery, result secureread.Result, notes *bytes.Buffer, emit func([]string, []map[string]any) error) (pipelines.QueryResult, error) {
	if err := refuseKeyless(result); err != nil {
		return pipelines.QueryResult{}, err
	}
	writeSavedQueryLimitations(notes, result.Limitations)
	out := pipelines.QueryResult{QueryID: prepared.canonicalID, Environment: prepared.source.Environment, Connection: prepared.source.Catalog}
	for _, line := range strings.Split(strings.TrimSpace(notes.String()), "\n") {
		if line != "" {
			out.Limitations = append(out.Limitations, line)
		}
	}
	columns := result.ColumnOrder
	if columns == nil {
		columns = result.Columns
	}
	for start := 0; start < len(result.Rows); start += queryRowsChunk {
		end := min(start+queryRowsChunk, len(result.Rows))
		rows := make([]map[string]any, 0, end-start)
		for _, row := range result.Rows[start:end] {
			rows = append(rows, row.Data)
		}
		if err := emit(columns, rows); err != nil {
			return out, err
		}
	}
	return out, nil
}

// refuseKeyless refuses a result whose rows have no column names (an
// ordinal recordset of ClickHouse, say): a node emits records keyed by name.
func refuseKeyless(result secureread.Result) error {
	if result.AnonymousRecordset != nil {
		return errs.New(errs.Unsupported, "the query returns a keyless recordset, which a pipeline cannot read yet").
			WithHint("give every column of the query a distinct name")
	}
	return nil
}

// pipelineQueryError gives a failure of the query path its OpenFlange code.
func pipelineQueryError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	code := errs.Runtime
	var coded ExitCoder
	if errors.As(err, &coded) {
		switch coded.ExitCode() {
		case exitCodeAccessDenied:
			code = errs.Permission
		case exitCodeUsage:
			code = errs.Param
		}
	}
	return errs.New(code, "%s", err.Error())
}

// writePipelinesJSON writes one indented JSON document.
func writePipelinesJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// problemLine renders one finding as `CODE: message (where)` with its hint
// on the next line, as the OpenFlange command line does.
func problemLine(p pipelines.Problem) string {
	var where []string
	if p.File != "" {
		location := p.File
		if p.Line > 0 {
			location += fmt.Sprintf(":%d", p.Line)
			if p.Column > 0 {
				location += fmt.Sprintf(":%d", p.Column)
			}
		}
		where = append(where, location)
	}
	switch {
	case p.Path != "":
		where = append(where, p.Path)
	case p.Node != "" && p.Port != "":
		where = append(where, "node "+p.Node+", port "+p.Port)
	case p.Node != "":
		where = append(where, "node "+p.Node)
	}
	line := p.Code + ": " + p.Message
	if len(where) > 0 {
		line += " (" + strings.Join(where, ", ") + ")"
	}
	if p.Hint != "" {
		line += "\n  hint: " + p.Hint
	}
	return line
}

// writeValidation reports a validation: every finding, then one summary line.
func writeValidation(w io.Writer, what string, v *pipelines.Validation) {
	for _, p := range v.Errors {
		_, _ = fmt.Fprintln(w, problemLine(p))
	}
	for _, p := range v.Warnings {
		_, _ = fmt.Fprintln(w, problemLine(p))
	}
	if v.OK {
		_, _ = fmt.Fprintf(w, "%s: valid%s\n", what, countSuffix(len(v.Warnings), "warning"))
		return
	}
	_, _ = fmt.Fprintf(w, "%s: %d %s%s\n", what, len(v.Errors), plural(len(v.Errors), "error"), countSuffix(len(v.Warnings), "warning"))
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func countSuffix(n int, word string) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(", %d %s", n, plural(n, word))
}

// pipelinesFailure turns an error of the pipelines package into the error of
// a command: every finding on stderr in the standard form, and an exit code.
func pipelinesFailure(cmd *cobra.Command, err error) error {
	var coded ExitCoder
	if errors.As(err, &coded) {
		return err
	}
	code := exitCodePipelineFailed
	switch {
	case pipelines.IsNotFound(err) || errs.CodeOf(err) == errs.Param:
		code = exitCodeUsage
	case errs.CodeOf(err) == errs.Permission:
		code = exitCodeAccessDenied
	}
	problems := pipelines.Problems(err)
	if len(problems) == 0 {
		problems = []pipelines.Problem{{Code: string(errs.Runtime), Severity: pipelines.SeverityError, Message: err.Error()}}
	}
	if pipelinesJSON(cmd) {
		_ = writePipelinesJSON(cmd.OutOrStdout(), map[string]any{"ok": false, "errors": problems, "warnings": []pipelines.Problem{}})
	}
	lines := make([]string, 0, len(problems))
	for _, problem := range problems {
		lines = append(lines, problemLine(problem))
	}
	return Exit(strings.Join(lines, "\n"), code)
}

// newTable is a table writer with the spacing of the other listings.
func newTable(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0) }
