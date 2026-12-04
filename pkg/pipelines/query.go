package pipelines

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

// DefaultQueryRows and MaxQueryRows bound the rows `builtin:datatug/query`
// emits; they are the default and the maximum of its `limit` parameter.
const (
	DefaultQueryRows = 100_000
	MaxQueryRows     = 1_000_000
)

// Query kinds of a QueryRequest and of a recorded source.
const (
	QueryKindSaved = "query"
	QueryKindSQL   = "sql"
	QueryKindTugQL = "tugql"
)

// QueryRequest is one read of `builtin:datatug/query`.
type QueryRequest struct {
	// Node is the pipeline node that asks.
	Node string
	// Exactly one of QueryID (a saved query), SQL and TugQL (inline text) is set.
	QueryID string
	SQL     string
	TugQL   string
	// Environment and Database name the project environment and catalog by
	// their ids; either may be empty where the host can resolve it.
	Environment string
	Database    string
	Variables   map[string]any
	// Limit is the most rows the node emits (1..MaxQueryRows).
	Limit int
}

// Kind is the kind of the request.
func (r QueryRequest) Kind() string {
	switch {
	case r.SQL != "":
		return QueryKindSQL
	case r.TugQL != "":
		return QueryKindTugQL
	}
	return QueryKindSaved
}

// QueryResult is what a QueryRunner reports once the rows are emitted. It
// names things by their project ids and never holds a credential or a URL.
type QueryResult struct {
	// QueryID is the canonical id of the saved query that ran.
	QueryID     string
	Environment string
	// Connection is the id of the project database the query ran against.
	Connection string
	// Limitations are the policy effects the caller must be told about.
	Limitations []string
	// Truncated is true when the source had more rows than were emitted.
	Truncated bool
}

// QueryRunner runs a query of the project through the host's own
// policy-enforced read path (pkg/secureread) and hands the rows to emit, in
// order, in as many calls as the host's executor allows. The CLI and the
// server each provide theirs; the pipelines package opens no connection.
type QueryRunner interface {
	RunQuery(ctx context.Context, req QueryRequest, emit func(columns []string, rows []map[string]any) error) (QueryResult, error)
}

// QueryRunnerFunc adapts a function to QueryRunner.
type QueryRunnerFunc func(ctx context.Context, req QueryRequest, emit func(columns []string, rows []map[string]any) error) (QueryResult, error)

// RunQuery implements QueryRunner.
func (f QueryRunnerFunc) RunQuery(ctx context.Context, req QueryRequest, emit func(columns []string, rows []map[string]any) error) (QueryResult, error) {
	return f(ctx, req, emit)
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256-" + hex.EncodeToString(sum[:])
}
