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
	newPipelinesAPI(t, Capabilities{AllowWrites: true})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, StopPipelineRuns(ctx))
}
