package commands

import (
	"context"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/condeval"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2http"
	"github.com/datatug/datatug-cli/pkg/accesspolicies"
	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/dbcopy"
	"github.com/datatug/datatug-cli/pkg/httpsource"
	"github.com/datatug/datatug-cli/pkg/querybody"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-cli/pkg/tugqlbind"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/policyscope"
	"github.com/datatug/datatug-core/pkg/storage"
	"github.com/spf13/cobra"
)

// runSavedQueryCommand is `datatug query run --project <dir-or-registered-id>
// --query <id> [--env <envID>] [--var k=v]...` (Phase 1 plan, "the library is
// runnable knowledge"): loads a saved query by ID and runs it through the
// same policy-enforced secureread.Executor path datatug serve's endpoints
// use, respecting --as/--role/--group and the project's own policies/
// directory exactly like serve (resolveServeSession, cmd_serve.go, reused
// unchanged - not edited by this file).
func runSavedQueryCommand(cmd *cobra.Command, o queryOptions) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	stderr := cmd.ErrOrStderr()
	if !o.quiet {
		ctx = secureread.WithFederatedProgress(ctx, func(item dal.FederatedProgress) {
			_, _ = fmt.Fprintf(stderr, "query %s: %d rows %s\n", item.Phase, item.Rows, item.Database)
		})
	}

	projectDir, projStore, err := resolveQueryProject(o.project)
	if err != nil {
		return Exit(err.Error(), exitCodeUsage)
	}

	prepared, err := prepareSavedQuery(ctx, stderr, projectDir, projStore, o, nil, nil)
	if err != nil {
		return err
	}
	canonicalID, queryDef, parsed, bindings, source, variables, executor :=
		prepared.canonicalID, prepared.queryDef, prepared.parsed, prepared.bindings, prepared.source, prepared.variables, prepared.executor
	if queryDef.Type == datatug.QueryTypeTugQL && source.URL == "" && (o.format == "jsonl" || o.format == "csv") {
		streamed, streamErr := runStreamedSavedTugQL(ctx, cmd.OutOrStdout(), stderr, o, executor, queryDef, parsed, bindings, variables)
		if streamed {
			if streamErr != nil {
				return savedReadFailure(stderr, o, streamErr)
			}
			return nil
		}
	}

	result, err := prepared.run(ctx, stderr, projStore, projectDir, o)
	if err != nil {
		return err
	}

	if !o.quiet {
		writeSavedQueryLimitations(stderr, result.Limitations)
	}
	// provenance (live vs. fixtures/http/ snapshot, PR #204's "source: ..."
	// line and $provenance field): secureread.Result.Provenance is set only
	// for an HTTP-source query (S58 threaded pkg/httpsource's
	// dalgo2http.Provenance through RunStructured into Result - see
	// pkg/secureread/executor.go); every other backend leaves it nil, and
	// writeQueryRows/provenanceLine already treat nil as "nothing to report",
	// the same convention the ad-hoc --db http://... path uses.
	var provenance *queryProvenance
	if result.Provenance != nil {
		_, _ = fmt.Fprintln(stderr, provenanceLine(*result.Provenance))
		provenance = newQueryProvenance(*result.Provenance)
	}
	if o.sink != nil {
		if result.AnonymousRecordset != nil && source.Driver == api.DriverClickHouse {
			o.sink.describeAnonymousSaved(projectDir, canonicalID, queryDef, source, variables)
		} else {
			o.sink.describeSaved(ctx, projStore, projectDir, o, canonicalID, queryDef, bindings, variables, result)
		}
		if result.Provenance != nil {
			o.sink.meta.Provenance = resultProvenance(*result.Provenance)
		}
		if result.AnonymousRecordset != nil {
			o.sink.meta.Query.Parameters = clickHouseTypedParameters(variables)
			return o.sink.writeAnonymous(cmd.OutOrStdout(), result)
		}
		return o.sink.writeSecureRows(cmd.OutOrStdout(), result.Columns, result.Rows)
	}
	if result.AnonymousRecordset != nil {
		return writeAnonymousResult(cmd.OutOrStdout(), o.format, result)
	}
	if err := writeQueryRows(cmd.OutOrStdout(), o.format, result.Columns, secureRowsToQueryRows(result.Rows), provenance); err != nil {
		return Exit(err.Error(), 1)
	}
	return nil
}

// preparedSavedQuery is a query of the project made ready for the
// policy-enforced read path: its definition, its bound sources, its
// variables and the executor of the resolved session. `datatug query run`
// and the pipelines' `builtin:datatug/query` both run a query this way, so
// neither has a read path of its own.
type preparedSavedQuery struct {
	canonicalID string
	queryDef    *datatug.QueryDef
	parsed      dal.StructuredQuery
	bindings    map[string]databaseBinding
	source      resolvedQuerySource
	variables   map[string]any
	executor    *secureread.Executor
}

