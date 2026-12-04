package endpoints

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A validation over HTTP needs no write capability: it fetches nothing.
func TestPipelinesAPI_ValidationFetchesNothing(t *testing.T) {
	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.NotFound(w, nil)
	}))
	defer remote.Close()
	api := newPipelinesAPI(t, Capabilities{})
	draft := map[string]any{"yaml": "spec: openflange.org/pipeline/v0.1\nnodes:\n  r: {pipe: \"" + remote.URL + "/pipes/remote\"}\n"}
	validation := into[pipelines.Validation](t, api.call(http.MethodPost, "/pipelines/x/validate", draft), http.StatusOK)
	assert.False(t, validation.OK)
	assert.Zero(t, hits.Load())
}

// The runs of a server have a time limit, and stop with the server.
func TestPipelineRunsOfAServer(t *testing.T) {
	assert.Equal(t, serverRunTimeout, pipelineRuns.RunTimeout)
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	into[pipelines.TestResult](t, api.call(http.MethodPost, "/pipes/test?id=lowercase", nil), http.StatusOK)
	// Tests are tracked like runs: at most a few at once, none after the
	// server began to stop.
	for range pipelines.MaxActiveTests {
		_, done, err := pipelineRuns.Track(context.Background())
		require.NoError(t, err)
		defer done()
	}
	refused(t, api.call(http.MethodPost, "/pipes/test?id=lowercase", nil), http.StatusTooManyRequests, "TOO_MANY_RUNS")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	assert.Error(t, StopPipelineRuns(ctx), "it waits for the tests in progress")
	refused(t, api.call(http.MethodPost, "/pipes/test?id=lowercase", nil), http.StatusBadRequest, "INVALID_REQUEST")
}

// N3: a run is read under the session that started it; another session
// neither lists it nor reads its status, previews or logs, nor cancels it.
func TestPipelinesAPI_RunsBelongToTheirSession(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	api.save("copy", "spec: openflange.org/pipeline/v0.1\nnodes:\n  m: {pipe: std:map, inputs: {in: {from: inputs.items}}, parameters: {expr: item}}\noutputs:\n  items: {from: m.outputs.out}\n")
	status := api.run("copy", map[string]any{"inputs": map[string]any{"items": []any{"row"}}})
	require.Equal(t, pipelines.StateCompleted, status.State)
	runPath := "/pipelines/copy/runs/" + status.RunID
	for _, path := range []string{runPath, runPath + "/preview?port=items", runPath + "/logs"} {
		assert.Equal(t, http.StatusOK, api.call(http.MethodGet, path, nil).Code, path)
	}
	listed := into[pipelineRunsResponse](t, api.call(http.MethodGet, "/pipelines/copy/runs", nil), http.StatusOK)
	require.Len(t, listed.Runs, 1)

	api.scope = configureSemanticSession(t, api.dir, api.project, "bob", []string{"support"})
	for _, path := range []string{runPath, runPath + "/preview?port=items", runPath + "/logs"} {
		refused(t, api.call(http.MethodGet, path, nil), http.StatusNotFound, "NOT_FOUND")
	}
	refused(t, api.call(http.MethodDelete, runPath, nil), http.StatusNotFound, "NOT_FOUND")
	listed = into[pipelineRunsResponse](t, api.call(http.MethodGet, "/pipelines/copy/runs", nil), http.StatusOK)
	assert.Empty(t, listed.Runs)
}
