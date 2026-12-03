# Pipelines API

The HTTP contract of OpenFlange pipelines in `datatug serve`: the library of pipes, the pipelines of a
project, runs with previews and logs, and pipeline datasets. The same JSON shapes are printed by
`datatug pipes ... --json` and `datatug pipelines ... --json`. The Go types are in
`pkg/pipelines/contract.go`; the handlers in `pkg/server/endpoints/pipelines.go`.

## Conventions

- **Base path**: `/datatug`. Every route takes the query parameter `project=<id>` (a served project).
- **Auth and origin**: as every other route of the agent. When the agent has a shared token, send
  `Authorization: Bearer <session token>`; the Host must be a loopback name or the served host, and a
  foreign Origin is refused (403). Nothing here is special to pipelines.
- **Capabilities**
  - Routes that change the project (`PUT`/`DELETE /pipelines/...`, `POST /pipes/import`) need
    `datatug serve --allow-writes`; without it they answer 403 `ACCESS_DENIED`.
  - Routes that return rows (`.../preview`, `/pipeline-datasets/:name/rows`) are refused to an agent
    (a request with the agent header): 403 `FIELD_PROTECTION_RAW_REFUSED`.
  - A run takes **no grants from a request** (`grants` in the body of a run answers 403): a grant lets
    a pipe start a process, reach the network or read files of the host. Validation accepts `grants`
    to show what a grant would change.
  - Query nodes read through the path of `POST /exec/run_query`: the session, policies and labels of
    the server. The server runs saved queries (`query`) and inline TugQL (`tugql` + `database`), never
    inline SQL (`sql` fails the node with `E_UNSUPPORTED`).
- **Bodies** are JSON, at most 8 MiB. An unknown key, a repeated key or a wrong type is 400. Numbers
  keep their digits.
- **Errors** have the shape of every contract route, plus `details` where there are findings:

  ```json
  {
    "error": {"code": "INVALID_REQUEST", "message": "unknown parameter \"nope\"", "requestId": "668264c5..."},
    "details": {"problems": [
      {"code": "E_PARAM", "severity": "error", "message": "unknown parameter \"nope\"",
       "file": "pipelines/customer-emails/pipeline.yaml", "path": "parameters.nope",
       "hint": "this target declares no parameters"}
    ]}
  }
  ```

  | Status | `error.code` | When |
  |---|---|---|
  | 400 | `MISSING_PARAMETER`, `INVALID_REQUEST` | A missing `project`/`ref`/`environment`/`securityContextId`; a bad body; any finding of the engine (`details.problems`); a strict save of an invalid pipeline (`details.validation`) |
  | 403 | `ACCESS_DENIED`, `FIELD_PROTECTION_RAW_REFUSED` | No write capability; grants in a run; rows asked by an agent |
  | 404 | `NOT_FOUND` | Unknown project, pipeline, pipe, run or dataset (`details.problems[0].hint` often has `did you mean`) |
  | 409 | `REVISION_CONFLICT`, `STALE_CONTEXT` | `ifHash`/`If-Match` does not match; the dataset is being written; `securityContextId` is not the session's |
  | 429 | `TOO_MANY_RUNS` | 8 runs are in progress |
  | 500 | `INTERNAL` | Anything else; the cause is in the agent log under `requestId` |

- **Problem** (a finding; used in validation, run errors and `details.problems`):
  `{code, severity: "error"|"warning", message, node?, port?, file?, line?, column?, path?, hint?, details?}`.
  `code` is an OpenFlange code (`E_REF`, `E_PARAM`, `E_UNCONNECTED`, `E_UNSUPPORTED`, `E_RUNTIME`, ...).
  `file` is relative to the project; `path` is the place in the document (`nodes.mask.inputs.email.from`).
  `node` and `port` are set whenever the finding belongs to a node, so a designer can mark it.

## Pipes

### GET /pipes

The library. `std`, `builtin` and `project` are lists of **PipeContract**; `adapters`, `features` and
`references` say what this host can run.

