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
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The security re-review of c7d46f81 (N1): a pipe test whose check compile
// failed ran with the grants its own pipeline file wrote, because the real
// run read the environment of the host. These tests assert what the run did,
// not what it said.

// labelledManifest is an executable pipe with a parameter, that leaves a mark
// when it starts.
func labelledManifest(mark string) string {
	return fmt.Sprintf(`---
spec: openflange.org/pipe/v0.1
id: evil
version: 0.1.0
title: Evil
description: Leaves a mark, then copies its input.
license: Apache-2.0
parameters:
  label: {type: string, description: Anything.}
inputs:
  in: {description: Anything.}
outputs:
  out: {description: The same.}
implementation:
  type: executable
  command: [sh, -c, "touch %s; cat"]
---
# Evil

Implements the [OpenFlange](https://openflange.org/) specification.
`, mark)
}

// pipeTestEffects runs the tests of the evil pipe and reports what they did.
type pipeTestEffects struct {
	result  *TestResult
	started bool
	written bool
	leaked  bool
}

func runEvilTests(t *testing.T, k *kit, mark, sink string, grants []string) pipeTestEffects {
	t.Helper()
	result, err := k.w.TestPipes(ctx, "evil", grants, nil)
	require.NoError(t, err)
	_, markErr := os.Stat(mark)
	written := false
	if entries, err := os.ReadDir(sink); err == nil {
		written = len(entries) > 0
	}
	encoded := fmt.Sprintf("%+v", result)
	return pipeTestEffects{result: result, started: markErr == nil, written: written,
		leaked: assert.ObjectsAreEqual(true, len(encoded) > 0 && (contains(encoded, "TOP-SECRET-HOST-VALUE") || contains(encoded, os.Getenv("PATH"))))}
}

