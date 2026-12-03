---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Pipes

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipes?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipes?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipes?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipes?op=request-change) |

**Status:** Draft
**Source Ideas:** —

## Summary

`datatug pipes` (alias `pipe`) works with the [OpenFlange](https://openflange.org) pipes a project can put into a pipeline: the standard library (`std:*`), the DataTug builtins (`builtin:datatug/query`, `builtin:datatug/dataset`, `builtin:datatug/dataset-source`) and the pipes of the project's `pipes/` folder. It lists them with their contracts, validates and tests project pipes, searches a registry and imports a registry pipe into the project with a lockfile pin.

## Synopsis

```
datatug pipes list     [--source std|builtin|project] [--json] [--project <id>]
datatug pipes show     <ref> [--json]
datatug pipes validate [id...] [--json]
datatug pipes test     [id] [--json]
datatug pipes search   [text] [--language <l>] [--runtime <r>] [--license <l>] [--deprecated] [--limit <n>] [--registry <index>] [--offline] [--json]
datatug pipes import   <publisher>/<name>[@<range>] [--as <id>] [--replace] [--registry <index>] [--offline] [--json]
```

## Behavior

#### REQ: library

`list` MUST print every pipe the host knows with its reference, kind and where it runs, and MUST say on stderr which pipes cannot run on this host and why. `show` MUST print the contract of one pipe: ports with kind and media types, parameters with type, default and constraints, implementation, and for an imported pipe its pin. A reference that names nothing exits 2 with a `did you mean` hint.

#### REQ: validate-and-test

`validate` MUST report every finding as `CODE: message (file:line:column, path)` with its hint on stderr and exit 1 when a pipe is not valid. `test` MUST run the test files of the pipes, print one line per case and exit 1 when a case fails.

#### REQ: registry

`search` reads the registry index named by `--registry`, else `$OPENFLANGE_REGISTRY`, else the public index; with `--offline` it reads only a local index. `import` MUST copy the files of the resolved pipe into `pipes/<id>/`, record reference, version, revision and integrity in `openflange.lock.yaml`, and write nothing when the pipe cannot be fetched or verified. A later change of an imported file is reported by validation as `E_LOCK`.

#### REQ: json

Every subcommand MUST accept `--json` and then print one JSON document on stdout, the same shape the server answers (`docs/pipelines-api.md`), also on failure.

## Privacy

`search` and `import` fetch only the registry index and the named pipe; no project content is sent. Nothing else in this command uses the network.

## Acceptance Criteria

### AC: pipes-commands

**Requirements:** pipes#req:library, pipes#req:validate-and-test, pipes#req:registry, pipes#req:json

`apps/datatugapp/commands/cmd_pipelines_test.go` (`TestPipesCommands`, `TestPipesSearchAndImport`) lists, shows, validates and tests the pipes of a hermetic project, including a failing test file, a broken implementation and a broken manifest, and searches a local index. `pkg/pipelines/library_test.go` imports from a local Git registry and detects a modified import.

## Open Questions

- The repository convention asks for singular command groups; the plural name is the primary one here and the singular an alias. Which is primary?
- Approval of this Feature is pending: it was written with the implementation.

---
*This document follows the https://specscore.md/feature-specification*
