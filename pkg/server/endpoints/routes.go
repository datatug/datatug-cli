package endpoints

import (
	"net/http"
	"strings"

	"github.com/datatug/datatug-cli/pkg/reconcileapi"
)

type router interface {
	HandlerFunc(method, path string, handler http.HandlerFunc)
}

// registerRoutes registers the route table with router, every route behind the request guard of
// caps (see RequestGuard): no route of the table is served any other way.
func registerRoutes(path string, router router, wrapper wrapper, writeOnly bool, caps Capabilities) {
	if router == nil {
		panic("router == nil")
	}
	registerRoutesOn(path, guardedRouter{router: router, guard: caps.RequestGuard()}, wrapper, writeOnly, caps)
}

// registerRoutesOn is the route table: the routes, as they are registered with router. It is
// called with the guarded router of registerRoutes, and with a bare one only by the test that
// holds the guard to serving every route as it is served without it.
func registerRoutesOn(path string, router router, wrapper wrapper, writeOnly bool, caps Capabilities) {
	path = strings.TrimRight(path, "/") + "/datatug"
	route(router, wrapper, http.MethodGet, path+"/ping", Ping)
	route(router, wrapper, http.MethodGet, path+"/agent-info", AgentInfo)
	if caps.Access != nil {
		route(router, wrapper, http.MethodPost, path+"/session/exchange", exchangeHandler(caps.Access))
	}
	route(router, wrapper, http.MethodPost, path+"/chat/interpret", refuseAgentRows(chatInterpretHandler))
	projectsRoutes(path, router, wrapper, writeOnly, caps)
	foldersRoutes(path, router, wrapper, caps)
	queriesRoutes(path, router, wrapper, writeOnly, caps)
	if !writeOnly {
		route(router, wrapper, http.MethodGet, path+"/meanings/catalog", projectMeaningsCatalogHandler)
		route(router, wrapper, http.MethodGet, path+"/meanings/discovery", projectMeaningDiscoveryHandler)
	}
	route(router, wrapper, http.MethodPost, path+"/meanings/change", requireWriteCapability(caps, projectMeaningChangeHandler))
	if !writeOnly {
		route(router, wrapper, http.MethodGet, path+"/projects/lifecycle/review", projectLifecycleReviewHandler)
		route(router, wrapper, http.MethodGet, path+"/projects/lifecycle/catalog", projectLifecycleCatalogHandler)
	}
	route(router, wrapper, http.MethodPost, path+"/projects/lifecycle/change", requireWriteCapability(caps, projectLifecycleChangeHandler))
	boardsRoutes(path, router, wrapper, writeOnly, caps)
	cardsRoutes(path, router, wrapper, writeOnly, caps)
	environmentsRoutes(path, router, wrapper, writeOnly, caps)
	dbServerRoutes(path, router, wrapper, writeOnly, caps)
	entitiesRoutes(path, router, wrapper, writeOnly, caps)
	recordsetsRoutes(path, router, wrapper, writeOnly, caps)
	executeRoutes(path, router, wrapper, writeOnly, caps)
	semanticRoutes(path, router, wrapper, writeOnly)
	executionRoutes(path, router, wrapper, writeOnly)
	incidentRoutes(path, router, wrapper, writeOnly, caps)
	detectiveRoutes(path, router, wrapper, writeOnly, caps)
	sessionContextRoutes(path, router, wrapper, writeOnly, caps)
	resultsRoutes(path, router, wrapper, writeOnly)
	pipelinesRoutes(path, router, wrapper, writeOnly, caps)
}

func incidentRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/incidents", incidentListHandler)
		// httprouter cannot mix literal and parameter children at the same path
		// segment. Keep the public /search and /events collection paths by
		// dispatching their reserved values before treating :id as an incident.
		route(router, wrap, http.MethodGet, path+"/incidents/:id", incidentReadDispatch)
		route(router, wrap, http.MethodPost, path+"/incidents/:id", incidentSearchDispatch)
		route(router, wrap, http.MethodGet, path+"/incidents/:id/events", incidentEventsHandler)
		route(router, wrap, http.MethodGet, path+"/incidents/:id/similar", incidentSimilarHandler)
	}
	route(router, wrap, http.MethodPost, path+"/incidents", requireWriteCapability(caps, incidentCreateHandler))
	route(router, wrap, http.MethodPost, path+"/incidents/:id/events", requireWriteCapability(caps, incidentAppendHandler))
	route(router, wrap, http.MethodPost, path+"/incidents/:id/merge", requireWriteCapability(caps, incidentMergeHandler))
}

