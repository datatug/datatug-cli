---
spec: openflange.org/pipe/v0.1
id: datatug-dataset
version: 0.1.0
title: Pipeline dataset
description: "Sink: materialises a stream into a named pipeline dataset in DuckDB, replacing its previous snapshot."
license: Apache-2.0
keywords: [datatug, sink, duckdb, dataset, cache, materialise]
maturity: experimental
inputs:
  records:
    kind: records
    description: "The items to store. An item that is not a JSON object is stored as {\"value\": item}."
parameters:
  name:
    type: string
    required: true
    pattern: "^[a-z0-9][a-z0-9-]{0,63}$"
    description: Name of the pipeline dataset.
implementation: {type: builtin, name: "builtin:datatug/dataset"}
---
# Pipeline dataset

Implements the [OpenFlange](https://openflange.org/) specification.

A sink that writes its input into the pipeline dataset `name`: one DuckDB
file with the table `data`, kept outside every Git repository, below
`~/.datatug/pipeline-datasets/<project>/`.

- A pipeline dataset is an explicit snapshot, not a proxy: it changes only
  when a run writes it again (`datatug pipelines datasets refresh`).
- The snapshot is replaced only when the run delivered the whole stream. A
  run that fails or is cancelled leaves the previous snapshot as it was.
- One writer at a time: a second run that writes the same dataset fails with
  `E_RESOURCE` instead of waiting.
- The dataset records its provenance: the pipeline, node and run that wrote
  it, the queries it was read from (by id, never a credential), the row count
  and the digest of the pipeline definition. A dataset whose pipeline has
  changed since is reported as stale.
- DuckDB chooses the column types from the items. The types are reported as a
  diagnostic of the node; integers beyond 128 bits and mixed-type columns
  are widened as DuckDB's JSON reader does.

Needs a `datatug` built with cgo.
