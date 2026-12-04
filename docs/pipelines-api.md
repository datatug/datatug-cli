# Pipelines API

The HTTP contract of OpenFlange pipelines in `datatug serve`: the library of pipes, the pipelines of a
project, runs with previews and logs, and pipeline datasets. The same JSON shapes are printed by
`datatug pipe ... --json` and `datatug pipeline ... --json`. The Go types are in
`pkg/pipelines/contract.go`; the handlers in `pkg/server/endpoints/pipelines.go`.

## Conventions

- **Base path**: `/datatug`. Every route takes the query parameter `project=<id>` (a served project).
- **Auth and origin**: as every other route of the agent. When the agent has a shared token, send
  `Authorization: Bearer <session token>`; the Host must be a loopback name or the served host, and a
  foreign Origin is refused (403). Nothing here is special to pipelines.
- **Capabilities**
  - Routes that change the project or its data (`PUT`/`DELETE /pipelines/...`, `POST /pipes/import`,
    `DELETE /pipeline-datasets/:name`) need `datatug serve --allow-writes`; without it they answer 403
    `ACCESS_DENIED`. An agent does not delete a pipeline dataset.
  - Routes that return rows or what a pipe produced (`.../preview`, `.../logs`,
    `/pipeline-datasets/:name/rows`, `POST /pipes/test`) are refused to an agent (a request with the
    agent header): 403 `FIELD_PROTECTION_RAW_REFUSED`.
  - **Which pipes may run with permissions is decided by the operator of the server, never by a
    request.** A pipe that starts a process (`script` in Python, R or Node, `executable`) or calls a
    remote service (`http`) runs only when the operator allowed it (see [Allowed pipes](#allowed-pipes));
    by default none is. `grants` in the body of a run or of a validation answers 403. Pipes that run
    inside the host (builtins, `std:`, expressions, Starlark scripts) need nothing.
  - **An allowed pipe that starts a process is not sandboxed.** OpenFlange checks what a manifest
    declares before the process starts; it cannot stop the process from doing more. The process runs
    as the user who runs the server, with all of that user's authority: it can read and write that
    user's files, reach the network and start other processes. Allow only pipes whose code you have
    read, as you would before running them yourself. An entry narrowed to a path trusts whatever is
    at that path, now and after it changes (`POST /pipes/import` does not write over an allowed path;
    a `git pull` or another editor can). The path is matched as written, not with symbolic links
    resolved: if `pipes/score` is a link to a folder outside the project, `executable:pipes/score`
    allows what that folder holds.
  - **Grants come from the operator only, never from a document of the project.** A node of a
    `pipeline.yaml` (or of the pipeline file of a composite pipe) that writes `grants:` does not
    validate (`E_PERMISSION` on the node, path `nodes.<id>.grants`), so it is neither saved as clean
    nor run. The grants of a pipe test file are ignored, and a test whose files write grants does not
    run.
  - Every allowed pipe is judged on its own: an entry grants that pipe what its manifest declares and
    nothing to the other nodes of the pipeline. The `std:` pipes whose permissions follow from their
    parameters (`std:file-source`, `std:file-sink`, `std:http-source`) do not run on a server; on the
    command line they run with `--grant`.
  - **No variable of the server's environment and no secret is passed to a pipe.** The operator
    configures none in this version. A process gets `PATH`, `HOME`, `LANG` and `TMPDIR` only; a variable
    its manifest declares (`permissions.environment`) has no value, and `{$env: ...}` and
    `{$secret: ...}` bindings do not resolve, so a pipe that needs a secret does not run on a server.
    This governs what DataTug hands over, not what the process can reach: it is not sandboxed and can
    read whatever the server user can, the server's own process environment included.
  - Rows of a pipeline dataset are read only under the session that wrote it (see
    [Pipeline datasets](#pipeline-datasets)).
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
  | 400 | `MISSING_PARAMETER`, `INVALID_REQUEST` | A missing `project`/`ref`/`environment`/`securityContextId`; a bad body; any finding of the engine (`details.problems`); a save of a pipeline that does not validate, without `draft` (`details.validation`); a run of a draft |
  | 403 | `ACCESS_DENIED`, `FIELD_PROTECTION_RAW_REFUSED` | No write capability; `grants` in a request or in a pipeline file; a run that uses a pipe the operator has not allowed (`details.problems[]` with `E_PERMISSION`, the node and the flag that would allow it); a dataset written under another session (its rows, a refresh, a delete, a run that would write it again); an import over a pipe allowed by its path; rows, logs or tests asked by an agent |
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
  "runtime": "starlark", "runnable": true,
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
  the findings of a pipe whose manifest is not valid. Keys this document does not name are to be
  ignored by a client.
- `runtime` is what the operator's allow-list names: the `language` of a script (`python`, `r`, `node`,
  `starlark`), else the implementation type (`executable`, `http`, `builtin`, `expression`, `pipeline`).
- `runnable` is whether a run on this server may use the pipe: it is `supported` and it either needs
  no permission or is on the operator's allow-list. When `false`, `notRunnable` is the reason and
  `allowWith` the exact flag that would allow it. Show it as a badge; the operator, not the designer,
  can change it:

  ```json
  {"ref": "../../pipes/score", "implementation": "script", "language": "python", "supported": true,
   "runtime": "python", "runnable": false,
   "notRunnable": "it runs as python and needs subprocess; the operator of this host has not allowed it",
   "allowWith": "--allow-pipes=python:pipes/score"}
  ```

  A composite pipe (`pipeline`) is judged by the pipes inside it when a pipeline that uses it is
  validated or run. `allowWith` can be absent while `runnable` is `false`: a pipe that is not
  `supported`, or a pipe that runs inside the host (Starlark, a builtin) but declares a permission;
  no entry names such a runtime, so only the person who runs the pipeline on the command line can
  grant it (`datatug pipeline run --grant`).
- `batch` (read-only, present when the manifest declares it) is the batch mode of the pipe:
  `{"maxItems": 500, "maxWaitMs": 200, "delivery": "..."}` — the implementation gets its input in slices
  of at most `maxItems` items, held back for at most `maxWaitMs` milliseconds; `delivery` is passed
  through from the manifest when set. A designer can show it; it cannot be changed over this API.

The library also says which allow-list is in force for this project: `allowPipesEnforced` (always `true`
on a server) and `allowPipes`, a list of `{entry, source, scope}`: `entry` in the syntax of the flag,
`source` is `--allow-pipes` or a settings file and line, `scope` is `all` (every served project) or
`project` (this project's folder only):

```json
"allowPipesEnforced": true,
"allowPipes": [
  {"entry": "r", "source": "--allow-pipes", "scope": "all"},
  {"entry": "python:pipes/score", "source": "/home/me/.datatug.yaml:7", "scope": "project"}
]
```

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
It fetches nothing (see below).

### POST /pipes/test?id= (not for agents)

No body. Runs the test files of one project pipe, or of all, under the same rules as a run: a case
whose target needs a permission runs only when the operator allowed that pipe, and gets what its
manifest declares; no variable or secret of the server is passed. A case does not run when a file it
tests (a pipeline file, the pipeline file of a composite, at any depth) writes `grants:`: it is
`{"status": "not run", "passed": false, "failures": [{"message": "..."}]}` with the reason. A case is
compiled before it runs, with the grants and inputs of the run; a case that does not compile (a
binding that does not resolve, a parameter out of range) is judged from that compile without running:
`{"status": "failed", "error": "<code>"}`, passed only when the case expects that failure. The target of
a case must lie in the project, and a test on the server does not read or write project data
(`builtin:datatug/*` pipes). Tests fetch nothing. At most 2 tests run at once (429 `TOO_MANY_RUNS`), each
keeps at most 10,000 items of an output, and they stop, with their processes, when the server shuts down.
`{"passed": 3, "failed": 0, "files": 1, "results": [{"file": "pipes/lowercase/tests/lowercase.test.yaml", "name": "ascii", "line": 4, "passed": true, "durationMs": 1, "status": "passed"}]}`;
a failed case has `error` or `failures: [{port?, message, diff?}]`.

### POST /pipes/import (needs `--allow-writes`)

Body `{"reference": "acme/lowercase@^0.1", "as": "lower", "replace": false}`. Copies the pipe into
`pipes/<id>/` and pins it in `openflange.lock.yaml`. Answers `{"pipe": PipeContract, "lockfile": "openflange.lock.yaml", "warnings": []}`.
The server fetches the pipe from the registry. An import does not write into a folder that the
operator allows by its path (`--allow-pipes=python:pipes/score`): 403 `ACCESS_DENIED`; import it under
another id, or the operator removes the entry first.

## Pipelines

A pipeline is `pipelines/<id>/pipeline.yaml` (the executable graph), an optional `OPENFLANGE.md`
(manifest, when the pipeline is itself a pipe) and an optional `pipeline.layout.yaml` (positions; never
part of the graph or of the hash).

### GET /pipelines

```json
{"pipelines": [{"id": "customer-emails", "title": "", "hasManifest": false, "hasLayout": true, "nodes": 4,
                "hash": "sha256-908eac53...", "draft": false}]}
```

A file that cannot be parsed is listed with `nodes: -1`. `draft: true` marks work in progress (see the save).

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
  "draft": false,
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
`If-Match` is the same), `draft`.

**A save is clean by default**: a pipeline that does not validate is refused and nothing is written.

```
PUT /datatug/pipelines/customer-emails?project=shop
{"document": {...}, "layout": {...}, "ifHash": "sha256-908eac53..."}

400
{"error": {"code": "INVALID_REQUEST", "message": "the pipeline has 1 validation error(s)", "requestId": "..."},
 "details": {"validation": {"ok": false, "errors": [
   {"code": "E_REF", "severity": "error", "node": "mask", "port": "email", "path": "nodes.mask.inputs.email.from",
    "message": "node \"lowercase\" (pipe lowercase) has no output \"txt\"", "hint": "did you mean `lowercase.outputs.text`?"}],
   "warnings": []}}}
```

**Work in progress is kept only when the request says so**, with `draft: true`:

```
PUT /datatug/pipelines/customer-emails?project=shop
{"document": {...}, "layout": {...}, "ifHash": "sha256-908eac53...", "draft": true}

200
{"id": "customer-emails", "draft": true, "hash": "sha256-41c0...",
 "validation": {"ok": false, "draft": true, "errors": [ ...the same findings... ],
                "warnings": [{"code": "W_DRAFT", "severity": "warning", "file": "pipelines/customer-emails/pipeline.yaml",
                              "message": "the pipeline is stored as a draft: it does not run",
                              "hint": "save it again without `draft` once it validates"}]},
 ...}
```

- A draft is listed and read with `draft: true`, and every validation of the stored pipeline carries
  `draft: true` and the warning `W_DRAFT`, so that it never passes for a finished pipeline.
- A draft **does not run**: `POST .../runs` and the refresh of a dataset answer 400 with
  `details.problems[0]` = `{code: "E_UNSUPPORTED", message: "pipelines/<id> is a draft: it does not run"}`.
- The mark goes away by a save that validates (with or without `draft`): `draft: true` on a pipeline
  that validates stores a clean pipeline, so a designer may always send it while the user edits and
  leave it out for an explicit "save".
- What a save checks is the pipeline itself: references, ports, parameters, types. It does not ask
  whether the operator allows its pipes to run; that is answered by `POST .../validate`, by
  `runnable` of each pipe and by the run.
- YAML that cannot be parsed is refused (400) also with `draft: true`.
- The mark is kept in the layout file (`x-datatug-draft: true` in `pipeline.layout.yaml`), so
  `pipeline.yaml` stays a plain OpenFlange document. A client cannot set or clear it through `layout`.
  A pipeline file written by hand carries no mark: it is then reported by its validation errors only.
- 409 `REVISION_CONFLICT` when `ifHash` does not match the stored pipeline. Read it again.
- Answers the saved **Pipeline** (200), `ETag` set.

### PUT /pipelines/:id/layout (needs `--allow-writes`)

Body **Layout**. Answers `{"ok": true}`. Use it for moves on the canvas: it does not change the hash.

### DELETE /pipelines/:id (needs `--allow-writes`)

`{"ok": true}`. Pipeline datasets it wrote are kept and reported stale.

### POST /pipelines/:id/validate

Body **ValidateRequest** (all optional): `yaml` or `document` (a draft; without them the stored
pipeline is validated; the id need not exist yet), `manifest`, `parameters`. Always 200 for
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
cheap (it runs nothing and reads no database); call it on every edit, debounced. A node whose pipe the
operator has not allowed is an error `E_PERMISSION` with `node` set and the flag in `hint`.

**A server fetches only to import or search.** A validation, a contract, the library, a save, a run and
a test resolve references from the project, the cache and the lockfile only: they fetch nothing, clone
nothing and read no remote registry index. A pipe that is not there is reported as not found (or
"network access is disabled") until it is imported with `POST /pipes/import`.

### Allowed pipes

The person who starts the server says which pipes may run with permissions:

```
datatug serve --allow-pipes=r,python:pipes/score/score.py
```

- An entry is `<runtime>` (every pipe of that runtime) or `<runtime>:<path>` (one pipe: its folder, or
  its script file, relative to the root of the project). Entries are separated by commas; the flag
  may be repeated. The runtimes are those of the OpenFlange manifest: the script languages `python`,
  `r`, `node`, and the implementation types `executable` and `http`. Anything else is refused at
  startup. (There is no `duckdb` or `shell` runtime in OpenFlange: a shell script is an `executable`
  pipe, and the DuckDB pipes are DataTug builtins that need no entry.)
- An allowed pipe is granted the permissions its manifest declares (a process, the declared network
  hosts, the declared file paths), except variables and secrets, which have no value on a server; the
  other nodes of the pipeline get none of them. These grants are what OpenFlange checks before the
  process starts, not a limit on it: once it runs, nothing confines it (see Capabilities above). A pipe that is not on the list and needs a
  permission does not run: the run is refused before anything starts (403, `E_PERMISSION`, with the
  node and the flag that would allow it). An `http` pipe needs its own entry.
- Entries only add. `python` covers every Python pipe, so `python,python:pipes/score` is the same as
  `python`; there are no exclusions.
- A path is cleaned (`./pipes/score/` is `pipes/score`) and matched exactly: no patterns (`*`, `?`,
  `[` are refused), no prefixes, no absolute paths, nothing that leaves the project (`..`). A pipe
  fetched from a registry at run time lies outside the project and is matched by a broad entry only;
  an imported pipe lies in `pipes/` and is matched like any other.
- A bare pipe id is not an entry: it would be ambiguous with a runtime name, and the path says the
  same without doubt.
- The same list can be kept in the **settings file of the operator** (`~/.datatug.yaml`, or the file
  given with `--config`), in two scopes:

  ```yaml
  server:
    allowPipes:
      all:                       # every project this server serves
        entries: [r, "python:pipes/score/score.py"]
      projects:                  # one project only
        - path: /home/me/projects/shop     # the folder of the project (required)
          id: shop                         # optional: must match as well
          entries: ["executable:pipes/fetch"]
  ```

  The flag and the file are joined: entries only add, so there is nothing for one to override in the
  other. Entries of the flag apply to every served project (it is the operator's explicit choice for
  that server process). A project scope is bound to the **folder** of the project, compared with
  symbolic links resolved, because a project states its own id and a clone could state the id of
  another; when a project moves, its scope stops applying until the path is updated (the startup
  output says `applies to no served project`). A bad entry or an unknown key stops the server before
  it listens, with the file and the line.
- The list is **never read from a file of a project**: a cloned project cannot allow its own scripts.
- `datatug serve` prints the list in force at startup, each entry with its scope and its source;
  `datatug config allowed-pipes` prints what the settings file allows; `GET /pipes` has it per project.
- A server bound to a declared source profile refuses to start with allowed pipes, as it does with
  `--allow-writes`.
- On the command line nothing changes: `datatug pipeline run --grant ...` is given by the person who
  runs the pipeline, per run, as before. `--allow-pipes` is not offered there.

Planned, not in this version: pipes that a project declares and the user approves, once for a run or
remembered on first use. A remembered approval will live in the same settings file, bound to the
content hash of the pipe (a changed script asks again) and to the project, unless the user approves
it for all projects. The two scopes above (`all`, `projects[]`) are where such `approvals` will be
added beside `entries`, without changing what exists.

## Runs

A run lives in the memory of the server: the latest 50 are kept, at most 8 run at once, and a restart
forgets them. It does not end when the request that started it ends. **A run belongs to the session
that started it**: only that session (the same principal and policies) or the local owner of the
project lists it, reads its status, previews and logs, or cancels it; to another session it is 404. A
run started with no session is the owner's alone. A run lasts at most one hour:
then it is cancelled. When the server shuts down (Ctrl+C, SIGTERM, `--idle-timeout`) its runs are
cancelled; cancelling a run stops the processes its pipes started, with their children (the process
group). A preview keeps an item above 64 KiB as `{"$truncated": true, "bytes": n}` only, and a run
keeps at most 16 MiB of items for its previews; everything is still counted.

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

`{"runs": [RunStatus, ...]}`, newest first: the runs this session reads.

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

Not for agents: a diagnostic can quote the items a node read. Pass `next` as `since` to read on. The last 1000 entries are kept; `dropped` says that older ones were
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
     "writtenBy": {"principal": "alice", "context": "eee4ee13..."},
     "freshness": {"ageSeconds": 12, "stale": false},
     "table": "customers", "readable": true}
  ]
}
```

`writtenBy` (`{principal, context}`) is the session that wrote the dataset: the principal and a
fingerprint of its access policies. `readable` says whether the session of this request may read its
rows; when `false`, `unreadable` is the reason. **Rows are read only under the session that wrote
them**: `.../rows` answers 403 `ACCESS_DENIED` and a `builtin:datatug/dataset-source` node fails with
`E_PERMISSION` when the context differs, because the rows were filtered and masked for the writer and
the reader may be allowed less. The local owner of the project (the person who runs the server
without a restricting policy set; never an agent) reads every dataset. A dataset written before this
rule has no `writtenBy` and is readable by the local owner only. Only a session that may read a
dataset refreshes it, deletes it or writes it again from a run (403 `ACCESS_DENIED` and `E_PERMISSION`
otherwise): another session's snapshot is not replaced. To take one over, the owner deletes it first.
Every session sees that a dataset exists (its name, pipeline, node, run, times, freshness); for a
dataset it may not read, `rows`, `bytes` and `fileBytes` are 0, `columns` and `sources` are empty and
`writtenBy` is left out.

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

### DELETE /pipeline-datasets/:name (needs `--allow-writes`, not for agents)

`{"ok": true}`. Removes the dataset from the host, when this session may read it (or for the owner).

## A designer session

1. `GET /pipes` once: the palette, with contracts for the property panels and `supported`/`runnable` for badges.
2. `GET /pipelines`, `GET /pipelines/:id`: draw `document` at the positions of `layout`.
3. On an edit: `POST /pipelines/:id/validate` with the draft `document`; mark `errors[].node`/`port`.
4. Save: `PUT /pipelines/:id` with `document`, `layout`, `ifHash`; add `draft: true` to keep work that
   does not validate yet (autosave), leave it out for a save that must be clean. Moves only: `PUT .../layout`.
5. Run: `POST .../runs`, then `GET .../runs/:run?since=<revision>&wait=20` in a loop; colour nodes by
   `nodes[].state`, show counters; on a click on a port `GET .../preview`.
6. Cancel: `DELETE .../runs/:run`.

## Not in this version

Server-sent events (polling only); writing project pipes over HTTP (only import); pipes approved per project by the user
(see Allowed pipes); `$secret` providers (a pipeline that needs a secret fails validation on the server); runs that
survive a restart.
