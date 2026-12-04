---
spec: openflange.org/pipe/v0.1
id: datatug-query
version: 0.1.0
title: DataTug query
description: "Source: the rows of a DataTug project query, read through the project's connections and access policies."
license: Apache-2.0
keywords: [datatug, source, sql, tugql, database, query]
maturity: experimental
outputs:
  records:
    kind: records
    description: One record per row of the result, with the columns in the order of the result.
parameters:
  query:
    type: string
    description: Id of a saved query of the project, bare or folder-qualified. Exactly one of `query`, `sql` and `tugql` is given.
  sql:
    type: string
    description: Inline SQL text, run as native SQL against `database`. Needs the same grant as any opaque SQL of the project.
  tugql:
    type: string
    description: Inline TugQL document (structured YAML), run against `database` through the project's row and column policies.
  environment:
    type: string
    description: Id of the project environment to read from. May be left out when the project has exactly one.
  database:
    type: string
    description: Id of the project database (catalog) to read from. Required with `sql` and `tugql`; a saved query names its own target.
  variables:
    type: object
    default: {}
    description: Values of the query's declared parameters, by name.
  limit:
    type: integer
    default: 100000
    minimum: 1
    maximum: 1000000
    description: The most rows to emit. A longer result is cut here and the cut is reported as a diagnostic, never silently.
implementation: {type: builtin, name: "builtin:datatug/query"}
---
# DataTug query

Implements the [OpenFlange](https://openflange.org/) specification.

A source that runs one query of a DataTug project and emits its rows as
records. This is how a pipeline reads SQL Server, PostgreSQL, MySQL, SQLite,
DuckDB and every other source DataTug connects to: through the connections
the project already has.

- The query runs through the same policy-enforced path as `datatug query run`
  and the server's `exec/run_query`: the project's access policies and
  sensitivity labels apply, and a refusal fails the node.
- No credential is a parameter of this pipe, and none is read from the
  environment of the pipeline: the connection is resolved by the host from
  the project and the person's own configuration.
- Every limitation the policies applied (rows filtered, columns hidden, native
  SQL without row policies) and a result cut at `limit` are reported as
  diagnostics of the node.
- The pipe is available only where the host may open connections: the
  `datatug` CLI, and a `datatug serve` started with
  `--allow-live-connections`.

```yaml
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers, environment: dev}
```