// prepareSavedQuery resolves the saved query o.query (or takes the inline
// definition, which is never stored), its sources and the session, and
// installs the project's labels. typedVariables, when not nil, are the
// variables as values; otherwise o.vars is parsed.
func prepareSavedQuery(ctx context.Context, stderr io.Writer, projectDir string, projStore datatug.ProjectStore, o queryOptions, inline *datatug.QueryDef, typedVariables map[string]any) (*preparedSavedQuery, error) {
	// o.query may be bare or folder-qualified (S97's one saved-query id
	// convention, matching `queries/applicable`/`get_query`/`exec/run_query`
	// server-side): resolved to the canonical, folder-qualified form before
	// LoadQuery ever sees it, so a bare id that matches more than one query
	// across folders is a clear usage error naming every candidate, not the
	// store's own raw "no such file or directory".
	canonicalID, queryDef := "", inline
	if inline == nil {
		var err error
		if canonicalID, err = api.ResolveQueryID(projectDir, o.query); err != nil {
			return nil, Exit(err.Error(), exitCodeUsage)
		}
		// Queries are loaded through the store's own query loader
		// (datatug-core v0.23.0+: fsQueriesStore.LoadQuery hydrates QueryDef.Text
		// from its "<id>.query.<type>" sidecar directly, the same load path
		// filestore.LoadProject's Queries tree now uses) - not by hand-reading
		// the sidecar file ourselves, and not through LoadProject's whole-project
		// walk, which would load every query in the project just to run one.
		if queryDef, err = projStore.LoadQuery(ctx, canonicalID); err != nil {
			return nil, Exit(fmt.Sprintf("load query %q: %v", canonicalID, err), exitCodeDatabase)
		}
	}
	// A context variable ({SneatUserPersonalSpaceID}, @SneatUserID) is bound
	// only by the DataTug web app for a signed-in user: refused here, before
	// any session, executor or connection exists, rather than run with an
	// empty value (backstage spec/features/my-data-project).
	if err := queryDef.RefuseContextVariables(); err != nil {
		return nil, Exit(err.Error(), exitCodeUsage)
	}

	variables, err := typedVariables, error(nil)
	if typedVariables == nil {
		if variables, err = accesspolicies.ParseVariables(o.vars); err != nil {
			return nil, Exit(err.Error(), exitCodeUsage)
		}
	}
	// A TugQL query is parsed and its databases bound once, here; every step
	// below reads these bindings.
	var parsed dal.StructuredQuery
	var bindings map[string]databaseBinding
	if queryDef.Type == datatug.QueryTypeTugQL {
		if parsed, bindings, err = federatedTugQLBindings(ctx, projStore, projectDir, o.env, queryDef); err != nil {
			return nil, savedQueryFailure(err)
		}
	}
	var source resolvedQuerySource
	if queryDef.Type == datatug.QueryTypeSQL || queryDef.Type == datatug.QueryTypeTugQL {
		source, err = savedQuerySourceForClickHouse(ctx, projStore, projectDir, o.env, queryDef, bindings)
		if err != nil {
			return nil, savedQueryFailure(err)
		}
		if source.Driver == api.DriverClickHouse && typedVariables == nil {
			variables, err = parseClickHouseVariables(o.vars)
			if err != nil {
				return nil, Exit(err.Error(), exitCodeUsage)
			}
		}
	}

	session, err := resolveServeSession(projectDir, serveFlags{projectDir: projectDir, as: o.as, roles: o.roles, groups: o.groups})
	if err != nil {
		return nil, Exit(err.Error(), exitCodeUsage)
	}
	if session.DatabaseProfile.PolicyFreeReads() && len(session.Policies) == 0 {
		_, _ = fmt.Fprintln(stderr, "access: running without access policies")
	}
	session.AllowOpaqueSQL = o.allowOpaqueSQL
	// Neither TugQL nor native SQL reads can mask, so every one of them is
	// checked against the project's sensitivity labels before any row is
	// read, for every principal.
	catalogs := map[string][]string{}
	if source.URL != "" {
		catalogs[source.URL] = []string{source.Catalog}
	}
	installProjectLabels(&session, projectDir, catalogs, stderr, false)
	// A federated query's leaves are checked against the labels of the project
	// source each database is bound to.
	if len(bindings) > 0 {
		installBindingLabels(&session, bindings, stderr, false)
	}
	executor := secureread.NewExecutor(session)
	// Lookup enrichment consumes keyed map rows. Refuse before the first leaf
	// query rather than manufacturing keys for anonymous ClickHouse results.
	if queryDef.Federation != nil && len(queryDef.Federation.Lookups) > 0 && (queryDef.Type == datatug.QueryTypeSQL || queryDef.Type == datatug.QueryTypeTugQL) {
		// A named-database federated query has no single catalog target. Use
		// the validated snapshot from exact-variable dispatch above; its leaves
		// still pass the executor's pre-I/O ClickHouse federation refusal.
		if source.Driver == api.DriverClickHouse {
			return nil, savedQueryFailure(fmt.Errorf("%w: ClickHouse anonymous recordsets do not support keyed lookup enrichment", dal.ErrNotSupported))
		}
	}
	return &preparedSavedQuery{canonicalID: canonicalID, queryDef: queryDef, parsed: parsed, bindings: bindings, source: source, variables: variables, executor: executor}, nil
}

