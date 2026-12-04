package pipelines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/runner"
	"github.com/openflange/openflange-go/stream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const queryOnly = `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers}
outputs:
  rows: {from: customers.outputs.records}
`

func TestRunIsCancelledMidStream(t *testing.T) {
	started := make(chan struct{})
	k := newKit(t, Options{Queries: QueryRunnerFunc(func(ctx context.Context, _ QueryRequest, emit func([]string, []map[string]any) error) (QueryResult, error) {
		if err := emit([]string{"id"}, []map[string]any{{"id": 1}}); err != nil {
			return QueryResult{}, err
		}
		close(started)
		<-ctx.Done()
		return QueryResult{}, ctx.Err()
	})})
	k.save("slow", queryOnly)
	run, err := k.m.Start(ctx, k.w, "slow", RunRequest{}, StartOptions{})
	require.NoError(t, err)
	<-started
	first := run.Status()
	assert.Equal(t, StateRunning, first.State)
	assert.False(t, first.Terminal())
	assert.Nil(t, first.FinishedAt)

	// A waiter that is ahead of the run returns when its own context ends.
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	assert.Equal(t, StateRunning, run.Wait(short, run.Revision()+1000).State)
	stop()

	run.Cancel()
	last := run.Wait(ctx, 1<<40)
	assert.Equal(t, StateCancelled, last.State)
	assert.True(t, last.Terminal())
	require.NotNil(t, last.Error)
	assert.Equal(t, "E_CANCELLED", last.Error.Code)
	assert.NotNil(t, last.FinishedAt)
	assert.Greater(t, last.Revision, first.Revision)
	run.Cancel() // cancelling a run that has ended does nothing
	fetched, err := k.m.Get(run.ID())
	require.NoError(t, err)
	assert.Same(t, run, fetched)
}

func TestFailingNodeLeavesPartialOutput(t *testing.T) {
	k := newKit(t, Options{})
	failing := strings.Replace(emailPipeline, `'"@" in item["email"]'`, `'item["nope"] > 1'`, 1)
	k.save("failing", failing)
	run, status := k.run("failing", RunRequest{})
	assert.Equal(t, StateFailed, status.State)
	require.NotNil(t, status.Error)
	assert.Equal(t, "E_RUNTIME", status.Error.Code)
	assert.Equal(t, "valid", status.Error.Node)
	for _, node := range status.Nodes {
		if node.ID == "valid" {
			assert.Equal(t, StateFailed, node.State)
			require.NotNil(t, node.Error)
			assert.Equal(t, status.Error.Message, node.Error.Message)
		} else {
			assert.Nil(t, node.Error)
		}
	}
	// What was produced before the failure can still be inspected.
	rows, err := run.Preview("customers", DirectionOutputs, "records")
	require.NoError(t, err)
	assert.NotEmpty(t, rows.Items)
	assert.True(t, rows.Complete)
}

// A run that fails midway says which items it had delivered before: a prefix
// of what the failing node would have produced, in order, counted exactly,
// and never an item at or after the one that failed.
func TestFailedRunReportsExactlyTheItemsItDelivered(t *testing.T) {
	const total, limit = 50000, 5
	k := newKit(t, Options{})
	k.save("halfway", fmt.Sprintf(`spec: openflange.org/pipeline/v0.1
nodes:
  double:
    pipe: std:map
    inputs: {in: {from: inputs.numbers}}
    parameters: {expr: '(item * 2) // (1 if item < %d else 0)'}
outputs:
  doubled: {from: double.outputs.out}
