---
spec: openflange.org/pipe/v0.1
id: datatug-dataset-source
version: 0.1.0
title: Pipeline dataset source
description: "Source: the rows of a pipeline dataset, or of a DuckDB SQL query over one or more pipeline datasets."
license: Apache-2.0
keywords: [datatug, source, duckdb, dataset, sql, join, window]
maturity: experimental
outputs:
  records:
    kind: records
    description: One record per row.
parameters:
  name:
    type: string
    pattern: "^[a-z0-9][a-z0-9-]{0,63}$"
    description: Name of the pipeline dataset to read. Exactly one of `name` and `sql` is given.
  sql:
    type: string
    description: One DuckDB SELECT over the datasets listed in `datasets`. A dataset is a table named like the dataset, with `-` written as `_`.
  datasets:
    type: array
    default: []
    description: Names of the pipeline datasets the SQL reads.
  limit:
    type: integer
    minimum: 1
    description: The most rows to emit when reading one dataset by `name`.
implementation: {type: builtin, name: "builtin:datatug/dataset-source"}
---
# Pipeline dataset source

Implements the [OpenFlange](https://openflange.org/) specification.

A source that reads what `builtin:datatug/dataset` stored. With `name` it
emits the rows of one dataset in stored order. With `sql` it runs one SELECT
in DuckDB over the listed datasets, which is how rows that came from
different databases are joined, aggregated and ranked with SQL window
functions:

```yaml
nodes:
  ranked:
    pipe: builtin:datatug/dataset-source
    parameters:
      datasets: [customers, customer-orders]
      sql: |
        SELECT c.name, o.total,
               row_number() OVER (PARTITION BY c.id ORDER BY o.total DESC) AS rank
        FROM customers c JOIN customer_orders o ON o.customer = c.id
```

The SQL session has the listed datasets attached read-only and nothing else:
it cannot read files or URLs, load extensions, attach databases or change
its configuration. It reads the snapshot that exists when the node starts;
it does not refresh anything.

Needs a `datatug` built with cgo.
