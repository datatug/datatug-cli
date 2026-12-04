package pipelines

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/openflange/openflange-go/stream"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Should-fix items of the security review of 3fea9916.

// An import does not put other files where the operator allowed a pipe by
// its path: the entry would let them run.
func TestImportDoesNotReplaceAPipeAllowedByPath(t *testing.T) {
	index := registryFixture(t)
	k := newKit(t, Options{Registry: index, AllowLocalGit: true,
		AllowPipes: allowList(t, "python,executable:pipes/score,node:pipes/lowercase/run.js")})
	for _, as := range []string{"score", "lowercase"} {
		_, err := k.w.Import(ctx, ImportRequest{Reference: "acme/lowercase", As: as, Replace: true})
		require.Error(t, err, as)
		assert.Equal(t, "E_PERMISSION", string(Problems(err)[0].Code), as)
		assert.Contains(t, err.Error(), "allows pipes/"+as+" by its path", as)
	}
	_, err := k.w.Import(ctx, ImportRequest{Reference: "acme/lowercase", As: "lower2"})
	require.NoError(t, err, "a runtime-wide entry names no path")
}

// A validation that is not a save resolves no reference over the network:
// no git clone, no request to a remote pipe or a registry index.
func TestValidationDoesNotFetch(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.NotFound(w, nil)
	}))
	defer server.Close()
	k := newKit(t, Options{Registry: server.URL + "/index.json", FetchOnlyToImport: true})
	for _, ref := range []string{server.URL + "/pipes/remote", "acme/remote", "git:" + server.URL + "/repo.git#main:pipes/x"} {
		text := "spec: openflange.org/pipeline/v0.1\nnodes:\n  r: {pipe: \"" + ref + "\"}\n"
		v := k.w.Validate(ctx, "x", ValidateRequest{YAML: &text})
		assert.False(t, v.OK, ref)
		k.save("x", text)
		assert.False(t, k.w.Validate(ctx, "x", ValidateRequest{}).OK, ref)
		_, err := k.w.GetPipeline(ctx, "x")
		require.NoError(t, err)
	}
	assert.Zero(t, hits.Load(), "nothing was fetched")
}

// slowManifest starts a shell that writes the id of a child process to a
// file, then waits for its input forever.
func slowManifest(pidFile string) string {
	return fmt.Sprintf(`---
spec: openflange.org/pipe/v0.1
id: slow
version: 0.1.0
title: Slow
description: Starts a child process and waits.
license: Apache-2.0
inputs:
  in: {description: Anything.}
outputs:
  out: {description: Nothing.}
implementation:
  type: executable
  command: [sh, -c, "sleep 300 & echo $! > %s; wait"]
---
# Slow

Implements the [OpenFlange](https://openflange.org/) specification.
`, pidFile)
}

const slowPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  slow: {pipe: ./pipes/slow, inputs: {in: {from: inputs.items}}}
outputs:
  items: {from: slow.outputs.out}
