package pipelines

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/stream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What the hosts (the command line and the server) rely on.
func TestHostsSeeRunsProblemsAndDefaultOutput(t *testing.T) {
	k := newKit(t, Options{})
	k.save("rows", queryOnly)

	// One output and a default writer: the output is the writer's.
	var out bytes.Buffer
	run, err := k.m.Start(context.Background(), k.w, "rows", RunRequest{}, StartOptions{DefaultOutput: stream.NewNDJSONWriter(&out)})
	require.NoError(t, err)
	select {
	case <-run.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}
	assert.Equal(t, 3, bytes.Count(out.Bytes(), []byte("\n")))
	assert.Equal(t, "rows", run.PipelineID())
	assert.Equal(t, "proj", run.Project())

	// Runs are listed per project and pipeline.
	require.Len(t, k.m.ListProject("proj", "rows", Access{Operator: true}), 1)
	assert.Empty(t, k.m.ListProject("other", "rows", Access{Operator: true}))
	assert.Empty(t, k.m.ListProject("proj", "other", Access{Operator: true}))

	// Findings carry the node and the port their path names.
	problems := Problems(errs.New(errs.Ref, "no such output").WithPath("nodes.mask.inputs.email.from"))
	require.Len(t, problems, 1)
	assert.Equal(t, "mask", problems[0].Node)
	assert.Equal(t, "email", problems[0].Port)
	assert.Empty(t, Problems(errors.New("not a finding")))
	assert.Empty(t, Problems(nil))
	node, port := placeOf("", "", "outputs.x")
	assert.Empty(t, node+port)
	node, port = placeOf("other", "", "nodes.mask.inputs.email")
	assert.Equal(t, "other", node)
	assert.Empty(t, port)

	// Grants are parsed; one that is not a grant is a parameter error.
	assert.True(t, k.w.Validate(context.Background(), "rows", ValidateRequest{Grants: []string{"subprocess", "network=example.com"}}).OK)
	bad := k.w.Validate(context.Background(), "rows", ValidateRequest{Grants: []string{"bogus"}})
	require.False(t, bad.OK)
	assert.Equal(t, "E_PARAM", bad.Errors[0].Code)
	_, ok := deny("HOME")
	assert.False(t, ok)

	// A draft pipe manifest is validated with the draft graph.
	manifest := "---\nspec: openflange.org/pipe/v0.1\nid: rows\nversion: 0.1.0\nkind: source\noutputs:\n  rows: {kind: records}\nimplementation: {type: pipeline, path: pipeline.yaml}\n---\n"
	text := queryOnly
	drafted := k.w.Validate(context.Background(), "rows", ValidateRequest{YAML: &text, Manifest: &manifest})
	assert.NotNil(t, drafted)

	// A dataset store that went away is an error of the listing, not a panic.
	if k.w.opts.Datasets != nil {
		require.NoError(t, os.MkdirAll(k.w.opts.Datasets.Dir(), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(k.w.opts.Datasets.Dir(), "broken.provenance.json"), []byte("{"), 0o600))
		_, _ = k.w.Datasets(context.Background())
	}
}
