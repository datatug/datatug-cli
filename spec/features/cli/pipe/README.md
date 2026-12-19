---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Pipes

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipe?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipe?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipe?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipe?op=request-change) |

**Status:** Draft
**Source Ideas:** —

## Summary

`datatug pipe` (the plural `datatug pipes` is a hidden alias) works with the [OpenFlange](https://openflange.org) pipes a project can put into a pipeline: the standard library (`std:*`), the DataTug builtins (`builtin:datatug/query`, `builtin:datatug/dataset`, `builtin:datatug/dataset-source`) and the pipes of the project's `pipes/` folder. It lists them with their contracts, validates and tests project pipes, searches a registry and imports a registry pipe into the project with a lockfile pin.

## Synopsis

```
datatug pipe list     [--source std|builtin|project] [--json] [--project <id>]
datatug pipe show     <ref> [--json]
datatug pipe validate [id...] [--json]
datatug pipe test     [id] [--grant <permission>]... [--json]
datatug pipe search   [text] [--language <l>] [--runtime <r>] [--license <l>] [--deprecated] [--limit <n>] [--registry <index>] [--offline] [--json]
datatug pipe import   <publisher>/<name>[@<range>] [--as <id>] [--replace] [--registry <index>] [--offline] [--json]
```

## Behavior

#### REQ: library

`list` MUST print every pipe the host knows with its reference, kind and where it runs, and MUST say on stderr which pipes cannot run on this host and why. `show` MUST print the contract of one pipe: ports with kind and media types, parameters with type, default and constraints, implementation, and for an imported pipe its pin. A reference that names nothing exits 2 with a `did you mean` hint.

#### REQ: validate-and-test

`validate` MUST report every finding as `CODE: message (file:line:column, path)` with its hint on stderr and exit 1 when a pipe is not valid. `test` MUST run the test files of the pipes, print one line per case and exit 1 when a case fails. A case MUST take its permissions only from `--grant` (as `pipeline run`), never from the `grants:` of its test file, and MUST run without the variables and secrets of the environment; a case whose target needs a permission that was not granted, or whose pipeline file writes `grants:`, does not run and is reported with the reason.

#### REQ: registry

`search` reads the registry index named by `--registry`, else `$OPENFLANGE_REGISTRY`, else the public index; with `--offline` it reads only a local index. `import` MUST copy the files of the resolved pipe into `pipes/<id>/`, record reference, version, revision and integrity in `openflange.lock.yaml`, and write nothing when the pipe cannot be fetched or verified. A later change of an imported file is reported by validation as `E_LOCK`.

#### REQ: json

Every subcommand MUST accept `--json` and then print one JSON document on stdout, the same shape the server answers (`docs/pipelines-api.md`), also on failure.

## Privacy

`search` and `import` fetch only the registry index and the named pipe; no project content is sent. Nothing else in this command uses the network.

## Acceptance Criteria

### AC: pipes-commands

**Requirements:** pipe#req:library, pipe#req:validate-and-test, pipe#req:registry, pipe#req:json

`apps/datatugapp/commands/cmd_pipelines_test.go` (`TestPipesCommands`, `TestPipesSearchAndImport`) lists, shows, validates and tests the pipes of a hermetic project, including a failing test file, a broken implementation and a broken manifest, and searches a local index. `pkg/pipelines/library_test.go` imports from a local Git registry and detects a modified import.

## Open Questions

- Approval of this Feature is pending: it was written with the implementation.

---
*This document follows the https://specscore.org/feature-specification*