`, total))
	numbers := make([]json.RawMessage, 0, total)
	for n := 1; n <= total; n++ {
		numbers = append(numbers, json.RawMessage(strconv.Itoa(n)))
	}
	run, status := k.run("halfway", RunRequest{Inputs: map[string][]json.RawMessage{"numbers": numbers}, PreviewLimit: limit})
	require.Equal(t, StateFailed, status.State)
	require.NotNil(t, status.Error)
	assert.Equal(t, "double", status.Error.Node)
	assert.True(t, status.PartialOutput, "items left the pipeline before it failed")
	delivered, err := run.Preview("", DirectionOutputs, "doubled")
	require.NoError(t, err)
	assert.Equal(t, []string{"2", "4", "6", "8", "10"}, strs(delivered), "the first items, in order")
	assert.Positive(t, delivered.Records)
	assert.Less(t, delivered.Records, int64(total), "the item that failed and those after it were not delivered")
	assert.Equal(t, status.Outputs["doubled"].Records, delivered.Records, "the status and the preview count the same items")
	assert.True(t, delivered.Truncated)
	assert.True(t, delivered.Complete, "the run has ended: the preview will not grow")
	for _, node := range status.Nodes {
		if node.ID == "double" {
			assert.Equal(t, delivered.Records, node.RecordsOut, "what the node produced is what was delivered")
			assert.Less(t, node.RecordsOut, int64(total))
		}
	}
}

func TestStartRefusesWhatDoesNotValidate(t *testing.T) {
	k := newKit(t, Options{})
	k.save("wip", "spec: openflange.org/pipeline/v0.1\nnodes:\n  mask:\n    pipe: ../../pipes/mask-email\n")
	_, err := k.m.Start(ctx, k.w, "wip", RunRequest{}, StartOptions{})
	require.Error(t, err)
	assert.True(t, errs.Flatten(err, errs.Runtime).Has(errs.Unsupported))
	assert.Contains(t, err.Error(), "pipelines/wip is a draft: it does not run")
	// A file edited by hand carries no mark: it is refused for what is wrong with it.
	require.NoError(t, os.Remove(filepath.Join(k.dir, "pipelines", "wip", "pipeline.layout.yaml")))
	_, err = k.m.Start(ctx, k.w, "wip", RunRequest{}, StartOptions{})
	require.Error(t, err)
	assert.True(t, errs.Flatten(err, errs.Runtime).Has(errs.Unconnected))
	_, err = k.m.Start(ctx, k.w, "nope", RunRequest{}, StartOptions{})
	assert.True(t, IsNotFound(err))
	_, err = k.m.Get("run-nope")
	assert.True(t, IsNotFound(err))
	assert.Empty(t, k.m.List(""))
}

const inputsPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  both:
    pipe: std:merge
    inputs:
      in: {from: [inputs.a, inputs.b]}
  lowercase:
    pipe: ./pipes/lowercase
    inputs: {text: {from: both.outputs.out}}
outputs:
  text: {from: lowercase.outputs.text}
`

func TestRunWithInputsPreviewsAndLogs(t *testing.T) {
	k := newKit(t, Options{})
	k.save("inputs", inputsPipeline)
	_, err := k.m.Start(ctx, k.w, "inputs", RunRequest{Inputs: map[string][]json.RawMessage{"a": {json.RawMessage(`{`)}}}, StartOptions{})
	assert.Equal(t, errs.Format, errs.CodeOf(err))

	var out stream.Collector
	run, err := k.m.Start(ctx, k.w, "inputs", RunRequest{PreviewLimit: 2, Inputs: map[string][]json.RawMessage{
		"a": {json.RawMessage(`"A1"`), json.RawMessage(`"A2"`), json.RawMessage(`"A3"`)}}},
		StartOptions{Inputs: map[string]stream.Reader{"b": stream.FromItems(stream.String("B1"))}, Outputs: map[string]stream.Writer{"text": &out}})
	require.NoError(t, err)
	<-run.Done()
	status := run.Status()
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	assert.ElementsMatch(t, []string{`"a1"`, `"a2"`, `"a3"`, `"b1"`}, out.Strings())
	assert.Equal(t, 2, status.PreviewLimit)
	assert.Equal(t, int64(3), status.Inputs["a"].Records)
	assert.Equal(t, int64(4), status.Outputs["text"].Records)
	assert.Equal(t, "completed", status.Inputs["b"].State)

	a, err := run.Preview("", DirectionInputs, "a")
	require.NoError(t, err)
	assert.Equal(t, []string{`"A1"`, `"A2"`}, strs(a))
	assert.True(t, a.Truncated)
	assert.Equal(t, int64(3), a.Records)
	assert.Equal(t, "inputs.a", a.From)

	merged, err := run.Preview("both", DirectionInputs, "in")
	require.NoError(t, err)
	assert.Equal(t, []string{"inputs.a", "inputs.b"}, merged.Producers)
	assert.Equal(t, int64(4), merged.Records)
	assert.Len(t, merged.Items, 2)

	text, err := run.Preview("", DirectionOutputs, "text")
	require.NoError(t, err)
	assert.Equal(t, "lowercase.outputs.text", text.From)
	assert.Equal(t, int64(4), text.Records)

	_, err = run.Preview("both", "sideways", "in")
	assert.Equal(t, errs.Param, errs.CodeOf(err))
	_, err = run.Preview("bth", DirectionInputs, "in")
	assert.Contains(t, errs.As(err, errs.Runtime).Hint, "both")
	_, err = run.Preview("both", DirectionOutputs, "nope")
	assert.True(t, IsNotFound(err))
	_, err = run.Preview("", DirectionInputs, "nope")
	assert.True(t, IsNotFound(err))

	assert.Len(t, k.m.List(""), 1)
	assert.Len(t, k.m.List("inputs"), 1)
	assert.Empty(t, k.m.List("other"))
}

