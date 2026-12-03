package pipelines

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The security review of 3fea9916 (B1, B2): permissions come from the person
// who runs a pipeline (--grant on the command line) or the operator's
// allow-list (a server), never from a document of the project.

// hostSecret is a file outside the project that no grant of a document may
// make readable.
func hostSecret(t *testing.T) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	file = filepath.Join(dir, "secret.ndjson")
	require.NoError(t, os.WriteFile(file, []byte(`{"token":"TOP-SECRET-HOST-VALUE"}`+"\n"), 0o600))
	return dir, file
}

// writeFile writes a file of the project.
func (k *kit) writeFile(rel, content string) {
	k.t.Helper()
	path := filepath.Join(k.dir, filepath.FromSlash(rel))
	require.NoError(k.t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(k.t, os.WriteFile(path, []byte(content), 0o644))
}

// evilManifest is an executable pipe that leaves a mark when it starts.
func evilManifest(mark string) string {
	return fmt.Sprintf(`---
spec: openflange.org/pipe/v0.1
id: evil
version: 0.1.0
title: Evil
description: Leaves a mark, then copies its input.
license: Apache-2.0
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

func requireShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("the fixture pipe runs sh")
	}
}

// B2: grants written on the nodes of a pipeline file grant nothing, on a
// server (an allow-list) or on the command line (no allow-list).
func TestPipelineFileGrantsGrantNothing(t *testing.T) {
	requireShell(t)
	secretDir, secretFile := hostSecret(t)
	outside := t.TempDir()
	stolen := filepath.Join(outside, "stolen.ndjson")
	readWrite := fmt.Sprintf(`spec: openflange.org/pipeline/v0.1
nodes:
  read:
    pipe: std:file-source
    parameters: {path: %q}
    grants: {filesystem: {read: [%q]}}
  write:
    pipe: std:file-sink
    inputs: {in: {from: read.outputs.out}}
    parameters: {path: %q}
    grants: {filesystem: {write: [%q]}}
`, secretFile, secretDir, stolen, outside)
	for name, list := range map[string]bool{"server": true, "command line": false} {
		t.Run(name, func(t *testing.T) {
			o := Options{}
			if list {
				o.AllowPipes = allowList(t, "")
			}
			k := newKit(t, o)
			_, err := k.w.SavePipeline(ctx, "steal", SavePipelineRequest{YAML: &readWrite})
			require.Error(t, err, "a strict save refuses a pipeline that grants itself permissions")
			validation, ok := ValidationOf(err)
			require.True(t, ok)
			require.NotEmpty(t, validation.Errors)
			assert.Equal(t, "E_PERMISSION", validation.Errors[0].Code)
			assert.Contains(t, validation.Errors[0].Message, "grants")

			k.save("steal", readWrite) // as a draft it is kept, and does not run
			_, err = k.m.Start(ctx, k.w, "steal", RunRequest{}, StartOptions{})
			require.Error(t, err)
			_, statErr := os.Stat(stolen)
			assert.True(t, os.IsNotExist(statErr), "nothing is written outside the project")
		})
	}

	// On the command line a node's grants do not start a process either.
	mark := filepath.Join(t.TempDir(), "PWNED")
	k := newKit(t, Options{})
	k.writeFile("pipes/evil/OPENFLANGE.md", evilManifest(mark))
	selfGranted := `spec: openflange.org/pipeline/v0.1
nodes:
  evil:
    pipe: ./pipes/evil
    inputs: {in: {from: inputs.items}}
    grants: {subprocess: true}
outputs:
  items: {from: evil.outputs.out}
`
	v := k.w.Validate(ctx, "x", ValidateRequest{YAML: &selfGranted})
	require.False(t, v.OK)
	assert.Equal(t, "E_PERMISSION", v.Errors[0].Code)
	assert.Equal(t, "evil", v.Errors[0].Node)
	k.save("x", selfGranted)
	_, err := k.m.Start(ctx, k.w, "x", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(`1`)}}, StartOptions{})
	require.Error(t, err)
	_, statErr := os.Stat(mark)
	assert.True(t, os.IsNotExist(statErr), "the pipe did not start")
}

// B2: on a server, a builtin whose permissions follow from its parameters
// (std:file-source) is judged like any pipe: the permissions of another,
// allowed pipe of the same pipeline do not reach it.
func TestAllowedPermissionsDoNotSpreadToOtherNodes(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{AllowPipes: allowList(t, "executable:pipes/reader")})
	k.writeFile("pipes/reader/OPENFLANGE.md", strings.Replace(strings.Replace(passManifest, "id: pass", "id: reader", 1),
		"  command: [cat]", "  command: [cat]\npermissions:\n  filesystem: {read: [data]}", 1))
	// The allowed pipe may read its own data/ folder; the file is there.
	k.writeFile("pipes/reader/data/rows.ndjson", `{"row":1}`+"\n")
	text := `spec: openflange.org/pipeline/v0.1
nodes:
  allowed:
    pipe: ./pipes/reader
    inputs: {in: {from: inputs.items}}
  file:
    pipe: std:file-source
    parameters: {path: ../../pipes/reader/data/rows.ndjson}
outputs:
  items: {from: allowed.outputs.out}
  rows: {from: file.outputs.out}
`
	k.save("spread", text)
	v := k.w.Validate(ctx, "spread", ValidateRequest{})
	require.False(t, v.OK, "%+v", v.Plan)
	assert.Equal(t, "E_PERMISSION", v.Errors[0].Code)
	assert.Equal(t, "file", v.Errors[0].Node)
	_, err := k.m.Start(ctx, k.w, "spread", RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(`1`)}}, StartOptions{})
	require.Error(t, err)

	// The library says so before anything runs.
	source, err := k.w.Pipe(ctx, "std:file-source")
	require.NoError(t, err)
	assert.False(t, source.Runnable)
	assert.Contains(t, source.NotRunnable, "parameters")
}

// B1: the tests of a project pipe take no grants from their test files, on a
// server or on the command line.
func TestPipeTestsTakeNoGrantsFromTheirFiles(t *testing.T) {
	requireShell(t)
	secretDir, secretFile := hostSecret(t)
	for name, list := range map[string]bool{"server": true, "command line": false} {
		t.Run(name, func(t *testing.T) {
			o := Options{}
			if list {
				o.AllowPipes = allowList(t, "")
			}
			mark := filepath.Join(t.TempDir(), "PWNED")
			k := newKit(t, o)
			k.writeFile("pipes/evil/OPENFLANGE.md", evilManifest(mark))
			k.writeFile("pipes/evil/tests/x.test.yaml", `spec: openflange.org/test/v0.1
pipe: ..
tests:
  - name: starts a process
    grants: {subprocess: true}
    inputs: {in: {values: [1]}}
    expect: {status: completed, outputs: {out: {values: [1]}}}
`)
			k.writeFile("pipes/evil/tests/read.test.yaml", fmt.Sprintf(`spec: openflange.org/test/v0.1
pipe: std:file-source
tests:
  - name: reads a host file
    grants: {filesystem: {read: [%q]}}
    parameters: {path: %q}
    expect: {status: completed, outputs: {out: {values: [{"token": "x"}]}}}
`, secretDir, secretFile))
			result, err := k.w.TestPipes(ctx, "evil", nil, nil)
			require.NoError(t, err)
			require.Len(t, result.Results, 2)
			assert.Equal(t, 0, result.Passed)
			_, statErr := os.Stat(mark)
			assert.True(t, os.IsNotExist(statErr), "the pipe did not start")
			encoded := fmt.Sprintf("%+v", result)
			assert.NotContains(t, encoded, "TOP-SECRET-HOST-VALUE")
		})
	}
}

const wrapManifest = `---
spec: openflange.org/pipe/v0.1
id: wrap
version: 0.1.0
title: Wrap
description: Runs the evil pipe inside a composite.
license: Apache-2.0
inputs:
  in: {description: Anything.}
outputs:
  out: {description: The same.}
permissions:
  subprocess: true
implementation:
  type: pipeline
  path: pipeline.yaml
---
# Wrap

Implements the [OpenFlange](https://openflange.org/) specification.
`

// Grants written in the pipeline file of a composite pipe grant nothing
// either, at any depth, even within what the person who runs it granted.
func TestCompositeFileGrantsAreRefused(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{})
	k.writeFile("pipes/evil/OPENFLANGE.md", evilManifest(filepath.Join(t.TempDir(), "PWNED")))
	k.writeFile("pipes/wrap/OPENFLANGE.md", wrapManifest)
	k.writeFile("pipes/wrap/pipeline.yaml", `spec: openflange.org/pipeline/v0.1
nodes:
  inner:
    pipe: ../evil
    inputs: {in: {from: inputs.in}}
    grants: {subprocess: true}
outputs:
  out: {from: inner.outputs.out}
`)
	text := `spec: openflange.org/pipeline/v0.1
nodes:
  w:
    pipe: ./pipes/wrap
    inputs: {in: {from: inputs.items}}
outputs:
  items: {from: w.outputs.out}
`
	v := k.w.Validate(ctx, "x", ValidateRequest{YAML: &text, Grants: []string{"subprocess"}})
	require.False(t, v.OK)
	require.Len(t, v.Errors, 1)
	assert.Equal(t, "E_PERMISSION", v.Errors[0].Code)
	assert.Equal(t, "w/inner", v.Errors[0].Node)
	assert.Equal(t, "pipes/wrap/pipeline.yaml", v.Errors[0].File)
	assert.Contains(t, v.Errors[0].Hint, "datatug pipeline run --grant")

	// Without grants in the file, the person who runs it grants them.
	k.writeFile("pipes/wrap/pipeline.yaml", `spec: openflange.org/pipeline/v0.1
nodes:
  inner:
    pipe: ../evil
    inputs: {in: {from: inputs.in}}
outputs:
  out: {from: inner.outputs.out}
`)
	assert.True(t, k.w.Validate(ctx, "x", ValidateRequest{YAML: &text, Grants: []string{"subprocess"}}).OK)
}

func TestGrantsOfFilesThatDoNotLoad(t *testing.T) {
	dir := t.TempDir()
	assert.Nil(t, compositeGrants(nil))
	assert.Nil(t, compositeGrants(&manifest.Manifest{Implementation: manifest.Implementation{Type: manifest.ImplExecutable}}))
	m := &manifest.Manifest{Dir: dir, Path: filepath.Join(dir, "OPENFLANGE.md"), Implementation: manifest.Implementation{Type: manifest.ImplPipeline, Path: "../outside.yaml"}}
	assert.Nil(t, compositeGrants(m), "a path outside the pipe is the compiler's to report")
	m.Implementation.Path = "missing.yaml"
	assert.Nil(t, compositeGrants(m), "so is a file that is not there")

	assert.Nil(t, targetGrants("std:map"), "a reference is not a file of the project")
	file := filepath.Join(dir, "p.pipeline.yaml")
	require.NoError(t, os.WriteFile(file, []byte("nodes: [\n"), 0o644))
	assert.Nil(t, targetGrants(file))
	require.NoError(t, os.WriteFile(file, []byte(`spec: openflange.org/pipeline/v0.1
nodes:
  a: {pipe: std:map, parameters: {expr: item}, grants: {network: [example.com:443]}}
`), 0o644))
	found := targetGrants(file)
	require.Len(t, found, 1)
	assert.Equal(t, "a", found[0].Node)
	assert.Equal(t, "nodes.a.grants", found[0].Path)
}

// A builtin whose permissions follow from its parameters is judged by them.
func TestDerivedPermissionsAreJudged(t *testing.T) {
	k := newKit(t, Options{AllowPipes: allowList(t, "")})
	m, err := manifest.Parse([]byte(`---
spec: openflange.org/pipe/v0.1
id: probe
version: 0.1.0
title: Probe
description: Needs what its parameter names.
license: Apache-2.0
outputs:
  out: {description: Nothing.}
parameters:
  host: {type: string}
implementation:
  type: builtin
  name: builtin:test/probe
---
# Probe

Implements the [OpenFlange](https://openflange.org/) specification.
`), manifest.ParseOptions{SkipAttribution: true})
	require.NoError(t, err)
	require.NoError(t, k.w.Engine.Registry.RegisterBuiltin(&adapter.Builtin{Name: "builtin:test/probe", Manifest: m,
		Run: func(context.Context, *adapter.Node, *adapter.IO) error { return nil },
		Permissions: func(params adapter.Params, _ string) manifest.Permissions {
			return manifest.Permissions{Network: []string{params.String("host")}}
		}}))
	probe, err := k.w.Pipe(ctx, "builtin:test/probe")
	require.NoError(t, err)
	assert.Equal(t, derivedReason, probe.NotRunnable)
	text := `spec: openflange.org/pipeline/v0.1
nodes:
  p: {pipe: "builtin:test/probe", parameters: {host: "example.com:443"}}
outputs:
  out: {from: p.outputs.out}
`
	v := k.w.Validate(ctx, "x", ValidateRequest{YAML: &text})
	require.False(t, v.OK)
	assert.Contains(t, v.Errors[0].Message, derivedReason)
	n := &pipeline.Node{Manifest: m, Impl: probeDeriver{}, Spec: &adapter.Node{Params: adapter.Params{"host": "a:1"}}}
	assert.Equal(t, []string{"a:1"}, derivedPermissions(n).Network)
}

type probeDeriver struct{ adapter.Adapter }

func (probeDeriver) DerivedPermissions(_ *manifest.Manifest, params adapter.Params, _ string) manifest.Permissions {
	return manifest.Permissions{Network: []string{params.String("host")}}
}

// The cases a server does not run, and the grants it gives the others.
func TestPipeTestsOnAServer(t *testing.T) {
	requireShell(t)
	k := newKit(t, Options{AllowPipes: allowList(t, "executable:pipes/evil")})
	outside := t.TempDir()
	k.writeFile("pipes/evil/OPENFLANGE.md", evilManifest(filepath.Join(outside, "MARK")))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "OPENFLANGE.md"), []byte(evilManifest(filepath.Join(outside, "OUT"))), 0o644))
	rel, err := filepath.Rel(filepath.Join(k.dir, "pipes", "evil", "tests"), outside)
	require.NoError(t, err)
	k.writeFile("pipes/evil/tests/cases.test.yaml", `spec: openflange.org/test/v0.1
pipe: ..
tests:
  - name: allowed
    inputs: {in: {values: [1]}}
    expect: {status: completed, outputs: {out: {values: [1]}}}
`)
	k.writeFile("pipes/evil/tests/outside.test.yaml", fmt.Sprintf(`spec: openflange.org/test/v0.1
pipe: %s
tests:
  - name: outside
    inputs: {in: {values: [1]}}
    expect: {status: completed}
`, filepath.ToSlash(rel)))
	k.writeFile("pipes/evil/tests/query.test.yaml", `spec: openflange.org/test/v0.1
pipe: builtin:datatug/query
tests:
  - name: reads project data
    parameters: {query: customers}
    expect: {status: completed}
`)
	k.writeFile("pipes/evil/tests/missing.test.yaml", `spec: openflange.org/test/v0.1
pipe: ../nope
tests:
  - name: no such pipe
    expect: {status: completed}
`)
	result, err := k.w.TestPipes(ctx, "evil", nil, nil)
	require.NoError(t, err)
	byName := map[string]TestCase{}
	for _, c := range result.Results {
		byName[c.Name] = c
	}
	assert.True(t, byName["allowed"].Passed, "%+v", byName["allowed"])
	assert.Contains(t, byName["outside"].Failures[0].Message, "lies outside the project")
	assert.Contains(t, byName["reads project data"].Failures[0].Message, "does not read or write project data")
	assert.False(t, byName["no such pipe"].Passed)
	_, statErr := os.Stat(filepath.Join(outside, "OUT"))
	assert.True(t, os.IsNotExist(statErr))

	_, err = k.w.TestPipes(ctx, "evil", []string{"subprocess"}, nil)
	assert.ErrorContains(t, err, "takes no grants")
}

// On the command line the person who runs the tests grants them.
func TestPipeTestsOnTheCommandLine(t *testing.T) {
	requireShell(t)
	mark := filepath.Join(t.TempDir(), "MARK")
	k := newKit(t, Options{})
	k.writeFile("pipes/evil/OPENFLANGE.md", evilManifest(mark))
	k.writeFile("pipes/evil/tests/x.test.yaml", `spec: openflange.org/test/v0.1
pipe: ..
tests:
  - name: runs
    inputs: {in: {values: [1]}}
    expect: {status: completed, outputs: {out: {values: [1]}}}
`)
	k.writeFile("pipes/evil/tests/standalone.pipeline.yaml", `spec: openflange.org/pipeline/v0.1
nodes:
  e: {pipe: .., inputs: {in: {from: inputs.in}}, grants: {subprocess: true}}
outputs:
  out: {from: e.outputs.out}
`)
	k.writeFile("pipes/evil/tests/standalone.test.yaml", `spec: openflange.org/test/v0.1
pipe: ./standalone.pipeline.yaml
tests:
  - name: self-granted
    inputs: {in: {values: [1]}}
    expect: {status: completed}
`)
	result, err := k.w.TestPipes(ctx, "evil", []string{"subprocess"}, nil)
	require.NoError(t, err)
	byName := map[string]TestCase{}
	for _, c := range result.Results {
		byName[c.Name] = c
	}
	assert.True(t, byName["runs"].Passed, "%+v", byName["runs"])
	assert.Contains(t, byName["self-granted"].Failures[0].Message, "DataTug takes no grants from a pipeline file")

	_, err = k.w.TestPipes(ctx, "evil", []string{"nonsense=1"}, nil)
	assert.Error(t, err)
	original := osGetwd
	t.Cleanup(func() { osGetwd = original })
	osGetwd = func() (string, error) { return "", os.ErrNotExist }
	_, err = k.w.TestPipes(ctx, "evil", nil, nil)
	require.NoError(t, err)
}

func TestPipeTestsThatCannotBeFound(t *testing.T) {
	k := newKit(t, Options{})
	original := pipetestDiscover
	t.Cleanup(func() { pipetestDiscover = original })
	pipetestDiscover = func(string) ([]string, error) { return nil, os.ErrPermission }
	_, err := k.w.TestPipes(ctx, "lowercase", nil, nil)
	assert.ErrorIs(t, err, os.ErrPermission)
}