`

// childOf starts the slow pipeline and returns the run and the pid of the
// child process its pipe started.
func childOf(t *testing.T, k *kit, m *Manager) (*Run, int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	k.writeFile("pipes/slow/OPENFLANGE.md", slowManifest(pidFile))
	k.save("slow", slowPipeline)
	run, err := m.Start(context.Background(), k.w, "slow", RunRequest{Grants: []string{"subprocess"}}, StartOptions{Inputs: map[string]stream.Reader{"items": blockingReader{}}})
	require.NoError(t, err)
	var pid int
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)
	return run, pid
}

// blockingReader never delivers an item: the run waits until it is stopped.
type blockingReader struct{}

func (blockingReader) Read(ctx context.Context) (stream.Batch, error) {
	<-ctx.Done()
	return stream.Batch{}, ctx.Err()
}

func requireGone(t *testing.T, pid int) {
	t.Helper()
	assert.Eventually(t, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH }, 15*time.Second, 50*time.Millisecond,
		"the child process %d of the pipe is gone", pid)
}

// Cancelling a run stops the processes its pipes started, children too.
func TestCancelStopsTheChildProcesses(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{})
	run, pid := childOf(t, k, k.m)
	run.Cancel()
	<-run.Done()
	assert.Equal(t, StateCancelled, run.Status().State)
	requireGone(t, pid)
}

// A run ends when its time is up.
func TestARunHasATimeLimit(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{})
	m := NewManager()
	m.RunTimeout = 300 * time.Millisecond
	run, pid := childOf(t, k, m)
	select {
	case <-run.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("the run outlived its time limit")
	}
	status := run.Status()
	assert.NotEqual(t, StateCompleted, status.State)
	requireGone(t, pid)
}

// Shutting the host down stops every run, and waits for them to end.
func TestShutdownStopsEveryRun(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{})
	run, pid := childOf(t, k, k.m)
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, k.m.Shutdown(shutdown))
	assert.True(t, ended(run))
	requireGone(t, pid)
	_, err := k.m.Start(ctx, k.w, "slow", RunRequest{Grants: []string{"subprocess"}}, StartOptions{})
	assert.ErrorContains(t, err, "shutting down", "no run starts after")
}

// A run keeps a bounded preview: an item above MaxPreviewItemBytes is kept
// as its size only, and the items it keeps are bounded in bytes.
func TestPreviewMemoryIsBounded(t *testing.T) {
	k := newKit(t, Options{})
	k.save("copy", "spec: openflange.org/pipeline/v0.1\nnodes:\n  m: {pipe: std:map, inputs: {in: {from: inputs.items}}, parameters: {expr: item}}\noutputs:\n  items: {from: m.outputs.out}\n")
	big := `"` + strings.Repeat("x", MaxPreviewItemBytes+10) + `"`
	run, status := k.run("copy", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(big, `"small"`)}})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	kept := 0
	for _, c := range run.captures {
		for _, item := range c.items {
			kept += len(item.item.Bytes())
		}
	}
	assert.Less(t, kept, 1024, "the large item is not kept")
	preview, err := run.Preview("", DirectionOutputs, "items")
	require.NoError(t, err)
	require.Len(t, preview.Items, 2)
	assert.JSONEq(t, fmt.Sprintf(`{"$truncated": true, "bytes": %d}`, len(big)), string(preview.Items[0]))
	assert.Equal(t, `"small"`, string(preview.Items[1]))

	original := maxRunPreviewBytes
	t.Cleanup(func() { maxRunPreviewBytes = original })
	maxRunPreviewBytes = 64
	items := make([]string, 50)
	for i := range items {
		items[i] = `"0123456789"`
	}
	run, status = k.run("copy", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(items...)}})
	require.Equal(t, StateCompleted, status.State)
	preview, err = run.Preview("", DirectionOutputs, "items")
	require.NoError(t, err)
	assert.EqualValues(t, 50, preview.Records, "everything is counted")
	assert.Less(t, len(preview.Items), 50, "not everything is kept")
	assert.True(t, preview.Truncated)
}

// A shutdown gives up waiting when its context is done.
func TestShutdownWaitsNoLongerThanItsContext(t *testing.T) {
	m := NewManager()
	m.runs["stuck"] = &Run{done: make(chan struct{}), cancel: func() {}}
	m.order = append(m.order, "stuck")
	done, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, m.Shutdown(done), context.Canceled)
}

// Two saves that both expect the same stored pipeline do not both win: a
// save checks and writes under one lock, so the second sees the first.
func TestConcurrentSavesWithTheSameHash(t *testing.T) {
	k := newKit(t, Options{})
	stored := k.save("race", "spec: openflange.org/pipeline/v0.1\nnodes:\n  m: {pipe: std:map, inputs: {in: {from: inputs.items}}, parameters: {expr: item}}\n")
	const savers = 8
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range savers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text := fmt.Sprintf("spec: openflange.org/pipeline/v0.1\nnodes:\n  m%d: {pipe: std:map, inputs: {in: {from: inputs.items}}, parameters: {expr: item}}\n", i)
			hash := stored.Hash
			if _, err := k.w.SavePipeline(context.Background(), "race", SavePipelineRequest{YAML: &text, IfHash: &hash, Draft: true}); err == nil {
				won.Add(1)
			} else {
				assert.ErrorIs(t, err, ErrHashMismatch)
			}
		}()
	}
	wg.Wait()
	assert.EqualValues(t, 1, won.Load())
}