// run reads the prepared query through the policy-enforced path and applies
// its lookups.
func (p *preparedSavedQuery) run(ctx context.Context, stderr io.Writer, projStore datatug.ProjectStore, projectDir string, o queryOptions) (secureread.Result, error) {
	queryDef, source, bindings, variables, executor := p.queryDef, p.source, p.bindings, p.variables, p.executor
	var result secureread.Result
	var err error
	switch queryDef.Type {
	case datatug.QueryTypeHTTP:
		// No label check: a label targets a catalog of the environment
		// (Target.Source is a catalog id), and an HTTP query reads the
		// project's own HTTP endpoints, which are no catalog, so no label can
		// name what it returns.
		result, err = runHTTPSavedQuery(ctx, executor, projectDir, queryDef, variables)
	case datatug.QueryTypeSQL:
		result, err = runSQLSavedQueryAtSource(ctx, executor, source.URL, queryDef, variables)
	case datatug.QueryTypeTugQL:
		if source.URL != "" {
			result, err = runTugQLSavedQueryAtSource(ctx, executor, source.URL, queryDef, variables)
		} else {
			result, err = runTugQLSavedQuery(ctx, executor, projStore, projectDir, o.env, queryDef, bindings, variables)
		}
	default:
		err = fmt.Errorf("query %q has type %q, which is not yet runnable through the policy-enforced path", o.query, queryDef.Type)
	}
	if err != nil {
		return secureread.Result{}, savedReadFailure(stderr, o, err)
	}
	if queryDef.Federation != nil && len(queryDef.Federation.Lookups) != 0 {
		result, err = applySavedQueryLookups(ctx, result, queryDef.Federation, stderr, o.quiet)
		if err != nil {
			return secureread.Result{}, savedQueryFailure(err)
		}
	}

	return result, nil
}

// resolveQueryProject resolves --project to a project directory and store:
// an existing directory is used as-is (filestore.NewSingleProjectStore,
// mirroring projectBaseCommand.initProjectCommand's own ProjectDir branch);
// anything else is looked up as a registered project ID in ~/.datatug.yaml
// (the same projectBaseCommand.initProjectCommand path `datatug scan`/
// `render`/etc. already use for --project/-p, reused directly rather than
// re-implemented here).
func resolveQueryProject(project string) (projectDir string, projStore datatug.ProjectStore, err error) {
	projectDir, _, projStore, err = resolveQueryProjectRef(project)
	return projectDir, projStore, err
}

// resolveQueryProjectRef is resolveQueryProject that also returns the
// project's ID.
func resolveQueryProjectRef(project string) (projectDir, projectID string, projStore datatug.ProjectStore, err error) {
	var v projectBaseCommand
	if info, statErr := os.Stat(project); statErr == nil && info.IsDir() {
		// A folder is used by its absolute path, so a relative --project names
		// the same project wherever the command runs from.
		if v.ProjectDir, err = absolutePath(project); err != nil {
			return "", "", nil, fmt.Errorf("--project %q: %w", project, err)
		}
	} else {
		v.ProjectName = project
	}
	if err := v.initProjectCommand(projectCommandOptions{projNameOrDirRequired: true}); err != nil {
		if errors.Is(err, ErrUnknownProjectName) {
			return "", "", nil, fmt.Errorf("--project %q is neither an existing directory nor a registered project ID", project)
		}
		return "", "", nil, err
	}
	if v.ProjectDir == "" {
		return "", "", nil, fmt.Errorf("--project %q resolved to no directory", project)
	}
	// This process has not installed the configured server session. A named
	// project must not silently fall back to the legacy source profile.
	if _, declared, err := secureread.LoadBoundSession(context.Background(), v.ProjectDir, secureread.BoundSessionOptions{}); declared || err != nil {
		return "", "", nil, secureread.ErrSourceBinding
	}
	return v.ProjectDir, projectSummaryID(v.ProjectDir, v.projectID), v.store.GetProjectStore(v.projectID), nil
}

// projectSummaryID is the ID a project records in its own summary file, so
// the project is the same one whether it is named by its registered ID or
// by its folder; fallback when the file names none.
func projectSummaryID(projectDir, fallback string) string {
	var summary struct {
		ID string `json:"id"`
	}
	data, err := os.ReadFile(filepath.Join(projectDir, storage.ProjectSummaryFileName))
	if err == nil && json.Unmarshal(data, &summary) == nil && summary.ID != "" {
		return summary.ID
	}
	return fallback
}

