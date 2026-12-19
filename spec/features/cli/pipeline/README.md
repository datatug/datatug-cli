---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Pipelines

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipeline?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipeline?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipeline?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/pipeline?op=request-change) |

**Status:** Draft
**Source Ideas:** —

## Summary

`datatug pipeline` (the plural `datatug pipelines` is a hidden alias) lists, shows, validates and runs the [OpenFlange](https://openflange.org) pipelines of a project (`pipelines/<id>/pipeline.yaml`), with the project's databases as sources: a `builtin:datatug/query` node reads through the same session, policies and labels as [`datatug query run`](../query/README.md). `datatug pipeline dataset` manages pipeline datasets: named outputs of a run that DataTug keeps in DuckDB files outside the project.

## Synopsis

```
datatug pipeline list     [--json] [--project <id>]
datatug pipeline show     <id> [--json]
datatug pipeline validate <id> [--plan] [--param name=value]... [--grant <grant>]... [--json]
datatug pipeline run      <id> [--param name=value]... [--grant <grant>]... [--input name=<file|->]... [--output name=<file|->]...
                           [--as <principal>] [--role <r>]... [--group <g>]... [--env <environment>] [--allow-opaque-sql] [--quiet] [--json]
datatug pipeline dataset list    [--json]
datatug pipeline dataset show    <name> [--rows <n>] [--json]
datatug pipeline dataset refresh <name> [--param name=value]... [session flags]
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

#### REQ: dataset-access

A pipeline dataset MUST record the session that wrote it: the principal and a fingerprint of its access policies. Its rows (`dataset show --rows`, a `builtin:datatug/dataset-source` node, the server's rows route) MUST be readable only under a session with the same fingerprint, or by the local owner of the project (the person at the terminal; on the server never an agent); otherwise the read is refused with `E_PERMISSION` (exit 4, HTTP 403). The list and the metadata stay visible, with `readable` and the reason. A dataset without such a record is readable by the local owner only.

#### REQ: drafts

A pipeline saved over the server MUST validate, unless the request keeps it as a draft (`draft: true`). A draft is marked in `pipeline.layout.yaml` (`x-datatug-draft: true`), is listed, shown and validated as a draft (warning `W_DRAFT`), and MUST NOT run: `run` and `dataset refresh` refuse it until it is saved again and validates. The command line has no save command: it reads the files of the project.

#### REQ: json

Every subcommand MUST accept `--json` and then print one JSON document on stdout, the same shape the server answers (`docs/pipelines-api.md`), also on failure.

## Privacy

A run reads only what its query nodes name, under the session's policies. Pipeline datasets hold rows of the project's databases; they are stored outside the project and outside any Git working tree, with private permissions, and are never sent anywhere.

## Acceptance Criteria

### AC: pipelines-commands

**Requirements:** pipeline#req:validate, pipeline#req:run, pipeline#req:query-path, pipeline#req:json

`apps/datatugapp/commands/cmd_pipelines_test.go` runs a pipeline over the SQLite database of the hermetic demo project through the query path, with outputs to stdout and to a file, the terminal status line, `--json` and `--quiet`; validates a broken pipeline and checks the finding's location and hint; runs a failing pipeline (exit 1), an interrupted one (exit 130) and wrong flags (exit 2).

### AC: pipeline-datasets

**Requirements:** pipeline#req:datasets, pipeline#req:dataset-access, pipeline#req:drafts

`apps/datatugapp/commands/cmd_pipelines_datasets_cgo_test.go` writes two datasets, lists and shows them with provenance, sees them stale after the pipeline changes, and refreshes one. `pkg/pipelines/datasets_cgo_test.go` joins two datasets with a window function in DuckDB and refuses the rows to a session other than the writer's; `pkg/server/endpoints/pipelines_test.go` saves, lists, refuses to run and clears a draft.

## Open Questions

- "Pipeline dataset" is a working name, next to the existing `datatug datasets` (recordset definitions). Is it the name to keep?
- Datasets are bound to the session that wrote them (REQ: dataset-access), the smallest rule that fits the policy model. To confirm: the local owner reads all; deleting a dataset is not bound.
- Approval of this Feature is pending: it was written with the implementation.

---
*This document follows the https://specscore.org/feature-specification*