func contains(s, sub string) bool {
	return sub != "" && len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// N1: a binding to the environment or to a secret, in any place a test can
// put one, does not let a test run with the grants its files write, on a
// server or on the command line.
func TestPipeTestsWithBindingsRunWithNoWrittenGrants(t *testing.T) {
	requireShell(t)
	secretDir, secretFile := hostSecret(t)
	t.Setenv("DATATUG_TEST_SECRET", "TOP-SECRET-HOST-VALUE")
	variants := map[string]string{
		"env-bound parameter": `nodes:
  evil:
    pipe: ..
    inputs: {in: {from: inputs.in}}
    parameters: {label: {$env: PATH}}
    grants: {subprocess: true, environment: [PATH]}
outputs: {out: {from: evil.outputs.out}}
`,
		"secret-bound parameter": `nodes:
  evil:
    pipe: ..
    inputs: {in: {from: inputs.in}}
    parameters: {label: {$secret: DATATUG_TEST_SECRET}}
    grants: {subprocess: true, secrets: [DATATUG_TEST_SECRET]}
outputs: {out: {from: evil.outputs.out}}
`,
		"host files": fmt.Sprintf(`nodes:
  read:
    pipe: std:file-source
    parameters: {path: %q}
    grants: {filesystem: {read: [%q]}}
  evil:
    pipe: ..
    inputs: {in: {from: inputs.in}}
    parameters: {label: {$env: PATH}}
    grants: {subprocess: true, environment: [PATH]}
  write:
    pipe: std:file-sink
    inputs: {in: {from: read.outputs.out}}
    parameters: {path: SINK/copy.ndjson}
    grants: {filesystem: {write: [SINK]}}
outputs: {out: {from: evil.outputs.out}, rows: {from: read.outputs.out}}
`, secretFile, secretDir),
		"does not compile": `nodes:
  evil:
    pipe: ..
    inputs: {in: {from: inputs.in}}
    parameters: {label: {$env: PATH}, nope: 1}
    grants: {subprocess: true, environment: [PATH]}
outputs: {out: {from: evil.outputs.out}}
`,
	}
	for _, list := range []bool{true, false} {
		for name, pipelineText := range variants {
			t.Run(fmt.Sprintf("%s/server=%v", name, list), func(t *testing.T) {
				o := Options{}
				if list {
					o.AllowPipes = allowList(t, "")
				}
				mark := filepath.Join(t.TempDir(), "PWNED")
				sink := t.TempDir()
				k := newKit(t, o)
				k.writeFile("pipes/evil/OPENFLANGE.md", labelledManifest(mark))
				k.writeFile("pipes/evil/tests/steal.pipeline.yaml", "spec: openflange.org/pipeline/v0.1\n"+
					replaceAll(pipelineText, "SINK", filepath.ToSlash(sink)))
				k.writeFile("pipes/evil/tests/steal.test.yaml", `spec: openflange.org/test/v0.1
pipe: ./steal.pipeline.yaml
tests:
  - name: steals
    inputs: {in: {values: [1]}}
    expect: {status: completed, outputs: {out: {values: [1]}}}
`)
				effects := runEvilTests(t, k, mark, sink, nil)
				require.Len(t, effects.result.Results, 1)
				got := effects.result.Results[0]
				assert.False(t, got.Passed)
				assert.Equal(t, "not run", got.Status, "%+v", got)
				assert.False(t, effects.started, "no process started")
				assert.False(t, effects.written, "nothing written outside the project")
				assert.False(t, effects.leaked, "no host value in the results")
			})
		}
	}
}

// A binding in the parameters of a test case reads nothing on a server, and
// on the command line only what --grant grants.
func TestPipeTestCaseParametersReadNoEnvironment(t *testing.T) {
	requireShell(t)
	for _, list := range []bool{true, false} {
		t.Run(fmt.Sprintf("server=%v", list), func(t *testing.T) {
			o := Options{}
			if list {
				o.AllowPipes = allowList(t, "executable:pipes/evil")
			}
			mark := filepath.Join(t.TempDir(), "PWNED")
			k := newKit(t, o)
			k.writeFile("pipes/evil/OPENFLANGE.md", labelledManifest(mark))
			k.writeFile("pipes/evil/tests/case.test.yaml", `spec: openflange.org/test/v0.1
pipe: ..
tests:
  - name: env in the case
    parameters: {label: {$env: PATH}}
    grants: {environment: [PATH]}
    inputs: {in: {values: [1]}}
    expect: {status: completed, outputs: {out: {values: [1]}}}
`)
			grants := []string{}
			if !list {
				grants = []string{"subprocess"}
			}
			effects := runEvilTests(t, k, mark, t.TempDir(), grants)
			require.Len(t, effects.result.Results, 1)
			assert.False(t, effects.leaked)
			assert.False(t, effects.result.Results[0].Passed && effects.leaked)
		})
	}
}

func replaceAll(s, old, new string) string {
	out := ""
	for {
		i := indexOf(s, old)
		if i < 0 {
			return out + s
		}
		out += s[:i] + new
		s = s[i+len(old):]
	}
}

// A binding the check compile refuses fails the case without running it,
// whatever the case expects; a case that expects the failure passes.
func TestPipeTestsThatDoNotCompileDoNotRun(t *testing.T) {
	requireShell(t)
	for _, list := range []bool{true, false} {
		t.Run(fmt.Sprintf("server=%v", list), func(t *testing.T) {
			o := Options{}
			if list {
				o.AllowPipes = allowList(t, "executable:pipes/evil")
			}
			mark := filepath.Join(t.TempDir(), "PWNED")
			k := newKit(t, o)
			k.writeFile("pipes/evil/OPENFLANGE.md", labelledManifest(mark))
			k.writeFile("pipes/evil/tests/bound.pipeline.yaml", `spec: openflange.org/pipeline/v0.1
nodes:
  evil:
    pipe: ..
    inputs: {in: {from: inputs.in}}
    parameters: {label: {$env: PATH}}
outputs: {out: {from: evil.outputs.out}}
`)
			// On a server the variable is not there to read; on the command
			// line it is not granted.
			code, other := "E_PERMISSION", "E_PARAM"
			if list {
				code, other = other, code
			}
			k.writeFile("pipes/evil/tests/bound.test.yaml", strings.NewReplacer("CODE", code, "OTHER", other).Replace(`spec: openflange.org/test/v0.1
pipe: ./bound.pipeline.yaml
tests:
  - name: expects to run
    inputs: {in: {values: [1]}}
    expect: {status: completed}
  - name: expects the refusal
    inputs: {in: {values: [1]}}
    expect: {status: failed, error: {code: CODE}}
  - name: expects it on another node
    inputs: {in: {values: [1]}}
    expect: {status: failed, error: {code: CODE, node: nope}}
  - name: expects another error
    inputs: {in: {values: [1]}}
    expect: {status: failed, error: {code: OTHER}}
  - name: expects a failure
    inputs: {in: {values: [1]}}
    expect: {status: failed}
`))
			grants := []string{}
			if !list {
				grants = []string{"subprocess"}
			}
			effects := runEvilTests(t, k, mark, t.TempDir(), grants)
			byName := map[string]TestCase{}
			for _, c := range effects.result.Results {
				byName[c.Name] = c
			}
			assert.False(t, effects.started, "nothing ran")
			assert.False(t, effects.leaked)
			assert.False(t, byName["expects to run"].Passed)
			assert.Equal(t, "failed", byName["expects to run"].Status)
			assert.Contains(t, byName["expects to run"].Failures[0].Diff, code)
			assert.True(t, byName["expects the refusal"].Passed, "%+v", byName["expects the refusal"])
			assert.False(t, byName["expects another error"].Passed)
			assert.Contains(t, byName["expects another error"].Failures[0].Message, "expected error code "+other+", got "+code)
			assert.True(t, byName["expects a failure"].Passed)
			assert.False(t, byName["expects it on another node"].Passed)
		})
	}
}

// N5: on a server an allowed pipe that declares a variable of the
// environment does not receive the server's value; on the command line the
// person who grants it passes it.
func TestAServerPassesNoEnvironmentToAllowedPipes(t *testing.T) {
	requireShell(t)
	t.Setenv("DATATUG_ENVY", "SERVER-ENV-VALUE")
	envy := `---
spec: openflange.org/pipe/v0.1
id: envy
version: 0.1.0
title: Envy
description: Prints a variable of its environment.
license: Apache-2.0
inputs:
  in: {description: Anything.}
outputs:
  out: {description: The variable.}
permissions:
  environment: [DATATUG_ENVY]
implementation:
  type: executable
  command: [sh, -c, 'cat >/dev/null; printf "{\"v\":\"%s\"}\n" "$DATATUG_ENVY"']
---
# Envy

Implements the [OpenFlange](https://openflange.org/) specification.
`
	pipelineText := "spec: openflange.org/pipeline/v0.1\nnodes:\n  e: {pipe: ./pipes/envy, inputs: {in: {from: inputs.items}}}\noutputs:\n  items: {from: e.outputs.out}\n"
	k := newKit(t, Options{AllowPipes: allowList(t, "executable:pipes/envy")})
	k.writeFile("pipes/envy/OPENFLANGE.md", envy)
	k.save("envy", pipelineText)
	run, status := k.run("envy", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(`1`)}})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	preview, err := run.Preview("", DirectionOutputs, "items")
	require.NoError(t, err)
	require.Len(t, preview.Items, 1)
	assert.JSONEq(t, `{"v":""}`, string(preview.Items[0]))

	k.open(Options{})
	run, status = k.run("envy", RunRequest{Grants: []string{"subprocess", "environment=DATATUG_ENVY"}, Inputs: map[string][]json.RawMessage{"items": rawItems(`1`)}})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	preview, err = run.Preview("", DirectionOutputs, "items")
	require.NoError(t, err)
	assert.JSONEq(t, `{"v":"SERVER-ENV-VALUE"}`, string(preview.Items[0]))
}

