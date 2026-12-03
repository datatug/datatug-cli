package pipelines

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/openflange/openflange-go/manifest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const passManifest = `---
spec: openflange.org/pipe/v0.1
id: pass
version: 0.1.0
title: Pass
description: Copies its input with the program cat.
license: Apache-2.0
inputs:
  in: {description: Anything.}
outputs:
  out: {description: The same.}
implementation:
  type: executable
  command: [cat]
---
# Pass

Implements the [OpenFlange](https://openflange.org/) specification.
`

const passPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  copy:
    pipe: ./pipes/pass
    inputs: {in: {from: inputs.items}}
  lower:
    pipe: ./pipes/lowercase
    inputs: {text: {from: copy.outputs.out}}
outputs:
  items: {from: lower.outputs.text}
`

func allowList(t *testing.T, value string) *pipeallow.List {
	t.Helper()
	var entries []pipeallow.Entry
	if value != "" {
		parsed, err := pipeallow.Parse(value, "--allow-pipes")
		require.NoError(t, err)
		entries = parsed
	}
	return pipeallow.Config{All: entries}.For("proj", "")
}

// On a host with an allow-list a pipe that starts a process runs only when
// the operator named it, and a caller's grants change nothing.
func TestAllowListDecidesWhichPipesRunWithPermissions(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("the fixture pipe runs the program cat")
	}
	k := newKit(t, Options{})
	require.NoError(t, os.MkdirAll(filepath.Join(k.dir, "pipes", "pass"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(k.dir, "pipes", "pass", "OPENFLANGE.md"), []byte(passManifest), 0o644))
	queries, datasets := k.w.opts.Queries, k.w.opts.Datasets
	open := func(list *pipeallow.List) {
		k.open(Options{Queries: queries, Datasets: datasets, AllowPipes: list, Access: Access{Operator: true}})
	}
	text := passPipeline
	input := RunRequest{Inputs: map[string][]json.RawMessage{"items": rawItems(`"ABC"`)}}

	// The caller grants (the command line): refused without the grant, runs with it.
	open(nil)
	_, err := k.w.SavePipeline(ctx, "pass", SavePipelineRequest{YAML: &text})
	require.NoError(t, err)
	library, err := k.w.Library(ctx)
	require.NoError(t, err)
	assert.False(t, library.AllowPipesEnforced)
	assert.Nil(t, library.AllowPipes)
	without := k.w.Validate(ctx, "pass", ValidateRequest{})
	require.False(t, without.OK)
	assert.Equal(t, "E_PERMISSION", without.Errors[0].Code)
	assert.True(t, k.w.Validate(ctx, "pass", ValidateRequest{Grants: []string{"subprocess"}}).OK)

	// An empty allow-list: not runnable, with the flag that would allow it.
	open(allowList(t, ""))
	library, err = k.w.Library(ctx)
	require.NoError(t, err)
	assert.True(t, library.AllowPipesEnforced)
	assert.Empty(t, library.AllowPipes)
	pass, err := k.w.Pipe(ctx, "./pipes/pass")
	require.NoError(t, err)
	assert.Equal(t, "executable", pass.Runtime)
	assert.True(t, pass.Supported)
	assert.False(t, pass.Runnable)
	assert.Equal(t, "it runs as executable and needs subprocess; the operator of this host has not allowed it", pass.NotRunnable)
	assert.Equal(t, "--allow-pipes=executable:pipes/pass", pass.AllowWith)
	lower, err := k.w.Pipe(ctx, "./pipes/lowercase")
	require.NoError(t, err)
	assert.True(t, lower.Runnable, "a pipe that needs no permission needs no entry")
	assert.Equal(t, "expression", lower.Runtime)
	assert.Empty(t, lower.AllowWith)

	refused := k.w.Validate(ctx, "pass", ValidateRequest{})
	require.False(t, refused.OK)
	require.Len(t, refused.Errors, 1)
	assert.Equal(t, "E_PERMISSION", refused.Errors[0].Code)
	assert.Equal(t, "copy", refused.Errors[0].Node)
	assert.Contains(t, refused.Errors[0].Message, `node "copy": the pipe ./pipes/pass does not run on this host: it runs as executable and needs subprocess`)
	assert.Contains(t, refused.Errors[0].Hint, "`--allow-pipes=executable:pipes/pass`")
	// A run is refused before anything starts, whatever grants its caller sends.
	_, err = k.m.Start(ctx, k.w, "pass", RunRequest{Inputs: input.Inputs, Grants: []string{"subprocess"}}, StartOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not run on this host")
	assert.Empty(t, k.m.List(""), "no run was created")
	assert.False(t, k.w.Validate(ctx, "pass", ValidateRequest{Grants: []string{"subprocess"}}).OK, "nor does a validation take them")

	// Entries that name another runtime or another pipe do not allow it.
	for _, other := range []string{"python", "http", "executable:pipes/other", "python:pipes/pass"} {
		open(allowList(t, other))
		assert.False(t, k.w.Validate(ctx, "pass", ValidateRequest{}).OK, other)
	}

	// Allowed by its folder, or by its runtime: it runs with what it declares.
	for _, allowed := range []string{"executable:pipes/pass", "executable", "python,executable:./pipes/pass/"} {
		open(allowList(t, allowed))
		pass, err = k.w.Pipe(ctx, "./pipes/pass")
		require.NoError(t, err)
		assert.True(t, pass.Runnable, allowed)
		assert.Empty(t, pass.NotRunnable)
		require.True(t, k.w.Validate(ctx, "pass", ValidateRequest{}).OK, allowed)
		run, status := k.run("pass", input)
		require.Equal(t, StateCompleted, status.State, "%s: %+v", allowed, status.Error)
		preview, err := run.Preview("", DirectionOutputs, "items")
		require.NoError(t, err)
		assert.Equal(t, []string{`"abc"`}, strs(preview))
	}
	library, err = k.w.Library(ctx)
	require.NoError(t, err)
	assert.Equal(t, []AllowedPipes{{Entry: "python", Source: "--allow-pipes", Scope: "all"}, {Entry: "executable:pipes/pass", Source: "--allow-pipes", Scope: "all"}}, library.AllowPipes)

	// A pipeline that is not valid is reported as such, not as a refusal.
	broken := "nodes: ["
	open(allowList(t, ""))
	invalid := k.w.Validate(ctx, "pass", ValidateRequest{YAML: &broken})
	require.False(t, invalid.OK)
	assert.NotEqual(t, "E_PERMISSION", invalid.Errors[0].Code)
}

func TestPlaceOfPipeAndNotAllowed(t *testing.T) {
	k := newKit(t, Options{AllowPipes: allowList(t, "python:pipes/score/score.py,r:pipes/stats")})
	script := func(language, dir, file string) *manifest.Manifest {
		return &manifest.Manifest{Dir: dir, Implementation: manifest.Implementation{Type: manifest.ImplScript, Language: language, Path: file}}
	}
	inside := script("python", filepath.Join(k.dir, "pipes", "score"), "score.py")
	dir, file := k.w.placeOfPipe(inside)
	assert.Equal(t, "pipes/score", dir)
	assert.Equal(t, "pipes/score/score.py", file)
	reason, flag := k.w.notAllowed(inside)
	assert.Empty(t, reason+flag, "allowed by its script file")
	reason, flag = k.w.notAllowed(script("python", filepath.Join(k.dir, "pipes", "score"), "other.py"))
	assert.Contains(t, reason, "it runs as python and needs subprocess")
	assert.Equal(t, "--allow-pipes=python:pipes/score", flag)
	reason, _ = k.w.notAllowed(script("r", filepath.Join(k.dir, "pipes", "stats"), "stats.R"))
	assert.Empty(t, reason, "allowed by its folder")

	// A pipe outside the project (a fetched one) has no place in it: only a broad entry allows it.
	outside := script("python", filepath.Join(filepath.Dir(k.dir), "cache", "score"), "score.py")
	dir, file = k.w.placeOfPipe(outside)
	assert.Empty(t, dir+file)
	reason, flag = k.w.notAllowed(outside)
	assert.NotEmpty(t, reason)
	assert.Equal(t, "--allow-pipes=python", flag)
	dir, _ = k.w.placeOfPipe(script("python", "", "x.py"))
	assert.Empty(t, dir)

	// What runs inside the host needs no entry; a composite is judged by its nodes.
	for _, m := range []*manifest.Manifest{
		{Implementation: manifest.Implementation{Type: manifest.ImplScript, Language: "starlark", Path: "x.star"}},
		{Implementation: manifest.Implementation{Type: manifest.ImplPipeline, Path: "pipeline.yaml"}, Permissions: manifest.Permissions{Subprocess: true}},
	} {
		reason, _ = k.w.notAllowed(m)
		assert.Empty(t, reason)
	}
	// A pipe of the host that declares a permission is not one the list can name: no flag is offered.
	asking := &manifest.Manifest{Implementation: manifest.Implementation{Type: manifest.ImplScript, Language: "starlark", Path: "x.star"},
		Permissions: manifest.Permissions{Network: []string{"api.example.com:443"}}}
	reason, flag = k.w.notAllowed(asking)
	assert.Contains(t, reason, "it runs as starlark and declares network")
	assert.Contains(t, reason, "datatug pipeline run --grant")
	assert.Empty(t, flag, "no entry names the runtime starlark")
	remote := &manifest.Manifest{Implementation: manifest.Implementation{Type: manifest.ImplHTTP, URL: "https://api.example.com/pipes"}}
	reason, flag = k.w.notAllowed(remote)
	assert.Contains(t, reason, "it runs as http and needs")
	assert.Contains(t, reason, "api.example.com")
	assert.Equal(t, "--allow-pipes=http", flag)
}