// resolveQueryEnvironment picks the environment a saved SQL/TugQL query runs
// against: envFlag (--env) if given, else the project's only environment -
// this is REQ-shaped as "the query targets or the project single
// environment" (datatug.QueryDefTarget carries no Environment field to read
// one from), erroring with the full candidate list when neither resolves
// unambiguously.
func resolveQueryEnvironment(ctx context.Context, projStore datatug.ProjectStore, envFlag string) (string, error) {
	if envFlag != "" {
		return envFlag, nil
	}
	envs, err := projStore.LoadEnvironments(ctx)
	if err != nil {
		return "", fmt.Errorf("load environments: %w", err)
	}
	switch len(envs) {
	case 0:
		return "", errors.New("project has no environments configured; pass --env")
	case 1:
		return envs[0].GetID(), nil
	default:
		return "", fmt.Errorf("project has %d environments (%s); pass --env to pick one", len(envs), strings.Join(envs.IDs(), ", "))
	}
}

// resolveQueryDatabase picks the database catalog a saved SQL/TugQL query
// runs against: the query's first declared target naming a Catalog, else
// the resolved environment's only database catalog, erroring with the full
// candidate list otherwise. envID is what --env was given, and a source string
// can be typed there: it is refused before the environment's catalogs are read,
// and each message shows it only when it is a plain name (see api.LookupError).
func resolveQueryDatabase(ctx context.Context, projStore datatug.ProjectStore, envID string, queryDef *datatug.QueryDef) (string, error) {
	for _, target := range queryDef.Targets {
		if target.Catalog != "" {
			return target.Catalog, nil
		}
	}
	// A source string typed where an environment ID belongs is not an ID: it is
	// refused before the environment is read, naming nothing of it. A plain name,
	// and an unknown nonplain name, still take the catalog path below.
	if isSourceString(envID) {
		return "", api.LookupError("load database catalogs for environment %q: an environment ID must be a plain name, not a source URL or a path", nil, envID)
	}
	catalogs, err := projStore.LoadEnvDbCatalogs(ctx, envID)
	if err != nil {
		return "", api.LookupError("load database catalogs for environment %q", err, envID)
	}
	switch len(catalogs) {
	case 0:
		return "", api.LookupError("environment %q has no database catalogs configured", nil, envID)
	case 1:
		return catalogs[0].GetID(), nil
	default:
		return "", fmt.Errorf("environment %q has %d database catalogs (%s); query %q does not declare which one to use (targets[].catalog)",
			dbcopy.SourceIDDisplay(envID), len(catalogs), strings.Join(catalogs.IDs(), ", "), queryDef.ID)
	}
}

// resolveQuerySourceURL turns environment+database into the pkg/dbcopy
// source URL secureread.Executor opens - the same shape
// pkg/api/source_resolver.go's resolveSourceURL builds for the server.
// Catalog path expansion (S58 finding 1: a catalog's Path may be
// "~"/"$HOME"-prefixed, project-relative, or already absolute - demo-
// project-1's real catalog data uses "~/datatug/dbs/chinook-local.sqlite",
// per the S45 dead-layout cleanup) goes through api.ResolveCatalogPath, the
// one shared helper this stream's own PR added so pkg/api's
// sourceURLFromCatalog and this function agree, instead of each carrying
// its own copy.
func resolveQuerySourceURL(ctx context.Context, projStore datatug.ProjectStore, projectDir, envID, database string) (string, error) {
	source, err := resolveQuerySource(ctx, projStore, projectDir, envID, database)
	return source.URL, err
}

// Driver is retained only after the catalog's source has passed the resolver's
// descriptor and environment-scheme checks. It is not an unchecked project label.
// URL retains an env:NAME reference: provider execution still validates the
// operator's current environment; this snapshot does not freeze its secret bytes.
type resolvedQuerySource struct {
	URL         string
	Driver      string
	Environment string
	Catalog     string
	// Target is the instance this source is, for rule selectors, named as
	// the project stores it (api.InstanceTarget), never as it was typed.
	Target policyscope.Target
}

func resolveQuerySource(ctx context.Context, projStore datatug.ProjectStore, projectDir, envID, database string) (resolvedQuerySource, error) {
	env, err := projStore.LoadEnvironment(ctx, envID)
	if err != nil {
		return resolvedQuerySource{}, api.LookupError("load environment %q", err, envID)
	}
	var lastErr error
	for _, server := range env.DbServers {
		if server == nil {
			continue
		}
		catalog, catErr := projStore.LoadEnvDbCatalog(ctx, envID, server.GetID(), database)
		if catErr != nil {
			lastErr = catErr
			continue
		}
		source, err := querySourceURLFromCatalog(catalog, projectDir)
		if err != nil {
			return resolvedQuerySource{}, err
		}
		return resolvedQuerySource{URL: source, Driver: catalog.Driver, Environment: envID, Catalog: database, Target: api.InstanceTarget(ctx, projStore, envID, database)}, nil
	}
	// database and envID are what the command was given, and a source string can
	// be typed where an ID belongs: see api.LookupError.
	if lastErr != nil {
		return resolvedQuerySource{}, api.LookupError("database %q not found in environment %q", lastErr, database, envID)
	}
	return resolvedQuerySource{}, api.LookupError("environment %q has no DB servers configured; cannot resolve database %q", nil, envID, database)
}

