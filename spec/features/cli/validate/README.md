---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Validate

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/validate?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/validate?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/validate?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/validate?op=request-change) |

**Status:** Implementing
**Source Ideas:** —

## Summary

`datatug validate` loads a DataTug project (or a multi-project repo root) from disk and runs the project's structural validation. Reports the first validation error encountered, or exits `0` if the project is structurally sound.

## Synopsis

```
datatug validate [--dir <path>] [-d <path>]
```

## Problem

DataTug projects are versionable file trees. Like any file format, the on-disk representation can become inconsistent — a referenced FK target may have been renamed, an environment may reference a DB server that no longer exists, a JSON file may be missing a required field. A pre-commit / CI check needs a one-liner that says "yes this project is valid" or "no, here's what's wrong".

`datatug validate` is that one-liner. It also supports a multi-project layout: if the directory contains a repo-root file listing several project subdirectories, each is validated in turn.

## Behavior

### Multi-project repo support

#### REQ: repo-root-multi-project

If the supplied directory contains a repo-root file (loaded via `filestore.LoadRootDatatugFile`), `datatug validate` MUST iterate over every project path listed and validate each one. Validation MUST stop and return on the first failure, naming the project index and path.

#### REQ: single-project-fallback

If no repo-root file is present (the loader returns `os.IsNotExist`), `datatug validate` MUST validate the directory as a single project.

### Project loading

#### REQ: loads-via-project-store

Each project MUST be loaded via the standard project store (`v.store.GetProjectStore(v.projectID).LoadProject`). Direct file reads bypassing the store are NOT permitted.

### Validation

#### REQ: delegates-to-project-validate

Validation logic MUST be delegated to `project.Validate()` on the loaded `datatug.Project` value. The CLI command does NOT implement validation rules itself; it is a thin entry point. Rules are owned by `pkg/datatug-core`.

#### REQ: environments-summary-in-sync