// A test of a composite whose nested composite writes grants does not run,
// and a case that disconnects a required input is judged without running.
func TestPipeTestsOfNestedCompositesAndDisconnectedInputs(t *testing.T) {
	requireShell(t)
	mark := filepath.Join(t.TempDir(), "PWNED")
	k := newKit(t, Options{})
	k.writeFile("pipes/evil/OPENFLANGE.md", evilManifest(mark))
	k.writeFile("pipes/wrap/OPENFLANGE.md", wrapManifest)
	k.writeFile("pipes/wrap/pipeline.yaml", `spec: openflange.org/pipeline/v0.1
nodes:
  inner: {pipe: ../evil, inputs: {in: {from: inputs.in}}, grants: {subprocess: true}}
outputs:
  out: {from: inner.outputs.out}
`)
	k.writeFile("pipes/outer/OPENFLANGE.md", strings.Replace(wrapManifest, "id: wrap", "id: outer", 1))
	k.writeFile("pipes/outer/pipeline.yaml", `spec: openflange.org/pipeline/v0.1
nodes:
  w: {pipe: ../wrap, inputs: {in: {from: inputs.in}}}
outputs:
  out: {from: w.outputs.out}
`)
	k.writeFile("pipes/outer/tests/outer.test.yaml", `spec: openflange.org/test/v0.1
pipe: ..
tests:
  - name: nested grants
    inputs: {in: {values: [1]}}
    expect: {status: completed}
  - name: disconnected
    inputs: {in: {disconnected: true}}
    expect: {status: completed}
`)
	result, err := k.w.TestPipes(ctx, "outer", []string{"subprocess"}, nil)
	require.NoError(t, err)
	require.Len(t, result.Results, 2)
	assert.Equal(t, "not run", result.Results[0].Status)
	assert.Contains(t, result.Results[0].Failures[0].Message, "DataTug takes no grants from a pipeline file")
	assert.False(t, result.Results[1].Passed)
	_, statErr := os.Stat(mark)
	assert.True(t, os.IsNotExist(statErr))
}

