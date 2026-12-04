package pipelines

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The pipes `lowercase` and `mask-email` under testdata/email are the files
// of openflange-go/examples/email, unchanged: they run inside DataTug as they are.
func TestEmailExamplePipesRunUnchanged(t *testing.T) {
	k := newKit(t, Options{})
	saved := k.save("emails", emailPipeline)
	require.True(t, saved.Validation.OK, "%+v", saved.Validation.Errors)
	run, status := k.run("emails", RunRequest{})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	assert.False(t, status.PartialOutput)

	masked, err := run.Preview("mask", DirectionOutputs, "email")
	require.NoError(t, err)
	assert.Equal(t, []string{`"a***e@example.com"`, `"b*b@example.com"`}, strs(masked))
	assert.Equal(t, "mask.outputs.email", masked.From)
	assert.True(t, masked.Complete)
	assert.False(t, masked.Truncated)
	assert.Equal(t, []PreviewColumn{{Name: "value", Type: "string"}}, masked.Columns)

	invalid, err := run.Preview("", DirectionOutputs, "invalid")
	require.NoError(t, err)
	assert.Equal(t, []string{`{"value":"not-an-address","reason":"expected exactly one @"}`}, strs(invalid))
	assert.Equal(t, []string{"mask.outputs.rejected"}, invalid.Producers)

	rejected, err := run.Preview("valid", DirectionOutputs, "rejected")
	require.NoError(t, err)
	assert.Equal(t, []string{`{"id":3,"email":"not-an-address","name":"Carol"}`}, strs(rejected))
	assert.Equal(t, []PreviewColumn{{Name: "id", Type: "number"}, {Name: "email", Type: "string"}, {Name: "name", Type: "string"}}, rejected.Columns)

	in, err := run.Preview("lowercase", DirectionInputs, "text")
	require.NoError(t, err)
	assert.Equal(t, []string{`"Alice@Example.COM"`, `"BOB@example.com"`, `"not-an-address"`}, strs(in))
	assert.Equal(t, "emails.outputs.out", in.From)

	byID := map[string]NodeStatus{}
	for _, node := range status.Nodes {
		byID[node.ID] = node
	}
	assert.Equal(t, int64(3), byID["customers"].RecordsOut)
	assert.Equal(t, int64(3), byID["mask"].RecordsIn)
	assert.Equal(t, int64(2), byID["mask"].Outputs["email"].Records)
	assert.Equal(t, "builtin", byID["customers"].Adapter)
	assert.Equal(t, int64(2), status.Outputs["valid"].Records)

	tests, err := k.w.TestPipes(context.Background(), "", nil, nil)
	require.NoError(t, err)
	assert.Zero(t, tests.Failed, "%+v", tests.Results)
	assert.Positive(t, tests.Passed)
}