After `project.Validate()` succeeds, `datatug validate` MUST check that the `environments` summary of `datatug-project.json` matches the folder `environments` (`filestore.CheckProjectEnvironmentsSummary`; the rule is owned by datatug-core, see [the environments summary](../scan/README.md#the-environments-summary)): the same environments, archived ones included, with the same ids, titles and order. A summary that differs, including a missing summary in a project that has environments, MUST fail validation (non-zero exit) with one error that names what the summary lists, what the folder holds, and one repair: `datatug validate --fix --dir '<dir>'`, with the folder quoted for a POSIX shell. The error MUST NOT carry a second, generic hint. A project made before the summary existed fails until it is repaired and committed. A check that cannot run (the folder cannot be read) MUST fail validation.

#### REQ: fix-rebuilds-environments-summary

With `--fix`, `datatug validate` MUST first rebuild the `environments` summary of each project it validates from the folder `environments` (`filestore.RepairProjectEnvironmentsSummary`), then validate. The repair MUST change only the bytes of that member of `datatug-project.json`, laid out as the file lays out its members (its indentation, or one line for a compact file); it MUST NOT write any other file, and MUST NOT write the project file when the summary is in sync. It logs one line when it rebuilds a summary. The repair MUST NOT leave the environment store's markers (`.datatug-environments.lock`, `.datatug-environments-owner.json`) in the project folder, so `git status` shows only the project file. In repo-root mode, `--fix` MUST refuse (non-zero exit, nothing written) a project whose real path, with links resolved, is not inside the real path of the folder given: a `.datatug.yaml` entry such as `../other` or a link out of the repository must not make it write elsewhere.

#### REQ: first-failure-wins

On the first validation error, the command MUST exit non-zero (`1` — runtime error, or `2` if rules introduce an InvalidArgs-class — the project-side rule set today only emits generic errors). It MUST NOT continue validating subsequent projects.

### Logging

The current implementation writes progress lines via `log.Println` (which defaults to stderr in Go's `log` package). This is acceptable, as long as success/failure determination remains via the exit code, not by string-matching the logs.

#### REQ: structured-exit

Callers MUST be able to determine success purely from the exit code. The log lines (e.g., `Project: ID=..., path=...`, `Loading DataTug project...`, `DataTug project is valid.`) are informational and MUST NOT be relied upon by automation.

## Parameters

| Flag | Aliases | Type | Description |
|---|---|---|---|
| `--dir` | `-d` | string | Project or repo-root directory to validate. Defaults to cwd if omitted. |

## Exit codes

| Exit code | Meaning |
|---|---|
| `0` | All projects validated cleanly |
| `1` | Validation failed (returned error from `project.Validate()` or load) |
| `3` | The supplied `--dir` does not exist |

## Interaction with Other Features

| Feature | Interaction |
|---|---|
| [CLI](../README.md) | Parent. |
| [init](../init/README.md) | A freshly-init'd project MUST pass `validate`. |
| [scan](../scan/README.md) | After a successful `scan`, the project MUST still validate. |
| [render](../render/README.md) | Independent. Re-rendering READMEs MUST NOT introduce validation errors. |

## Acceptance Criteria

### AC: valid-project-exits-zero

**Requirements:** validate#req:delegates-to-project-validate

`datatug validate --dir ./valid-project` exits `0`.

### AC: invalid-project-exits-non-zero

**Requirements:** validate#req:first-failure-wins, validate#req:structured-exit

A project with a known structural error exits non-zero, and the error is described on stderr.

### AC: multi-project-stops-on-first-failure

**Requirements:** validate#req:repo-root-multi-project, validate#req:first-failure-wins

In a repo-root layout with three projects where the second is invalid, `datatug validate` validates the first, fails on the second, and does NOT attempt to validate the third.

### AC: drifted-environments-summary-fails

**Requirements:** validate#req:environments-summary-in-sync

A project whose folder `environments` holds an environment its `datatug-project.json` summary does not list exits non-zero, with an error that names both lists and `datatug validate --fix --dir <dir>`; after `datatug validate --fix --dir <dir>`, the same project validates. (`TestValidateFixRepairsEnvironmentsSummaryDrift`.)

### AC: fix-is-a-summary-only-diff

**Requirements:** validate#req:fix-rebuilds-environments-summary

On a clone of `datatug/datatug-demo-project` whose `demo-project-1` summary is out of order, `datatug validate --fix` exits `0` and `git status --untracked-files=all --ignored` lists only `demo-project-1/datatug-project.json`, whose diff moves one entry of `environments` and nothing else. A second `datatug validate --fix` writes nothing. In a repository whose `.datatug.yaml` lists `../outproj`, or a link to a project outside it, `datatug validate --fix` exits non-zero and that project is not written. (`TestValidateFixRefusesProjectsOutsideTheRepoRoot`, `TestValidateFixRepairsProjectsInsideTheRepoRoot`, `TestValidateDriftErrorHasOneQuotedRepairHint`, `TestValidateFixRepairsEnvironmentsSummaryDrift`, datatug-core `TestRepairProjectEnvironmentsSummary`.)

## Open Questions

- The command is named `validate` in CLI but is constructed by a Go function called `testCommandArgs` and its description still says "Runs validation scripts" / "The `test` consoleCommand executes validation scripts." Should the Go-level naming be cleaned up?
- Should there be a `--all` flag that continues past the first failure and reports every problem, vs. the current fail-fast behavior?
- Should `validate` emit a structured (`yaml` / `json`) report listing all problems, per [parent REQ: yaml-default-for-structured](../README.md#req-yaml-default-for-structured)? Today output is unstructured text.
- The CLI flag is `--dir`/`-d` rather than the shared `--project`/`-p` / `--dir`/`-d` pair other commands use. Should `validate` accept `--project <id>` as well, for symmetry?

---
*This document follows the https://specscore.org/feature-specification*