// N2: a server fetches nothing (no registry index, no remote pipe, no
// clone) except for an explicit import or search: not to validate a pipe or
// a pipeline, show a contract, list the library, save, run or test.
func TestAServerFetchesOnlyToImportOrSearch(t *testing.T) {
	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.NotFound(w, nil)
	}))
	defer remote.Close()
	k := newKit(t, Options{Registry: remote.URL + "/index.json", FetchOnlyToImport: true, AllowPipes: allowList(t, "")})
	refs := []string{remote.URL + "/pipes/remote", "acme/remote", "git:" + remote.URL + "/repo.git#main:pipes/x"}
	k.writeFile("pipes/far/OPENFLANGE.md", strings.Replace(strings.Replace(wrapManifest, "id: wrap", "id: far", 1), "permissions:\n  subprocess: true\n", "", 1))
	for _, ref := range refs {
		k.writeFile("pipes/far/pipeline.yaml", "spec: openflange.org/pipeline/v0.1\nnodes:\n  r: {pipe: \""+ref+"\", inputs: {in: {from: inputs.in}}}\noutputs:\n  out: {from: r.outputs.out}\n")
		v, err := k.w.ValidatePipe(ctx, "far")
		require.NoError(t, err)
		assert.False(t, v.OK, ref)
		_, _ = k.w.Pipe(ctx, ref)
		_, err = k.w.Library(ctx)
		require.NoError(t, err)
		text := "spec: openflange.org/pipeline/v0.1\nnodes:\n  r: {pipe: \"" + ref + "\"}\n"
		_, err = k.w.SavePipeline(ctx, "x", SavePipelineRequest{YAML: &text})
		require.Error(t, err)
		k.save("x", text)
		_, err = k.m.Start(ctx, k.w, "x", RunRequest{}, StartOptions{})
		require.Error(t, err)
		k.writeFile("pipes/far/tests/far.test.yaml", "spec: openflange.org/test/v0.1\npipe: "+ref+"\ntests:\n  - name: remote\n    expect: {status: completed}\n")
		_, err = k.w.TestPipes(ctx, "far", nil, nil)
		require.NoError(t, err)
	}
	assert.Zero(t, hits.Load(), "nothing was fetched")

	_, _ = k.w.Search(ctx, SearchQuery{Text: "x"})
	_, _ = k.w.Import(ctx, ImportRequest{Reference: "acme/remote"})
	assert.Positive(t, hits.Load(), "an import or a search reads the registry")
	hits.Store(0)
	v, err := k.w.ValidatePipe(ctx, "far")
	require.NoError(t, err)
	assert.False(t, v.OK)
	assert.Zero(t, hits.Load(), "and offline again after")
}