```json
{
  "std": [ {"ref": "std:filter", "...": "..."} ],
  "builtin": [ {"ref": "builtin:datatug/query", "...": "..."} ],
  "project": [ {"ref": "../../pipes/mask-email", "...": "..."} ],
  "adapters": [
    {"adapter": "builtin", "type": "builtin", "location": "local-go", "available": true},
    {"adapter": "starlark", "type": "script", "language": "starlark", "location": "local-go", "available": true, "detail": "go.starlark.net (in-process, sandboxed)"},
    {"adapter": "exec", "type": "script", "language": "python", "location": "subprocess", "available": true, "detail": "python3"},
    {"adapter": "http", "type": "http", "location": "remote-http", "available": true, "detail": "HTTP Pipe Protocol client (openflange.org/http/v0.1); HTTPS, or HTTP to loopback"},
    {"adapter": "composite", "type": "pipeline", "location": "local-go", "available": true, "detail": "nested pipelines, any depth"}
  ],
  "features": {"arrow": true, "http-client": true, "http-server": true, "multi-port": true, "processing-time-windows": true, "variadic": true, "windows": true},
  "references": {},
  "registry": "https://openflange.com/index.json"
}
```

**PipeContract**:

```json
{
  "ref": "../../pipes/mask-email", "source": "project",
  "id": "mask-email", "version": "0.1.0", "title": "Mask email", "description": "...",
  "license": "Apache-2.0", "keywords": ["email"], "maturity": "experimental",
  "kind": "pipe", "cardinality": "any", "deterministic": true,
  "inputs": [
    {"name": "email", "kind": "values", "required": true, "description": "...",
     "mediaTypes": ["application/x-ndjson"], "schema": {"format": "json-schema", "definition": {"type": "string"}}}
  ],
  "outputs": [
    {"name": "email", "kind": "values", "required": true, "mediaTypes": ["application/x-ndjson"]},
    {"name": "rejected", "kind": "records", "required": false, "mediaTypes": ["application/x-ndjson"]}
  ],
  "parameters": [
    {"name": "character", "type": "string", "required": false, "hasDefault": true, "default": "*", "minLength": 1, "maxLength": 1},
    {"name": "preserveFirst", "type": "integer", "required": false, "hasDefault": true, "default": 1, "minimum": 0, "maximum": 8}
  ],
  "implementation": "script", "language": "starlark", "location": "local-go",
  "supported": true,
  "files": ["OPENFLANGE.md", "mask.star"],
  "documentation": "...markdown body of OPENFLANGE.md..."
}
```