func executionRoutes(path string, router router, wrap wrapper, writeOnly bool) {
	if writeOnly {
		return
	}
	route(router, wrap, http.MethodGet, path+"/executions", executionsListHandler)
	route(router, wrap, http.MethodGet, path+"/executions/:id", executionShowHandler)
	route(router, wrap, http.MethodGet, path+"/executions/:id/snapshot", refuseAgentRows(executionSnapshotHandler))
	route(router, wrap, http.MethodPost, path+"/executions/series", executionSeriesHandler)
}

// semanticRoutes registers the core-investigation-loop semantic endpoints
// (plan tasks 5, 7 and 12): column resolution, related lookups and their
// row execution, and applicable-queries matching. All four are reads (POST
// is used for related/related-rows/applicable so semantic values are never
// copied into URLs — api-contract.md "Endpoint table"); none is registered
// in RegisterWriteOnlyHandlers mode, and none needs the write-capability
// gate — they read project metadata and policy-enforced rows, never write
// project files.
func semanticRoutes(path string, router router, wrap wrapper, writeOnly bool) {
	if writeOnly {
		return
	}
	route(router, wrap, http.MethodGet, path+"/semantic/columns", semanticColumnsHandler)
	route(router, wrap, http.MethodPost, path+"/semantic/related", semanticRelatedHandler)
	route(router, wrap, http.MethodPost, path+"/semantic/related/rows", refuseAgentRows(semanticRelatedRowsHandler))
	route(router, wrap, http.MethodPost, path+"/queries/applicable", semanticApplicableHandler)
	// records/lookup: one record by the typed values of its declared primary key (POST, so a
	// key is never copied into a URL or an access log), read through the same policy path.
	route(router, wrap, http.MethodPost, path+"/records/lookup", refuseAgentRows(recordsLookupHandler))
	// records/schema: the live schema of one table of a registered, not scanned source.
	route(router, wrap, http.MethodPost, path+"/records/schema", recordsSchemaHandler)
	// Meaning Graph sensitivity (backstage spec features/meaning-sensitivity): describe, find,
	// a masked table read, and the label document's list and change routes.
	route(router, wrap, http.MethodPost, path+"/meanings/describe", meaningsDescribeHandler)
	route(router, wrap, http.MethodPost, path+"/meanings/find", meaningsFindHandler)
	route(router, wrap, http.MethodPost, path+"/records/read", recordsReadHandler)
	route(router, wrap, http.MethodPost, path+"/meanings/labels", meaningsLabelsHandler)
	route(router, wrap, http.MethodPost, path+"/meanings/labels/change", meaningsLabelsChangeHandler)
}

// foldersRoutes: both routes mutate the project's query-folder tree and are
// gated by requireWriteCapability (api-contract.md "Security and errors").
func foldersRoutes(path string, router router, wrap wrapper, caps Capabilities) {
	route(router, wrap, http.MethodPut, path+"/folders/create_folder", requireWriteCapability(caps, createFolder))
	route(router, wrap, http.MethodPut, path+"/queries/create_folder", requireWriteCapability(caps, createQueryFolder))
	route(router, wrap, http.MethodDelete, path+"/folders/delete_folder", requireWriteCapability(caps, rejectUnreviewedProjectLifecycle))
}

func queriesRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/queries/all_queries", getQueriesHandler)
		route(router, wrap, http.MethodGet, path+"/queries/get_query", getQueryHandler)
		route(router, wrap, http.MethodGet, path+"/queries/query_revision", getProjectQueryRevisionHandler)
	}
	route(router, wrap, http.MethodPost, path+"/queries/save_query", refuseAgentQueryWrites(requireWriteCapability(caps, saveProjectQueryHandler)))
	route(router, wrap, http.MethodPost, path+"/queries/create_query", refuseAgentQueryWrites(requireWriteCapability(caps, createQuery)))
	route(router, wrap, http.MethodPut, path+"/queries/update_query", refuseAgentQueryWrites(requireWriteCapability(caps, updateQuery)))
	route(router, wrap, http.MethodDelete, path+"/queries/delete_query", refuseAgentQueryWrites(requireWriteCapability(caps, rejectUnreviewedProjectLifecycle)))
	// queries/capture: "Save as project query" (Phase 2 task 2). Behind the
	// process write capability here, then authorized for the serving
	// principal inside the handler (api.AuthorizeProjectQueryWrite).
	route(router, wrap, http.MethodPost, path+"/queries/capture", requireWriteCapability(caps, captureQueryHandler))
}

func boardsRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/boards/all_boards", getBoards)
		route(router, wrap, http.MethodGet, path+"/boards/board", getBoard)
	}
	route(router, wrap, http.MethodPost, path+"/boards/create_board", requireWriteCapability(caps, createBoard))
	route(router, wrap, http.MethodPut, path+"/boards/save_board", requireWriteCapability(caps, saveBoard))
	route(router, wrap, http.MethodDelete, path+"/boards/delete_board", requireWriteCapability(caps, rejectUnreviewedProjectLifecycle))
}

func cardsRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/cards/all_cards", getCards)
		route(router, wrap, http.MethodGet, path+"/cards/card", getCard)
	}
	route(router, wrap, http.MethodPost, path+"/cards/create_card", requireWriteCapability(caps, createCard))
	route(router, wrap, http.MethodPut, path+"/cards/save_card", requireWriteCapability(caps, saveCard))
	route(router, wrap, http.MethodDelete, path+"/cards/delete_card", requireWriteCapability(caps, rejectUnreviewedProjectLifecycle))
}

func projectsRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/projects/registry", getLocalProjectRegistry)
		route(router, wrap, http.MethodGet, path+"/projects/projects_summary", getProjects)
		route(router, wrap, http.MethodGet, path+"/projects/project_summary", getProjectSummary)
		route(router, wrap, http.MethodGet, path+"/projects/project_full", getProjectFull)
		route(router, wrap, http.MethodGet, path+"/projects/capabilities", projectCapabilitiesHandler)
		route(router, wrap, http.MethodGet, path+"/projects/item_tags", getProjectItemTags)
		route(router, wrap, http.MethodGet, path+"/projects/connection_catalog", projectConnectionCatalogHandler)
		route(router, wrap, http.MethodGet, path+"/projects/branches", projectBranchesHandler)
	}
	route(router, wrap, http.MethodPut, path+"/projects/item_tags", requireWriteCapability(caps, saveProjectItemTags))
	projectEndpoints := ProjectAgentEndpoints{}
	route(router, wrap, http.MethodPost, path+"/projects/create_project", requireWriteCapability(caps, projectEndpoints.createProject))
	route(router, wrap, http.MethodPost, path+"/projects/archive_project", requireWriteCapability(caps, archiveLocalProject))
	route(router, wrap, http.MethodDelete, path+"/projects/delete_project", requireWriteCapability(caps, rejectUnreviewedProjectLifecycle))
}

func environmentsRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	route(router, wrap, http.MethodPost, path+"/connections/create_public_ovdb", requireWriteCapability(caps, createPublicOVDBConnectionHandler))
	route(router, wrap, http.MethodPost, path+"/environment/create_environment", requireWriteCapability(caps, createEnvironmentHandler))
	route(router, wrap, http.MethodPost, path+"/environments/save_order", requireWriteCapability(caps, saveEnvironmentOrderHandler))
	route(router, wrap, http.MethodPost, path+"/environments/operation_status", environmentOperationStatusHandler)

	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/connections/public_ovdb_state", publicOVDBConnectionStateHandler)
		route(router, wrap, http.MethodGet, path+"/environments/all_environments", getEnvironments)
		route(router, wrap, http.MethodGet, path+"/environments/state", environmentStateHandler)
		route(router, wrap, http.MethodGet, path+"/environment-summary", getEnvironmentSummary)
		// catalog-tables: Task 17 item A.2 (S121) — see
		// getCatalogTablesHandler/api.CatalogTables's own doc comments.
		route(router, wrap, http.MethodGet, path+"/catalog-tables", getCatalogTablesHandler)
	}
}

func dbServerRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/dbserver-summary", getDbServerSummary)
		route(router, wrap, http.MethodGet, path+"/dbservers/all_dbservers", getProjectDbServers)
		route(router, wrap, http.MethodGet, path+"/dbservers/discovery", projectDbServerDiscoveryHandler)
		route(router, wrap, http.MethodGet, path+"/dbserver-databases", requireLiveConnections(caps, getServerDatabases))
	}
	route(router, wrap, http.MethodPost, path+"/dbserver-add", requireWriteCapability(caps, addDbServer))
	route(router, wrap, http.MethodDelete, path+"/dbserver-delete", requireWriteCapability(caps, rejectUnreviewedProjectLifecycle))
}

func entitiesRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/entities/all_entities", getEntities)
		route(router, wrap, http.MethodGet, path+"/entities/entity", getEntity)
	}
	route(router, wrap, http.MethodPost, path+"/entities/create_entity", requireWriteCapability(caps, createEntity))
	route(router, wrap, http.MethodPut, path+"/entities/save_entity", requireWriteCapability(caps, saveEntity))
	route(router, wrap, http.MethodDelete, path+"/entities/delete_entity", requireWriteCapability(caps, rejectUnreviewedProjectLifecycle))
}

func recordsetsRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodGet, path+"/recordsets/recordsets_summary", getRecordsetsSummary)
		route(router, wrap, http.MethodGet, path+"/recordsets/recordset_definition", getRecordsetDefinition)
		route(router, wrap, http.MethodGet, path+"/recordsets/recordset_data", refuseAgentRows(getRecordsetData))
	}
	route(router, wrap, http.MethodPost, path+"/recordsets/recordset_add_rows", requireWriteCapability(caps, addRowsToRecordset))
	route(router, wrap, http.MethodPut, path+"/recordsets/recordset_update_rows", requireWriteCapability(caps, updateRowsInRecordset))
	route(router, wrap, http.MethodDelete, path+"/recordsets/recordset_delete_rows", requireWriteCapability(caps, deleteRowsFromRecordset))
}

// executeRoutes: exec/execute_commands and exec/select are Task 12's
// "keep-as-is legacy, delegate to the same authorized executor" routes —
// see the PR body's inventory. Both already run every command through
// pkg/api.SecureExecutor (the same policy-enforced secureread.Executor
// exec/run_query now uses too), and neither writes a project file (native
// SQL execution is pinned read-only at the SQLite engine level — see
// secureread.openReadOnlySQLite), so neither needs requireWriteCapability.
// exec/run_query is this stream's rewritten normative-transport endpoint
// (exec_run_query.go).
//
// exec/select's response (api.QueryResultResponse) is "keep-as-is" only in
// that it stays {columns, rows} for existing consumers; S101 (Fix 2)
// additively extended it with the same `limitations`/`provenance` fields
// exec/run_query's apicontract.Result carries — `provenance.executionProfile`
// is "protected" for a `from=` structured read and "opaque-privileged" for a
// `sql=` native-SQL one, populated from the same secureread.Result a
// structured/native execution already produces (see resultToResponse in
// pkg/api/query_result.go). S101 (Fix 1) also made `from`'s policy matching
// schema-aware: a schema-qualified physical name (e.g. sqlite3's
// "main.Customer") is matched against a policy `path` the same way a bare
// name is, by stripping the resolved source's own default schema at
// query-construction time (see pkg/api.PolicyCollectionName) — a non-default
// schema is never stripped and keeps its own distinct policy identity.
func executeRoutes(path string, router router, wrap wrapper, writeOnly bool, caps Capabilities) {
	if !writeOnly {
		route(router, wrap, http.MethodPost, path+"/exec/execute_commands", refuseAgentRows(executeCommandsHandler))
		route(router, wrap, http.MethodGet, path+"/exec/select", refuseAgentRows(executeSelectHandler))
		route(router, wrap, http.MethodPost, path+"/exec/run_query", runQueryHandler)
		route(router, wrap, http.MethodPost, path+"/compare", compareHandler(caps))
		route(router, wrap, http.MethodPost, path+reconcileapi.Path, reconcileHandler)
		route(router, wrap, http.MethodGet, path+"/compare/rows", refuseAgentRows(compareRowsHandler))
	}
}