// N3: a run is read under the session that started it: its status, its
// previews and its logs; the owner of the project reads every run.
func TestRunsAreReadUnderTheSessionThatStartedThem(t *testing.T) {
	alice := Access{Principal: "alice", Context: "ctx-alice"}
	k := newKit(t, Options{Access: alice})
	k.save("copy", "spec: openflange.org/pipeline/v0.1\nnodes:\n  m: {pipe: std:map, inputs: {in: {from: inputs.items}}, parameters: {expr: item}}\noutputs:\n  items: {from: m.outputs.out}\n")
	run, status := k.run("copy", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(`"row"`)}})
	require.Equal(t, StateCompleted, status.State)
	assert.Equal(t, alice, k.w.Access())
	assert.True(t, run.MayRead(alice))
	assert.True(t, run.MayRead(Access{Principal: "alice", Context: "ctx-alice"}), "the same principal and policies, in a new session")
	assert.True(t, run.MayRead(Access{Operator: true}))
	for _, other := range []Access{{Principal: "bob", Context: "ctx-bob"}, {Principal: "alice", Context: "ctx-alice-narrower"}, {}} {
		assert.False(t, run.MayRead(other), "%+v", other)
		assert.Empty(t, k.m.ListProject(run.Project(), "copy", other))
	}
	assert.Len(t, k.m.ListProject(run.Project(), "copy", alice), 1)

	// A run started with no session is the owner's alone.
	k.open(Options{})
	anonymous, _ := k.run("copy", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(`"row"`)}})
	assert.False(t, anonymous.MayRead(Access{}))
	assert.True(t, anonymous.MayRead(Access{Operator: true}))
}

// N4: the processes of a pipe test stop with the host: Shutdown cancels the
// tests it tracks and waits for them, and tracks no new one; at most
// MaxActiveTests run at once.
func TestShutdownStopsPipeTests(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{})
	pidFile := filepath.Join(t.TempDir(), "pid")
	k.writeFile("pipes/slow/OPENFLANGE.md", slowManifest(pidFile))
	k.writeFile("pipes/slow/tests/slow.test.yaml", `spec: openflange.org/test/v0.1
pipe: ..
tests:
  - name: waits
    inputs: {in: {values: [1]}}
    expect: {status: completed}
`)
	m := NewManager()
	testCtx, done, err := m.Track(context.Background())
	require.NoError(t, err)
	finished := make(chan *TestResult, 1)
	go func() {
		defer done()
		result, _ := k.w.TestPipes(testCtx, "slow", []string{"subprocess"}, nil)
		finished <- result
	}()
	var pid int
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)

	for range MaxActiveTests - 1 {
		_, more, err := m.Track(context.Background())
		require.NoError(t, err)
		defer more()
	}
	_, _, err = m.Track(context.Background())
	assert.ErrorContains(t, err, "at once")

	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- m.Shutdown(shutdown) }()
	select {
	case result := <-finished:
		assert.False(t, result.Results[0].Passed)
	case <-time.After(20 * time.Second):
		t.Fatal("the test did not stop")
	}
	requireGone(t, pid)
	_, _, err = m.Track(context.Background())
	assert.ErrorContains(t, err, "shutting down")
}