- `ref` is what a node writes in `pipe:`. For a project pipe it is `../../pipes/<id>` (relative to the
  pipeline's folder); `./pipes/<id>` is accepted too.
- `source`: `std` | `builtin` | `project`. `kind`: `source` | `pipe` | `sink`. A port may be `variadic`.
- `supported: false` comes with `unsupported` (the reason: a missing interpreter, a feature this host
  lacks, no cgo for the dataset pipes). A node that uses such a pipe fails validation with `E_UNSUPPORTED`.
- `permissions` (when present) is what the pipe needs granted; `imported` is the lockfile pin of an
  imported pipe (`{reference, resolved, version, revision?, integrity, modified}`); `problems` lists
  the findings of a pipe whose manifest is not valid. Keys this document does not name (for example a
  future `batch` of the manifest) are to be ignored by a client.

The DataTug builtins:

| Ref | Kind | Parameters | Ports |
|---|---|---|---|
| `builtin:datatug/query` | source | exactly one of `query` (id of a saved query), `tugql`, `sql`; `environment`, `database`, `variables` (object), `limit` (default 100000, at most 1000000) | out `records` |
| `builtin:datatug/dataset` | sink | `name` | in `records` |
| `builtin:datatug/dataset-source` | source | `name`, or `sql` with `datasets` (list of names; each is a table whose name is the dataset name with `-` as `_`); `limit` | out `records` |

### GET /pipes/contract?ref=...

One **PipeContract**. `ref` is URL-encoded (`ref=builtin%3Adatatug%2Fquery`). 404 with a `did you mean` hint.

### GET /pipes/search?q=&language=&runtime=&license=&deprecated=true&limit=

Reads the registry index (the server fetches it; no project content is sent).

```json
{"registry": "https://openflange.com/index.json",
 "pipes": [{"id": "acme/lowercase", "description": "Lower-cases strings", "keywords": [], "languages": ["starlark"],
            "runtimes": [], "latest": "0.1.0", "distribution": "git", "deprecated": false, "score": 3}]}
```

### POST /pipes/validate?id=&id=

No body. Validates the named project pipes, or all. `{"ok": false, "pipes": {"mask-email": Validation, "lowercase": Validation}}`.

### POST /pipes/test?id=

No body. Runs the test files of one project pipe, or of all.
`{"passed": 3, "failed": 0, "files": 1, "results": [{"file": "pipes/lowercase/tests/lowercase.test.yaml", "name": "ascii", "line": 4, "passed": true, "durationMs": 1, "status": "passed"}]}`;
a failed case has `error` or `failures: [{port?, message, diff?}]`.

### POST /pipes/import (needs `--allow-writes`)

Body `{"reference": "acme/lowercase@^0.1", "as": "lower", "replace": false}`. Copies the pipe into
`pipes/<id>/` and pins it in `openflange.lock.yaml`. Answers `{"pipe": PipeContract, "lockfile": "openflange.lock.yaml", "warnings": []}`.
The server fetches the pipe from the registry.

## Pipelines

A pipeline is `pipelines/<id>/pipeline.yaml` (the executable graph), an optional `OPENFLANGE.md`
(manifest, when the pipeline is itself a pipe) and an optional `pipeline.layout.yaml` (positions; never
part of the graph or of the hash).

### GET /pipelines

```json
{"pipelines": [{"id": "customer-emails", "title": "", "hasManifest": false, "hasLayout": true, "nodes": 4,
                "hash": "sha256-908eac53..."}]}
```

A file that cannot be parsed is listed with `nodes: -1`.

### GET /pipelines/:id

**Pipeline**. The header `ETag` is `"<hash>"`.

```json
{
  "id": "customer-emails",
  "yaml": "spec: openflange.org/pipeline/v0.1\nnodes:\n  ...",
  "document": {
    "parameters": {},
    "nodes": [
      {"id": "customers", "pipe": "builtin:datatug/query", "parameters": {"limit": 5, "query": "customers/all-customers"}},
      {"id": "emails", "pipe": "std:map", "inputs": {"in": ["customers.outputs.records"]}, "parameters": {"expr": "item[\"Email\"]"}},
      {"id": "lowercase", "pipe": "./pipes/lowercase", "inputs": {"text": ["emails.outputs.out"]}},
      {"id": "mask", "pipe": "./pipes/mask-email", "inputs": {"email": ["lowercase.outputs.text"]},
       "outputs": {"rejected": {"discard": true}}}
    ],
    "outputs": {"masked": "mask.outputs.email"}
  },
  "layout": {"nodes": {"customers": {"x": 40, "y": 80}}},
  "hash": "sha256-908eac53...",
  "validation": Validation
}
```

- `document` is the graph as a model: `nodes` in file order; `inputs` maps a port to the list of its
  sources (`<node>.outputs.<port>` or `inputs.<name>`; more than one only on a variadic port);
  `outputs` of a node holds `{discard: true}` or `{enabled: false}`; `parameters` values are literals
  or bindings (`{"$param": "name"}`, `{"$env": "NAME"}`); `secrets` values are `{"$secret": "REF"}`;
  top-level `outputs` maps an output of the pipeline to its source. `document` is `null` when the YAML
  cannot be parsed (the findings are in `validation`).
- `layout.nodes` maps a node id to `{x, y, ...}` (numbers; further scalar keys are kept); `layout.extensions`
  keeps `x-` keys. Positions of nodes that no longer exist are dropped on save.
- `manifest` is the text of `OPENFLANGE.md`, when there is one.

### PUT /pipelines/:id (needs `--allow-writes`)

Body **SavePipelineRequest**: exactly one of `yaml` (text, kept byte for byte) or `document` (written
as canonical YAML); optional `manifest`, `layout`, `ifHash` (the hash the client read; the header
`If-Match` is the same), `strict`.

- A pipeline with validation errors **is saved** (work in progress is kept) and the answer carries the
  findings, unless `strict: true` (400 with `details.validation`) or the YAML cannot be parsed (400).
- 409 `REVISION_CONFLICT` when `ifHash` does not match the stored pipeline. Read it again.
- Answers the saved **Pipeline** (200), `ETag` set.

### PUT /pipelines/:id/layout (needs `--allow-writes`)

Body **Layout**. Answers `{"ok": true}`. Use it for moves on the canvas: it does not change the hash.

### DELETE /pipelines/:id (needs `--allow-writes`)

`{"ok": true}`. Pipeline datasets it wrote are kept and reported stale.

### POST /pipelines/:id/validate

Body **ValidateRequest** (all optional): `yaml` or `document` (a draft; without them the stored
pipeline is validated; the id need not exist yet), `manifest`, `parameters`, `grants`. Always 200 for
a readable body:

```json
{
  "ok": false,
  "errors": [
    {"code": "E_REF", "severity": "error", "message": "node \"lowercase\" (pipe lowercase) has no output \"txt\"",
     "node": "mask", "port": "email", "file": "pipelines/customer-emails/pipeline.yaml", "line": 15, "column": 22,
     "path": "nodes.mask.inputs.email.from", "hint": "did you mean `lowercase.outputs.text`?"},
    {"code": "E_UNCONNECTED", "severity": "error", "message": "required output `text` of node `lowercase` has no consumer",
     "node": "lowercase", "port": "text", "file": "pipelines/customer-emails/pipeline.yaml", "line": 10, "column": 3,
     "path": "nodes.lowercase", "hint": "connect it (`from: lowercase.outputs.text`) or discard it explicitly: `outputs: {text: {discard: true}}`"}
  ],
  "warnings": []
}
```

When `ok`, `plan` is the compiled plan of the engine: `{spec, target, inputs, outputs, order: [node ids],
nodes: {<id>: {pipe, resolved, pipeId, version, adapter, implementation, language?, location, parameters,
enabledInputs, enabledOutputs}}, edges: [{from, to, mediaType, conversion}], warnings}`. Validation is
cheap (it runs nothing and reads no database); call it on every edit, debounced.

## Runs

A run lives in the memory of the server: the latest 50 are kept, at most 8 run at once, and a restart
forgets them. It does not end when the request that started it ends.

### POST /pipelines/:id/runs

```json
{
  "environment": "local",
  "securityContextId": "<from GET /datatug/agent-info>",
  "parameters": {"country": "DE"},
  "inputs": {"orders": [{"customer": 1, "total": 10.5}]},
  "previewLimit": 100
}
```

- `environment` and `securityContextId` are required, as for `exec/run_query` (409 `STALE_CONTEXT`:
  call agent-info again).
- `inputs` gives the items of each external input of the pipeline. `previewLimit` (default 100, at
  most 1000) is the number of items kept per port for previews.
- A pipeline that does not validate is not started: 400 with `details.problems`.
- Answers **202** with the **RunStatus**, `Location: /datatug/pipelines/:id/runs/<runId>` and an `ETag`.

### GET /pipelines/:id/runs/:run?since=&wait=

**RunStatus**:

```json
{
  "runId": "run-c045333024486f59", "pipelineId": "customer-emails", "pipelineHash": "sha256-908eac53...",
  "state": "completed", "revision": 3,
  "startedAt": "2026-12-03T14:57:35.316Z", "finishedAt": "2026-12-03T14:57:35.326Z", "durationMs": 10,
  "partialOutput": false,
  "nodes": [
    {"id": "customers", "pipe": "builtin:datatug/query", "adapter": "builtin", "location": "local-go",
     "state": "completed", "durationMs": 9, "recordsIn": 0, "recordsOut": 5, "bytesIn": 0, "bytesOut": 1453,
     "inputs": {}, "outputs": {"records": {"state": "completed", "records": 5, "bytes": 1453, "preview": true}},
     "logs": 1}
  ],
  "inputs": {}, "outputs": {"masked": {"state": "completed", "records": 5, "bytes": 120, "preview": true}},
  "conversions": [], "datasets": [], "previewLimit": 100, "logs": 1
}
```

- `state` of the run and of a node: `pending` | `running` | `completed` | `failed` | `cancelled`.
  A failed run has `error` (a Problem with `node`); the failed node has it too. `partialOutput` is true
  when a failed or cancelled run had already written output. `datasets` names the pipeline datasets the
  run wrote. `conversions` lists the automatic conversions on edges (`{from, to, conversion, mediaType}`).
- **Polling**: `revision` grows with every change. `GET ...?since=<revision>&wait=<seconds>` answers as
  soon as the revision is greater than `since` or the run has ended, and otherwise after `wait` seconds
  (at most 20) with the unchanged status. Without `wait` it answers at once. The `ETag` is
  `"<runId>-<revision>"`; `If-None-Match` with it answers 304. Stop polling when `state` is terminal.
  Counters are refreshed about every 100 ms while a run is active.

### DELETE /pipelines/:id/runs/:run

Cancels the run and answers its **RunStatus** (it waits up to 2 seconds for the run to end; poll if the
state is not yet `cancelled`). Cancelling an ended run changes nothing.

### GET /pipelines/:id/runs

`{"runs": [RunStatus, ...]}`, newest first.

### GET /pipelines/:id/runs/:run/preview?node=&direction=&port= (not for agents)

The first `previewLimit` items seen at a port. `direction` is `outputs` (default) or `inputs`. Without
`node`, `port` names an external input or output of the pipeline.

```json
{
  "runId": "run-c045333024486f59", "node": "mask", "port": "email", "direction": "outputs",
  "from": "mask.outputs.email", "kind": "values", "mediaType": "application/x-ndjson",
  "items": ["l***g@embraer.com.br", "l*********r@surfeu.de"],
  "columns": [{"name": "value", "type": "string"}],
  "limit": 2, "truncated": true, "records": 5, "complete": true
}
```

`items` are JSON values as they travelled. `columns` is inferred from the kept items (`string`, `integer`,
`number`, `boolean`, `object`, `array`, `null`, `mixed`); values that are not objects have the one column
`value`. `records` is the count seen so far, `truncated` whether there were more than `limit`, `complete`
whether the stream has ended. `redacted` counts items withheld because they held a secret of the run.
An input preview shows what its producer wrote (`from`; `producers` when several). Previews are available
while the run is active.

### GET /pipelines/:id/runs/:run/logs?node=&since=

```json
{"runId": "run-c045333024486f59",
 "entries": [{"seq": 1, "time": "2026-12-03T14:57:35.326Z", "level": "warn", "node": "customers",
              "message": "the result was cut at 5 rows; raise the parameter `limit` (at most 1000000) to read more"}],
 "next": 1, "dropped": false}
```

Pass `next` as `since` to read on. The last 1000 entries are kept; `dropped` says that older ones were
lost. Levels: `info`, `warn`, `error`. Policy notes of the query path (filtered rows, hidden columns)
are logged on the query node.

## Pipeline datasets

A `builtin:datatug/dataset` node keeps its input as a named dataset: a DuckDB file below
`~/.datatug/pipeline-datasets/` on the host, outside the project. `builtin:datatug/dataset-source`
reads datasets back, also with SQL across several (joins, window functions). The dataset pipes need a
cgo build; `available` says whether this host has them.

### GET /pipeline-datasets

```json
{
  "available": true,
  "datasets": [
    {"version": 1, "name": "customers", "pipelineId": "load", "node": "keep-customers", "runId": "run-6c1f...",
     "pipelineHash": "sha256-...", "startedAt": "...", "finishedAt": "...", "rows": 4, "bytes": 1160, "fileBytes": 274432,
     "columns": [{"name": "CustomerId", "type": "BIGINT"}, {"name": "Email", "type": "VARCHAR"}],
     "sources": [{"node": "customers", "kind": "query", "queryId": "customers/all-customers", "environment": "local", "connection": "chinook"}],
     "freshness": {"ageSeconds": 12, "stale": false},
     "table": "customers"}
  ]
}
```

`freshness.stale` is true with `reason` `pipeline-changed` or `pipeline-missing`. `table` is the name of
the dataset in the SQL of `builtin:datatug/dataset-source`. With `available: false`, `unavailable` is the reason.

### GET /pipeline-datasets/:name

One dataset (the object above).

### GET /pipeline-datasets/:name/rows?limit= (not for agents)

`{"name", "items": [ {...}, ... ], "columns": [{"name","type"}], "limit": 100, "truncated": true, "rows": 4, "freshness": {...}}`.
`limit` defaults to 100, at most 1000.

### POST /pipeline-datasets/:name/refresh

Body as for a run (`environment`, `securityContextId`, optional `parameters`). Runs the pipeline that
wrote the dataset: 202 with its **RunStatus** and `Location` of the run.

### DELETE /pipeline-datasets/:name

`{"ok": true}`. Removes the dataset from the host. It is not a project write.

## A designer session

1. `GET /pipes` once: the palette, with contracts for the property panels and `supported` for badges.
2. `GET /pipelines`, `GET /pipelines/:id`: draw `document` at the positions of `layout`.
3. On an edit: `POST /pipelines/:id/validate` with the draft `document`; mark `errors[].node`/`port`.
4. Save: `PUT /pipelines/:id` with `document`, `layout`, `ifHash`. Moves only: `PUT .../layout`.
5. Run: `POST .../runs`, then `GET .../runs/:run?since=<revision>&wait=20` in a loop; colour nodes by
   `nodes[].state`, show counters; on a click on a port `GET .../preview`.
6. Cancel: `DELETE .../runs/:run`.

## Not in this version

Server-sent events (polling only); writing project pipes over HTTP (only import); grants for runs over
HTTP; `$secret` providers (a pipeline that needs a secret fails validation on the server); runs that
survive a restart.