func querySourceURLFromCatalog(catalog datatug.DbCatalog, projectDir string) (string, error) {
	switch catalog.Driver {
	case "sqlite3", "sqlite":
		if catalog.Path == "" {
			return "", fmt.Errorf("catalog %q has no path configured for its sqlite driver", catalog.ID)
		}
		path, err := api.ResolveCatalogPath(projectDir, catalog.Path)
		if err != nil {
			return "", fmt.Errorf("catalog %q: %w", catalog.ID, err)
		}
		return api.LocalSQLiteSourceURL(path), nil
	case "ingitdb":
		if catalog.Path == "" {
			return "", fmt.Errorf("catalog %q has no path configured for its ingitdb driver", catalog.ID)
		}
		path, err := api.ResolveCatalogPath(projectDir, catalog.Path)
		if err != nil {
			return "", fmt.Errorf("catalog %q: %w", catalog.ID, err)
		}
		return dbcopy.LocalSourceURL("ingitdb", path), nil
	case "firestore", api.DriverPostgres, api.DriverMySQL, api.DriverOracle, api.DriverSQLServer, api.DriverCouchDB, api.DriverPostgREST, api.DriverLibSQL, api.DriverTypesense, api.DriverClickHouse:
		// The catalog's path is a connection descriptor that names an operator
		// environment variable; the source is a value pkg/api builds and validates,
		// never an endpoint or a credential held by the project.
		return api.ResolveCatalogSourceURL(catalog, projectDir)
	default:
		return "", fmt.Errorf("database driver %q is not supported for policy-enforced reads (want sqlite3, ingitdb, postgres, mysql, oracle, sqlserver, firestore, couchdb, postgrest, libsql or typesense)", catalog.Driver)
	}
}

// runSQLSavedQuery resolves the SQL query's environment+database, binds its
// declared parameters (see sqlQueryArgs) as real dal.QueryArg values, and
// runs it through Executor.RunNativeSQL, which passes them straight to the
// database/sql driver — an "@ParamName" placeholder in sqlText binds by
// name (dal-go/dalgo2sql v0.11.7+, see RunNativeSQL's doc comment).
func runSQLSavedQuery(ctx context.Context, executor *secureread.Executor, projStore datatug.ProjectStore, projectDir, envFlag string, queryDef *datatug.QueryDef, variables map[string]any) (secureread.Result, error) {
	sourceURL, err := resolveSQLOrTugQLSourceURL(ctx, projStore, projectDir, envFlag, queryDef)
	if err != nil {
		return secureread.Result{}, err
	}
	return runSQLSavedQueryAtSource(ctx, executor, sourceURL, queryDef, variables)
}

func runSQLSavedQueryAtSource(ctx context.Context, executor *secureread.Executor, sourceURL string, queryDef *datatug.QueryDef, variables map[string]any) (secureread.Result, error) {
	args, err := sqlQueryArgs(queryDef, variables)
	if err != nil {
		return secureread.Result{}, fmt.Errorf("query %q: %w", queryDef.ID, err)
	}
	return runNativeSQLCLI(executor, ctx, sourceURL, queryDef.Text, args...)
}

// runTugQLSavedQuery resolves the TugQL query's environment+database and runs
// it through Executor.RunTugQL, which resolves its "param:" nodes (and
// $currentUser) from variables the same way accesspolicies.Run always has.
//
// A query with bindings (federatedTugQLBindings) reads each bound source as its
// own secured leaf through Executor.RunFederatedTugQL.
func runTugQLSavedQuery(ctx context.Context, executor *secureread.Executor, projStore datatug.ProjectStore, projectDir, envFlag string, queryDef *datatug.QueryDef, bindings map[string]databaseBinding, variables map[string]any) (secureread.Result, error) {
	document, err := querybody.Structured(queryDef)
	if err != nil {
		return secureread.Result{}, err
	}
	if len(bindings) > 0 {
		return executor.RunFederatedTugQL(ctx, []byte(document), tugqlbind.URLs(bindings), variables)
	}
	sourceURL, err := resolveSQLOrTugQLSourceURL(ctx, projStore, projectDir, envFlag, queryDef)
	if err != nil {
		return secureread.Result{}, err
	}
	return runSavedTugQLCLI(executor, ctx, sourceURL, []byte(document), variables)
}