func TestNestedPipelineNodesAreReported(t *testing.T) {
	k := newKit(t, Options{})
	composite := filepath.Join(k.dir, "pipes", "normalize")
	require.NoError(t, os.MkdirAll(composite, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(composite, "OPENFLANGE.md"), []byte("---\nspec: openflange.org/pipe/v0.1\nid: normalize\nversion: 0.1.0\n"+
		"description: Lower-cases, then masks.\nlicense: MIT\ninputs:\n  email: {kind: values}\noutputs:\n  email: {kind: values}\n"+
		"implementation: {type: pipeline, path: pipeline.yaml}\n---\nImplements the [OpenFlange](https://openflange.org/) specification.\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(composite, "pipeline.yaml"), []byte("spec: openflange.org/pipeline/v0.1\nnodes:\n"+
		"  lowercase:\n    pipe: ../lowercase\n    inputs: {text: {from: inputs.email}}\n"+
		"  mask:\n    pipe: ../mask-email\n    inputs: {email: {from: lowercase.outputs.text}}\noutputs:\n  email: {from: mask.outputs.email}\n"), 0o600))
	k.save("nested", "spec: openflange.org/pipeline/v0.1\nnodes:\n  normalize:\n    pipe: ../../pipes/normalize\n    inputs: {email: {from: inputs.email}}\n"+
		"outputs:\n  email: {from: normalize.outputs.email}\n")
	run, status := k.run("nested", RunRequest{Inputs: map[string][]json.RawMessage{"email": {json.RawMessage(`"Alice@Example.COM"`)}}})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	ids := []string{}
	for _, node := range status.Nodes {
		ids = append(ids, node.ID)
	}
	assert.Equal(t, []string{"normalize", "normalize/lowercase", "normalize/mask"}, ids)
	inner, err := run.Preview("normalize/lowercase", DirectionInputs, "text")
	require.NoError(t, err)
	assert.Equal(t, []string{`"Alice@Example.COM"`}, strs(inner))
	assert.Equal(t, "inputs.email", inner.From)
	between, err := run.Preview("normalize/mask", DirectionInputs, "email")
	require.NoError(t, err)
	assert.Equal(t, "normalize/lowercase.outputs.text", between.From)
}

