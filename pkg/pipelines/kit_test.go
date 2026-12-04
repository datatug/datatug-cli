package pipelines

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/stretchr/testify/require"
)

const emailPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers}
  emails:
    pipe: std:map
    inputs: {in: {from: customers.outputs.records}}
    parameters: {expr: 'item["email"]'}
  lowercase:
    pipe: ../../pipes/lowercase
    inputs: {text: {from: emails.outputs.out}}
  mask:
    pipe: ./pipes/mask-email
    inputs: {email: {from: lowercase.outputs.text}}
  valid:
    pipe: std:filter
    inputs: {in: {from: customers.outputs.records}}
    parameters: {expr: '"@" in item["email"]'}
outputs:
  masked: {from: mask.outputs.email}
  invalid: {from: mask.outputs.rejected}
  rejected: {from: valid.outputs.rejected}
  valid: {from: valid.outputs.out}
`

var customerRows = []map[string]any{
	{"id": int64(1), "email": "Alice@Example.COM", "name": "Alice"},
	{"id": int64(2), "email": "BOB@example.com", "name": "Bob"},
	{"id": int64(3), "email": "not-an-address", "name": "Carol"},
}

// fakeQueries is a QueryRunner over fixed rows.
func fakeQueries(rows []map[string]any, result QueryResult, err error) QueryRunner {
	return QueryRunnerFunc(func(_ context.Context, req QueryRequest, emit func([]string, []map[string]any) error) (QueryResult, error) {
		if err != nil {
			return QueryResult{}, err
		}
		if result.QueryID == "" {
			result.QueryID = req.QueryID
		}
		for _, row := range rows {
			if emitErr := emit([]string{"id", "email", "name"}, []map[string]any{row}); emitErr != nil {
				return result, emitErr
			}
		}
		return result, nil
	})
}

type kit struct {
	t   *testing.T
	dir string
	w   *Workspace
	m   *Manager
}

// newKit creates a project with the email example pipes and opens it.
func newKit(t *testing.T, o Options) *kit {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "proj")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "email"))))
	if o.Queries == nil && o.QueriesUnavailable == "" {
		o.Queries = fakeQueries(customerRows, QueryResult{Environment: "dev", Connection: "crm"}, nil)
	}
	if o.Datasets == nil && o.DatasetsUnavailable == "" && pipedatasets.Available() {
		store, err := pipedatasets.Open(t.TempDir(), "proj")
		require.NoError(t, err)
		o.Datasets = store
	}
	if o.Access == (Access{}) {
		o.Access = Access{Operator: true}
	}
	if o.CacheDir == "" {
		o.CacheDir = t.TempDir()
	}
	k := &kit{t: t, dir: dir, m: NewManager()}
	k.open(o)
	return k
}

func (k *kit) open(o Options) {
	k.t.Helper()
	w, err := Open(Project{ID: "proj", Dir: k.dir, Store: filestore.NewProjectStore("proj", k.dir)}, o)
	require.NoError(k.t, err)
	k.w = w
}

func (k *kit) save(id, yamlText string) *Pipeline {
	k.t.Helper()
	p, err := k.w.SavePipeline(context.Background(), id, SavePipelineRequest{YAML: &yamlText, Draft: true})
	require.NoError(k.t, err)
	return p
}

// run starts a pipeline and waits for it to end.
func (k *kit) run(id string, req RunRequest) (*Run, RunStatus) {
	k.t.Helper()
	run, err := k.m.Start(context.Background(), k.w, id, req, StartOptions{})
	require.NoError(k.t, err)
	select {
	case <-run.Done():
	case <-time.After(30 * time.Second):
		k.t.Fatal("the run did not end")
	}
	return run, run.Status()
}

func strs(p *Preview) []string {
	out := make([]string, 0, len(p.Items))
	for _, item := range p.Items {
		out = append(out, string(item))
	}
	return out
}

// rawItems is a list of JSON items for an input of a run.
func rawItems(items ...string) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		out = append(out, json.RawMessage(item))
	}
	return out
}