func runTugQLSavedQueryAtSource(ctx context.Context, executor *secureread.Executor, sourceURL string, queryDef *datatug.QueryDef, variables map[string]any) (secureread.Result, error) {
	document, err := querybody.Structured(queryDef)
	if err != nil {
		return secureread.Result{}, err
	}
	return runSavedTugQLCLI(executor, ctx, sourceURL, []byte(document), variables)
}

// federatedTugQLBindings parses a saved TugQL query and binds each database
// it reads (pkg/tugqlbind): the aliases a text body declares and the names its
// sources carry, subqueries included. A saved run binds once and passes the
// bindings to every step that needs them.
func federatedTugQLBindings(ctx context.Context, projStore datatug.ProjectStore, projectDir, envFlag string, queryDef *datatug.QueryDef) (dal.StructuredQuery, map[string]databaseBinding, error) {
	return tugqlbind.Saved(ctx, queryDef, savedBindingResolver(projStore, projectDir, envFlag))
}

// runStreamedSavedTugQL handles named-database federated queries only. The
// streaming contract keeps at most DALgo's bounded lookup batch in memory.
func runStreamedSavedTugQL(ctx context.Context, out, progress io.Writer, o queryOptions, executor *secureread.Executor, queryDef *datatug.QueryDef, parsed dal.StructuredQuery, bindings map[string]databaseBinding, variables map[string]any) (bool, error) {
	if len(bindings) == 0 {
		return false, nil
	}
	if !isBoundedFederatedRowShape(parsed) {
		return true, fmt.Errorf("streaming %s requires a direct single-source scan or one flat equality join without global ordering, aggregation, or subqueries; joins also require an explicit dimension scan with stable id orderBy and limit of 1..10000; use --format json for other shapes", o.format)
	}
	// The successful parse above already validated this explicit representation.
	document, _ := querybody.Structured(queryDef)
	stream, err := executor.StreamFederatedTugQL(ctx, []byte(document), tugqlbind.URLs(bindings), variables)
	if err != nil {
		return true, err
	}
	defer func() { _ = stream.Close() }()
	columns := explicitStreamColumns(stream.Query)
	if o.format == "csv" && len(columns) == 0 {
		return true, fmt.Errorf("streaming CSV requires deterministic explicit TugQL columns; use --format jsonl")
	}
	if federation := queryDef.Federation; federation != nil {
		for _, lookup := range federation.Lookups {
			columns = appendLookupColumns(columns, lookup)
		}
	}
	reader, err := streamSavedQueryLookups(ctx, stream.Reader, queryDef.Federation, progress, o.quiet)
	if err != nil {
		return true, err
	}
	if !o.quiet {
		writeSavedQueryLimitations(progress, stream.Limitations())
	}
	return true, writeStreamedRows(ctx, out, o.format, columns, reader)
}

// DALgo's row stream keeps the joined dimension in memory and reads the fact
// side incrementally for this shape. An explicit dimension scan limit caps the
// hash index at 10000 rows. This never adds or changes a query limit: callers
// choose that result semantics. Refuse generic fallback, which can collect
// the large fact side before the first output row.
func isBoundedFederatedRowShape(query dal.StructuredQuery) bool {
	if query.From() == nil || dal.HasAggregation(query) || dal.HasSubquery(query) || len(query.OrderBy()) != 0 {
		return false
	}
	if len(query.From().Joins()) == 0 {
		root, ok := query.From().Base().(dal.CollectionRef)
		return ok && root.Database() != "" && query.Where() == nil && len(query.Columns()) == 0 && query.Offset() == 0
	}
	if len(query.From().Joins()) != 1 {
		return false
	}
	join := query.From().Joins()[0]
	child := join.From()
	if child == nil {
		child = dal.From(join.RecordsetSource)
	}
	if child == nil || len(child.Joins()) != 0 || len(join.Algorithms()) != 0 {
		return false
	}
	root, rootOK := query.From().Base().(dal.CollectionRef)
	dimension, dimensionOK := child.Base().(dal.CollectionRef)
	if !rootOK || !dimensionOK || root.Database() == "" || dimension.Database() == "" {
		return false
	}
	if dimension.ScanLimit() < 1 || dimension.ScanLimit() > 10000 {
		return false
	}
	stableOrder := false
	for _, order := range dimension.ScanOrders() {
		if field, ok := order.Expression().(dal.FieldRef); ok && field.Name() == "id" {
			stableOrder = true
			break
		}
	}
	if !stableOrder {
		return false
	}
	rootAlias, dimensionAlias := root.Alias(), dimension.Alias()
	if rootAlias == "" {
		rootAlias = root.Name()
	}
	if dimensionAlias == "" {
		dimensionAlias = dimension.Name()
	}
	for _, condition := range join.On() {
		comparison, ok := condition.(dal.Comparison)
		if !ok || comparison.Operator != dal.Equal {
			continue
		}
		left, leftOK := comparison.Left.(dal.FieldRef)
		right, rightOK := comparison.Right.(dal.FieldRef)
		if leftOK && rightOK && ((left.Source() == rootAlias && right.Source() == dimensionAlias) || (left.Source() == dimensionAlias && right.Source() == rootAlias)) {
			return true
		}
	}
	return false
}