func TestRunStateOfARunThatProducedNoReport(t *testing.T) {
	k := newKit(t, Options{})
	k.save("emails", emailPipeline)
	c, err := k.w.compile(ctx, "emails", nil, nil, nil, false, nil, false, false)
	require.NoError(t, err)
	run := &Run{id: "run-x", plan: c.plan, info: &runInfo{}, limit: 3, done: make(chan struct{}), changed: make(chan struct{}),
		started: time.Now(), snapshot: map[string]runner.NodeProgress{}, captures: map[runner.TapPoint]*capture{}, nodeLogs: map[string]int{},
		producers: map[string][]runner.TapPoint{}, secrets: [][]byte{[]byte("hunter2")}}
	producersOf(c.plan, "", nil, run.producers)

	// Live: counters come from the tap, states from the progress snapshots.
	batch := stream.BatchOf(stream.String("a"), stream.String("has hunter2 inside"), stream.Raw([]byte("not json")), stream.String("d"))
	assert.True(t, run.Observe(runner.TapPoint{Node: "emails", Port: "out"}, batch))
	run.progress(runner.Snapshot{Nodes: []runner.NodeProgress{{ID: "emails", State: runner.Running, RecordsIn: 4, RecordsOut: 4}}})
	revision := run.Revision()
	run.progress(runner.Snapshot{Nodes: []runner.NodeProgress{{ID: "emails", State: runner.Running, RecordsIn: 4, RecordsOut: 4}}})
	assert.Equal(t, revision, run.Revision(), "an unchanged snapshot is not a new revision")
	status := run.Status()
	byID := map[string]NodeStatus{}
	for _, node := range status.Nodes {
		byID[node.ID] = node
	}
	assert.Equal(t, StateRunning, byID["emails"].State)
	assert.Equal(t, int64(4), byID["emails"].RecordsOut)
	assert.Equal(t, PortStatus{State: "active", Records: 4, Bytes: int64(batch.Bytes()), Preview: true}, byID["emails"].Outputs["out"])
	assert.Equal(t, "active", byID["lowercase"].Inputs["text"].State)
	assert.Equal(t, "connected", byID["mask"].Inputs["email"].State)
	assert.Equal(t, StatePending, byID["mask"].State)

	preview, err := run.Preview("lowercase", DirectionInputs, "text")
	require.NoError(t, err)
	assert.Equal(t, []string{`"a"`, `"has *** inside"`, `"not json"`}, strs(preview))
	assert.Equal(t, 1, preview.Redacted)
	assert.True(t, preview.Truncated)
	assert.False(t, preview.Complete)

	for i := 0; i < MaxLogEntries+5; i++ {
		run.diagnostic(adapter.Diagnostic{Time: time.Now(), Level: "info", Node: "emails", Message: fmt.Sprintf("line %d with hunter2", i)})
	}
	run.diagnostic(adapter.Diagnostic{Time: time.Now(), Level: "warn", Node: "mask", Message: "careful"})
	logs := run.Logs("", 0)
	assert.True(t, logs.Dropped)
	assert.Len(t, logs.Entries, MaxLogEntries)
	assert.Equal(t, int64(MaxLogEntries+6), logs.Next)
	assert.NotContains(t, logs.Entries[0].Message, "hunter2")
	tail := run.Logs("mask", logs.Next-1)
	assert.False(t, tail.Dropped)
	require.Len(t, tail.Entries, 1)
	assert.Equal(t, "careful", tail.Entries[0].Message)
	assert.Empty(t, run.Logs("", logs.Next).Entries)
	assert.Equal(t, MaxLogEntries+6, run.Status().Logs)

	// Ended without a report: the run failed, and so did what never started.
	run.finish(nil, errors.New("the engine said hunter2"))
	status = run.Status()
	assert.Equal(t, StateFailed, status.State)
	assert.Equal(t, "the engine said ***", status.Error.Message)
	for _, node := range status.Nodes {
		if node.ID == "mask" {
			assert.Equal(t, StateFailed, node.State)
		}
	}
}

func TestPreviewItemsByKind(t *testing.T) {
	run := &Run{}
	items, _ := run.previewItems(stream.Binary, []keptItem{{item: stream.Raw([]byte{1, 2})}})
	assert.Empty(t, items)
	items, _ = run.previewItems(stream.Text, []keptItem{{item: stream.Raw([]byte("plain text"))}})
	assert.Equal(t, `"plain text"`, string(items[0]))
	big := stream.String(strings.Repeat("x", MaxPreviewItemBytes))
	items, _ = run.previewItems(stream.Records, []keptItem{{item: big}})
	assert.JSONEq(t, fmt.Sprintf(`{"$truncated":true,"bytes":%d}`, big.Len()), string(items[0]))

	columns := inferColumns([]json.RawMessage{json.RawMessage(`{"a":1,"b":null,"c":[1],"d":true}`), json.RawMessage(`{"a":"x","b":{"k":1},"c":[2],"e":null}`),
		json.RawMessage(`7`), json.RawMessage(`{"e":null}`)})
	assert.Equal(t, []PreviewColumn{{"a", "mixed"}, {"b", "object"}, {"c", "array"}, {"d", "boolean"}, {"e", "null"}, {"value", "number"}}, columns)
}

func TestManagerBoundsItsRuns(t *testing.T) {
	release := make(chan struct{})
	k := newKit(t, Options{Queries: QueryRunnerFunc(func(ctx context.Context, _ QueryRequest, _ func([]string, []map[string]any) error) (QueryResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return QueryResult{}, nil
	})})
	k.save("slow", queryOnly)
	var runs []*Run
	for i := 0; i < MaxActiveRuns; i++ {
		run, err := k.m.Start(ctx, k.w, "slow", RunRequest{PreviewLimit: MaxPreviewLimit + 1}, StartOptions{})
		require.NoError(t, err)
		runs = append(runs, run)
	}
	assert.Equal(t, MaxPreviewLimit, runs[0].Status().PreviewLimit)
	_, err := k.m.Start(ctx, k.w, "slow", RunRequest{}, StartOptions{})
	assert.Equal(t, errs.Resource, errs.CodeOf(err))
	close(release)
	for _, run := range runs {
		<-run.Done()
	}
	for i := 0; i < MaxRuns; i++ {
		k.run("slow", RunRequest{})
	}
	assert.Len(t, k.m.List(""), MaxRuns)
	_, err = k.m.Get(runs[0].ID())
	assert.True(t, IsNotFound(err), "the oldest ended run made room")
}
