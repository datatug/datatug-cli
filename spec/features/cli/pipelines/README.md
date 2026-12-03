---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Pipelines

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipelines?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipelines?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipelines?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipelines?op=request-change) |

**Status:** Draft
**Source Ideas:** —

## Summary

`datatug pipelines` (alias `pipeline`) lists, shows, validates and runs the [OpenFlange](https://openflange.org) pipelines of a project (`pipelines/<id>/pipeline.yaml`), with the project's databases as sources: a `builtin:datatug/query` node reads through the same session, policies and labels as [`datatug query run`](../query/README.md). `datatug pipelines datasets` manages pipeline datasets: named outputs of a run that DataTug keeps in DuckDB files outside the project.

## Synopsis

```
datatug pipelines list     [--json] [--project <id>]
datatug pipelines show     <id> [--json]
datatug pipelines validate <id> [--plan] [--param name=value]... [--grant <grant>]... [--json]
datatug pipelines run      <id> [--param name=value]... [--grant <grant>]... [--input name=<file|->]... [--output name=<file|->]...
                           [--as <principal>] [--role <r>]... [--group <g>]... [--env <environment>] [--allow-opaque-sql] [--quiet] [--json]
datatug pipelines datasets list    [--json]
datatug pipelines datasets show    <name> [--rows <n>] [--json]
datatug pipelines datasets refresh <name> [--param name=value]... [session flags]
```

## Behavior

#### REQ: validate

`validate` MUST compile the pipeline without running it and report every finding as `CODE: message (file:line:column, path)` with its hint; it exits 1 when the pipeline is not valid and 2 when the id or a flag is wrong. `--plan` prints the nodes in execution order with adapter and location, and every edge with its media type.

#### REQ: run

`run` MUST start the pipeline, stream records between nodes and exit 0 only when every node completed. Inputs and outputs are NDJSON files or `-`; a pipeline with exactly one output writes it to stdout when it is not bound. On a terminal a status line shows progress; at the end a table shows state, records in and out and duration per node, on stderr. A failed node exits 1 with its finding and names the node; outputs already written are kept and reported as partial. Ctrl-C cancels the run and exits 130.

#### REQ: query-path

A `builtin:datatug/query` node MUST read through the path of `datatug query run`: the session flags select the principal, native SQL runs only where a policy grants it, and policy notes are logged on the node. A pipeline never reads the environment or a secret of the host unless a binding names it.

#### REQ: datasets

A `builtin:datatug/dataset` node MUST write its input atomically to a DuckDB file below `~/.datatug/pipeline-datasets/<project key>/` with a provenance record (pipeline, node, run, pipeline hash, sources). `datasets list` shows rows, age and whether the dataset is stale (the pipeline changed or is gone); `show` prints provenance and, with `--rows`, rows; `refresh` runs the pipeline that wrote the dataset. Without cgo the dataset pipes are reported as unsupported and everything else works.

#### REQ: json

Every subcommand MUST accept `--json` and then print one JSON document on stdout, the same shape the server answers (`docs/pipelines-api.md`), also on failure.

## Privacy

A run reads only what its query nodes name, under the session's policies. Pipeline datasets hold rows of the project's databases; they are stored outside the project and outside any Git working tree, with private permissions, and are never sent anywhere.

## Acceptance Criteria

### AC: pipelines-commands

**Requirements:** pipelines#req:validate, pipelines#req:run, pipelines#req:query-path, pipelines#req:json

`apps/datatugapp/commands/cmd_pipelines_test.go` runs a pipeline over the SQLite database of the hermetic demo project through the query path, with outputs to stdout and to a file, the terminal status line, `--json` and `--quiet`; validates a broken pipeline and checks the finding's location and hint; runs a failing pipeline (exit 1), an interrupted one (exit 130) and wrong flags (exit 2).

### AC: pipeline-datasets

**Requirements:** pipelines#req:datasets

`apps/datatugapp/commands/cmd_pipelines_datasets_cgo_test.go` writes two datasets, lists and shows them with provenance, sees them stale after the pipeline changes, and refreshes one. `pkg/pipelines/datasets_cgo_test.go` joins two datasets with a window function in DuckDB.

## Open Questions

- The repository convention asks for singular command groups; the plural name is the primary one here and the singular an alias. Which is primary?
- "Pipeline dataset" is a working name, next to the existing `datatug datasets` (recordset definitions). Is it the name to keep?
- A stored dataset holds the rows its writer was allowed to read; a later session with a narrower policy can read it. Should datasets be bound to the principal that wrote them?
- Approval of this Feature is pending: it was written with the implementation.

---
*This document follows the https://specscore.md/feature-specification*