func explicitStreamColumns(query dal.StructuredQuery) []string {
	if len(query.Columns()) == 0 {
		return nil
	}
	columns := make([]string, 0, len(query.Columns()))
	for _, column := range query.Columns() {
		name := column.Alias
		if field, ok := column.Expression.(dal.FieldRef); ok && name == "" {
			name = field.Name()
		}
		if name == "" {
			return nil
		}
		columns = append(columns, name)
	}
	return columns
}

func writeStreamedRows(ctx context.Context, out io.Writer, format string, columns []string, reader dal.RecordsReader) error {
	if format == "csv" {
		if err := writeCSVHeader(out, columns); err != nil {
			return err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rec, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || (err == nil && rec == nil) {
			return nil
		}
		if err != nil {
			return err
		}
		data, err := condeval.ToMap(rec.Data())
		if err != nil {
			return err
		}
		if _, found := data[keyColumn]; found {
			return errReservedKeyField
		}
		row := queryRow{key: fmt.Sprint(rec.Key().ID), data: data}
		if format == "jsonl" {
			rowColumns := columns
			if len(rowColumns) == 0 {
				rowColumns = make([]string, 0, len(data))
				for name := range data {
					rowColumns = append(rowColumns, name)
				}
				sort.Strings(rowColumns)
			}
			if err := writeJSONRows(out, rowColumns, []queryRow{row}, false, nil); err != nil {
				return err
			}
		} else if err := writeCSVDataRow(out, columns, row); err != nil {
			return err
		}
	}
}

func resolveSQLOrTugQLSourceURL(ctx context.Context, projStore datatug.ProjectStore, projectDir, envFlag string, queryDef *datatug.QueryDef) (string, error) {
	source, err := resolveSQLOrTugQLSource(ctx, projStore, projectDir, envFlag, queryDef)
	return source.URL, err
}

func resolveSQLOrTugQLSource(ctx context.Context, projStore datatug.ProjectStore, projectDir, envFlag string, queryDef *datatug.QueryDef) (resolvedQuerySource, error) {
	envID, err := resolveQueryEnvironment(ctx, projStore, envFlag)
	if err != nil {
		return resolvedQuerySource{}, err
	}
	database, err := resolveQueryDatabase(ctx, projStore, envID, queryDef)
	if err != nil {
		return resolvedQuerySource{}, err
	}
	return resolveQuerySource(ctx, projStore, projectDir, envID, database)
}

// runHTTPSavedQuery runs an HTTP-type query through pkg/httpsource, which
// pkg/dbcopy.Parse's http(s):// scheme already opens as a dal.DB serving
// every HTTP QueryDef under projectDir/queries/** as one dalgo2http
// collection per query (Collection.Name = QueryDef.ID) -
// Executor.RunStructured then runs a structured query against it through
// the exact same access-policy path SQL/TugQL use; an HTTP query's
// parameters bind as literal WHERE-equality values (dal.WhereField),
// matching pkg/httpsource's own tests, not through the "variables" resolution
// TugQL's "param:" nodes use.
// runStructuredHTTPQuery calls executor.RunStructured; a package var so
// this package's own tests can substitute
// secureread.Executor.RunStructuredInsecureForTest (dal-go/dalgo2http
// v0.2.0's TEST-ONLY Collection.InsecureAllowLoopback) when a saved HTTP
// query's .query.http file has been rewritten to a loopback address for a
// deterministic live-failure test — see cmd_query_run_saved_test.go's
// breakHTTPQueryNetwork. Production code always runs with this default,
// which calls the real, https-only-enforcing RunStructured.
var runStructuredHTTPQuery = func(ctx context.Context, executor *secureread.Executor, sourceURL string, query dal.Query, variables map[string]any) (secureread.Result, error) {
	return executor.RunStructured(ctx, sourceURL, query, variables)
}

func runHTTPSavedQuery(ctx context.Context, executor *secureread.Executor, projectDir string, queryDef *datatug.QueryDef, variables map[string]any) (secureread.Result, error) {
	sourceURL := dbcopy.ProjectSourceURL(projectDir)
	var builder dal.IQueryBuilder = dal.NewQueryBuilder(dal.From(dal.NewRootCollectionRef(queryDef.ID, "")))
	var missing []string
	for _, p := range queryDef.Parameters {
		value, ok := variables[p.ID]
		if !ok {
			if p.IsRequired {
				missing = append(missing, p.ID)
			}
			continue
		}
		builder = builder.WhereField(p.ID, dal.Equal, value)
	}
	if len(missing) > 0 {
		return secureread.Result{}, fmt.Errorf("query %q: missing --var for required parameter(s): %s", queryDef.ID, strings.Join(missing, ", "))
	}
	// Same explicit opt-in as cmd_query.go's ad-hoc --db path: this command
	// predates pkg/httpsource.Open's fail-closed ModeLive default and is
	// documented, tested, offline-friendly terminal UX outside
	// api-contract.md's scope (only `datatug serve`'s exec/run_query is
	// bound by that appendix's mode:live|snapshot semantics). See Open's own
	// doc comment.
	ctx = httpsource.ContextWithDispatch(ctx, dalgo2http.ModeLiveThenSnapshot, false, 0)
	// The HTTP source is named by its query's id, which its labels target.
	return runStructuredHTTPQuery(ctx, executor.WithCatalog(sourceURL, queryDef.ID), sourceURL, builder.SelectColumns(), nil)
}

// sqlQueryArgs builds one dal.QueryArg{Name: p.ID, Value: variables[p.ID]}
// per declared parameter, in declaration order, for a real driver-level bind
// (see RunNativeSQL's doc comment) - the QueryDef's own declared parameters
// are the single source of truth for which "@name" placeholders sqlText is
// allowed to reference, exactly as before this switched from string
// substitution to real binding. A required parameter with no matching --var
// fails the same way bindSQLNamedParams's predecessor did.
func sqlQueryArgs(queryDef *datatug.QueryDef, variables map[string]any) ([]dal.QueryArg, error) {
	var missing []string
	args := make([]dal.QueryArg, 0, len(queryDef.Parameters))
	for _, p := range queryDef.Parameters {
		value, ok := variables[p.ID]
		if !ok {
			if p.IsRequired {
				missing = append(missing, p.ID)
			}
			continue
		}
		args = append(args, dal.QueryArg{Name: p.ID, Value: value})
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing --var for SQL parameter(s): %s", strings.Join(missing, ", "))
	}
	return args, nil
}

// secureRowsToQueryRows adapts secureread.Result's rows to query_output.go's
// queryRow shape (structurally identical: Key/key, Data/data) so
// writeQueryRows renders a saved-query result exactly like an ad-hoc one,
// with zero changes to query_output.go.
func secureRowsToQueryRows(rows []secureread.Row) []queryRow {
	out := make([]queryRow, len(rows))
	for i, r := range rows {
		out[i] = queryRow{key: r.Key, data: r.Data}
	}
	return out
}

// writeSavedQueryLimitations reports secureread.Result.Limitations on
// stderr, mirroring queryRunCommandAction's own accesspolicies.Line
// reporting for the ad-hoc path (REQ:limitation-visible: every applied
// limitation must be caller-visible, never silent).
func writeSavedQueryLimitations(w interface{ Write([]byte) (int, error) }, limitations []secureread.Limitation) {
	for _, lim := range limitations {
		switch lim.Kind {
		case secureread.LimitationPolicy, secureread.LimitationNativeSQL:
			_, _ = fmt.Fprintln(w, lim.Note)
		case secureread.LimitationRowsFiltered:
			_, _ = fmt.Fprintln(w, "access: rows filtered by policy")
		case secureread.LimitationHiddenColumns:
			_, _ = fmt.Fprintln(w, "access: hidden columns: "+strings.Join(lim.Columns, ", "))
		}
	}
}

// savedQueryFailure maps a saved-query run error to the CLI's standard exit
// codes (same convention queryFailure uses for the ad-hoc path).
// savedReadFailure is savedQueryFailure that reports a sensitivity-label
// refusal as the project read does: FIELD_PROTECTED, exit 5.
func savedReadFailure(stderr io.Writer, o queryOptions, err error) error {
	var protected *secureread.FieldProtectedError
	if errors.As(err, &protected) {
		return fieldProtectedFailure(stderr, o, &errFieldProtected{protected.Message})
	}
	return savedQueryFailure(err)
}

func savedQueryFailure(err error) error {
	// A datatug:// database target that did not resolve already carries its
	// exit code (not found, or a usage error).
	var coder ExitCoder
	switch {
	case errors.As(err, &coder):
		return err
	case errors.Is(err, secureread.ErrAccessDenied):
		return Exit(err.Error(), exitCodeAccessDenied)
	case errors.Is(err, secureread.ErrNoPrincipal), errors.Is(err, accesspolicies.ErrNoPolicies), errors.Is(err, accesspolicies.ErrInvalidQuery), errors.Is(err, secureread.ErrNativeSQLUnsupported), tugqlbind.IsError(err):
		return Exit(err.Error(), exitCodeUsage)
	default:
		return Exit(err.Error(), exitCodeDatabase)
	}
}
