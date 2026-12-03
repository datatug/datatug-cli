# TugQL pipes: how DataTug would host them (design note)

Status: a note, no code. The TugQL pipes extension is a draft in dal-go/dalgo (pull request 255:
`tugql.TugQLPipeCatalog`, `tugql.TugQLPipeRunner`, `tugql.ExecuteTugQL`). Nothing in DataTug depends on
it. This note says how DataTug would implement the two interfaces on top of `pkg/pipelines` once the
extension is merged and released. Names of the draft may change; the mapping should not.

## What the extension asks of a host

- A **catalog**: given a pipe reference in a TugQL expression, its contract (inputs, outputs,
  parameters, determinism), or "unknown".
- A **runner**: given a reference, parameter values and one column of values, the transformed column.

## Catalog on `pipelines.Workspace`

`Workspace.Pipe(ctx, ref)` already returns the contract DataTug shows in the designer
(`pipelines.PipeContract`). The catalog is a filter over it. A pipe is usable in TugQL when:

- it has exactly one required input and exactly one required output, both of kind `values`
  (optional outputs such as `rejected` are allowed; see "Rows that are rejected");
- `cardinality` is one-to-one, so row *i* of the output belongs to row *i* of the input;
- `supported` is true on this host and it needs no grant (`permissions` empty): a query must not be
  able to start a process or reach the network because of a function it names;
- `deterministic` is reported to the planner as is; a pipe that is not deterministic is never pushed
  below a filter or reused across rows.

References are those of pipelines: `std:<name>` and project pipes by id (`pipes/<id>`). Registry
references are not resolved from a query: a pipe is imported first (`datatug pipes import`), which
pins it.

## Runner: one column in, one column out

A values port carries one JSON value per item, which is exactly a column:

1. The runner compiles a one-node plan for the pipe with the given parameters
   (`Workspace` compile with `ValidateOnly: false`, no grants, `Env` and `Secrets` denied as today).
   Plans are cached per (reference, lockfile integrity, parameters).
2. The column is streamed as the input (`runner.Options.Inputs`), the output is collected
   (`runner.Options.Outputs`), in batches of the engine. `NULL` is JSON `null`.
3. The runner checks that the output has as many items as the input and fails the query otherwise
   (`E_RUNTIME`, naming the pipe): a pipe that drops or adds rows is a bug of the pipe, never a
   silently shifted column.
4. The context of the query bounds the run, so a cancelled query cancels the pipe.

Types: the input schema of the port (JSON Schema in the contract) is checked against the TugQL type of
the argument when the query is validated; the output schema gives the type of the expression. A port
without a schema is `any` and is refused where TugQL needs a type.

## Rows that are rejected

Pipes such as `mask-email` route invalid inputs to an optional `rejected` output and fail when it is
not connected. In a query there is nowhere to route them, so the runner leaves `rejected`
unconnected: an invalid value fails the query with the reason of the pipe. A later version may map a
rejected row to `NULL` on request (`pipe(..., on_reject => null)`), which needs the engine to keep
positions; that is not designed here.

## Lockfile pinning

A query that names a project pipe is reproducible only while the pipe does not change. The catalog
reports, per pipe, the integrity DataTug already computes: for an imported pipe the pin of
`openflange.lock.yaml` (and `E_LOCK` when its files were modified since import, as pipeline
validation does today); for a pipe written in the project, the integrity of its files. A saved query
records the integrity of the pipes it uses; running it against a different one is a warning for
project pipes and an error for imported ones.

## Policies and grants

- A pipe runs **after** the read path: it sees only the values the session was allowed to read,
  already masked where a label masks them. A pipe never widens what a query returns.
- A pipe gets no grant from a query. Only in-process, sandboxed implementations (builtins, Starlark,
  composites of those) qualify; subprocess and HTTP pipes are not in the catalog of a query.
- An agent session runs TugQL with pipes under the same rules as without: the pipe's output replaces
  the column it was computed from for the purpose of field protection (a function of a protected
  column is protected).

## Where it would live

`pkg/tugqlpipes` (new), depending on `pkg/pipelines` and on the released `tugql` interfaces, wired
where the CLI and the server build their TugQL executor. `pkg/pipelines` needs one small addition: a
public way to compile and run a single pipe with bound streams (today the pipe test runner does this
internally).

## Open questions

- Is one-to-one enough, or are aggregating pipes (many values in, one out) wanted as TugQL aggregates?
- Should a column of records (kind `records`) be accepted for pipes over several columns?
- Who decides that a project pipe may be used by an agent's query: the policy, or a list in the project?
