---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Serve

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/serve?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/serve?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/serve?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/datatug-cli/spec/features/cli/serve?op=request-change) |

**Status:** Implementing
**Source Ideas:** —

## Summary

`datatug serve` starts an HTTP server that exposes the DataTug agent API. The server makes one or more locally-stored DataTug projects available to the DataTug Web UI (at `datatug.app` or a local PWA build), so users can browse, query, and scan databases through a browser while the data and credentials stay on their machine.

By default the command also opens the user's browser to the Web UI URL pointing at the local agent.

## Synopsis

```
datatug serve
datatug serve --host <host> --port <port> [--local] [--client-url <url>]
datatug serve --project <id>
datatug serve --dir <path>
```

## Problem

DataTug's Web UI is hosted at `datatug.app`, but the data lives on the user's machine (or behind their firewall). The agent process bridges the two: the browser talks to `localhost:8989` (the agent), and the agent reads the on-disk project and connects to local databases on the user's behalf.

Users need:

- A one-command way to start the agent against one or all of their projects.
- A consistent default that "just works" — sensible host/port, automatic browser launch.
- An escape hatch (`--local`) for users who self-host the Web UI build.

## Behavior

### Project selection

The agent serves one or many projects.

#### REQ: serve-all-by-default

When neither `--project` nor `--dir` is supplied, the agent MUST serve every project registered in `~/.datatug.yaml`. Each project is addressable in the Web UI by its `id`.

#### REQ: serve-single-via-dir

When `--dir <path>` is supplied, the agent MUST serve only the project at that path. The project ID is read from the project file in that directory.

#### REQ: dir-no-multi-list

The `--dir` flag MUST NOT accept a list of paths or a semicolon-separated set. Serving multiple specified projects via the command line is out of scope for this MVP; multi-project serving is the implicit behavior when `--dir` is omitted. The current implementation explicitly rejects `;`-separated input.

### Host and port

#### REQ: default-host

The default host MUST be `localhost`. The user-level config (`Settings.Server.Host`) MAY override the default. The `--host`/`-h` flag MUST override both.

#### REQ: default-port

The default port MUST be `8989`. The user-level config (`Settings.Server.Port`) MAY override the default. The `--port`/`-o` flag MUST override both.

### Client URL and browser launch

The agent constructs a URL pointing at the Web UI and opens it in the user's default browser.

#### REQ: default-remote-client

Without `--local`, the default client URL MUST be `https://datatug.app/pwa/repo/<host>:<port>`. The browser MUST be opened to that URL with the agent's host:port appended as `/agent/<host>:<port>`.

#### REQ: web-ui-flag

`--web-ui[=<version>]` MUST make the server also serve an installed DataTug web UI from its own origin (static files behind the Host check only; the API keeps the session token) and print `http://<ui-host>:<port>/store/http-<ui-host>:<port>#code=…` plus a `127.0.0.1` fallback link with its own one-time code. It replaces the former `--local` idea of a bundled UI. Contract: [web-ui](../web-ui/README.md).

#### REQ: client-url-override

`--client-url <url>` MUST override both defaults. The agent appends `/agent/<host>:<port>` to whatever URL is supplied.

#### REQ: browser-failure-non-fatal

Failure to launch the browser MUST log a warning to stdout and MUST NOT abort serving. The HTTP server is the primary deliverable; the browser launch is a convenience.

### HTTP server lifecycle

#### REQ: blocks-until-signal

`datatug serve` MUST block in the foreground until it receives an interrupt signal (Ctrl-C / SIGTERM). It MUST NOT daemonize itself.

#### REQ: graceful-shutdown

On signal receipt, the HTTP server MUST perform a graceful shutdown: stop accepting new connections, allow in-flight requests up to a short bounded timeout, then exit `0`. The current implementation has a TODO for graceful shutdown — remediation is tracked under Outstanding Questions.

#### REQ: idle-timeout

`--idle-timeout <duration>` MUST make the server shut down gracefully and exit `0` once that long has passed with no HTTP request. The default `0` serves until stopped. It is how [`datatug daemon`](../daemon/README.md) bounds the lifetime of the server it owns.

#### REQ: origins-and-token

The server admits exactly two browser origins: `https://datatug.app` and the host `datatug.localhost` (`http` or `https`, no port or a numeric one); `localhost:*`, `127.0.0.1:*`, `*.datatug.app` and `app.incidentius.com` are refused, and no flag or variable adds one. Every route but a CORS preflight (answered by origin only, with `Access-Control-Allow-Private-Network: true` when the preflight asks and the origin is listed) and `POST /datatug/session/exchange` requires the session token, `Authorization: Bearer <token>`. At start the server creates a random secret and keeps it in `~/datatug/daemon/access-<port>.key` (`$DATATUG_DAEMON_DIR`, mode `0600`), removed when it exits; the CLI's own clients (`incident`, `execution`, `compare`, `query` lookups) and `datatug daemon url` read it from there. A one-time code, `v1.<expiry>.<nonce>.<signature>`, valid 10 minutes and accepted once, is minted from the secret locally; the web UI reads it from the link's URL fragment, posts `{"code": ...}` to the exchange route and receives `{"token": ...}`, then sends the token on every request. A hand-started `datatug serve` prints its web UI link with `#code=<code>`; a server started with `--idle-timeout` (the daemon) prints none into its log. **Amended 2026-11-07 (founder direction, Feature [web-ui](../web-ui/README.md)):** only while this server itself serves the web UI (`--web-ui`), the exact origins `http://<ui-host>:<port>`, `http://localhost:<port>`, `http://127.0.0.1:<port>` and `http://[::1]:<port>` of its own port are also admitted, and `<ui-host>` (a `*.localhost` name) is accepted as Host. **Consequences:** local web UI development runs at `http://datatug.localhost:<port>` (no longer `localhost:4200`), a page of another product's UI loses access, and a client of the agent that is not one of the CLI's own (curl, a script) must send the token from the key file.

#### REQ: result-route

The API MUST answer `GET /datatug/results/<id>` with `{"meta": <the members of meta.json>, "recordset": <data.json's recordset>, "query": <meta.query>, "prompt": <the prompt as plain text, present once `query results annotate` recorded one>}` (`meta.unavailable.editor: too-large` says `query.text`/`params` were dropped for size; `query` and `prompt` are additive; the contract version stays 1 and readers that predate them ignore them) of a result stored by `query run --result-id` (see [query](../query/README.md)), behind the request guard and the session token like every route, and MUST NOT open a database or run a query for it. A write-only server has no such route. Refusals carry a reason code and never the id or a path: an id outside the grammar is `400` (`bad-result-id`), a missing or expired result `404` (`result-not-found`), one whose files are not complete `404` (`result-incomplete`), an unknown format version `400` (`result-version-unsupported`), a result directory that is a link or not the user's `403` (`result-refused`, nothing is read through it), and a store that cannot be read `503` (`results-store-unavailable`). The request log writes the path with `:id` in place of the id.

#### REQ: serve-cross-database-queries

`exec/run_query` MUST run a saved TugQL query that reads named databases (a text body's `databases (` block with `alias::path` sources, or a structured body whose sources carry a `database`) the way the saved CLI run does ([query REQ: cross-database-sources](../query/README.md#req-cross-database-sources)): each database is bound once, through `pkg/tugqlbind`, to a database catalog (SQL or inGitDB) of the served project in the request's `environment` (an alias without a target is the source of the same name; `datatug:///<db>` or the project's own id names one of its sources), and the query is read through `secureread.Executor.RunFederatedTugQL`, every source its own leaf through the session's policies. A binding is named by the id the single-source read reports for its catalog (the deduplicated catalog id), whichever of the catalog's names (its DbModel or its catalog id) the query wrote, and its leaves are checked against the labels of that id. Target resolution is skipped for such a query: its sources are its bindings, and `provenance.source` is the root's source. These answer `INVALID_REQUEST` (`queryId`): a target naming another project, a connection-string target, a target naming an environment other than the request's (`?env=` of another environment), a name that is no database catalog (a recordset definition, an HTTP query), and a source naming no database next to one that does. A request with a `source` answers `INVALID_REQUEST` (`source`), as the CLI refuses `--source` with a databases block, and a query with a cloud-watch artifact override is refused (that override binds SQL queries only). A bound name the project cannot resolve answers `SOURCE_UNAVAILABLE`; a document that does not parse binds nothing and is reported by the read, as before. Each leaf MUST be checked against the sensitivity labels of its catalog with the label guard `datatug serve` installs (`endpoints.SetFederatedLabelGuard`, strict as the served principal's reads are); without one, a policy-governed federated read is refused. A label refusal answers `FIELD_PROTECTED`. An agent's federated read is first authorized against the policies (a denied query answers `ACCESS_DENIED`, never a label answer), then judged like raw SQL on every bound source, in alias order: a source with protected columns, or one that cannot be described, refuses it.

### Execution evidence storage

#### REQ: execution-receipts-follow-incident-routing

Immutable execution receipts MUST use the same configured incident-store route as their incident: the project repository by default, or an explicitly configured dedicated or application repository. Receipts are written through that repository's DALgo-backed lock and atomic-write path under `executions/YYYY/MM/<executionId>.json`; the server MUST NOT introduce a second source-store abstraction.

`server.incidentStores` in `~/.datatug.yaml` supplies shared incident/evidence routes. Each entry has `storeId`, `kind` (`project-repository`, `dedicated-repository`, or `application-repository`), `repository`, and the `project` qualifier required by a project route. Omitting the section preserves the project-repository default.

#### REQ: snapshot-bytes-are-private-sqlite-state

Snapshot typed-row bytes and their mutable availability state MUST live outside every routed Git repository in a server-private modernc SQLite sidecar. The directory is selected by `--evidence-dir`, then `server.evidenceDir`, then `DATATUG_EVIDENCE_DIR`, then `~/.datatug/evidence`. Each routed store owns `<directory>/<storeId>/snapshots.sqlite`; directories are mode `0700` and the database is mode `0600`.

The snapshot cap is selected by `--snapshot-byte-cap`, then `server.snapshotByteCap`, with a 2 MiB default. Retention is selected by `--snapshot-retention`, then `server.snapshotRetention`, with a 30-day default. A canonical snapshot larger than the cap is refused without a partial snapshot. Expiry deletes the bytes and advances separate lifecycle state while leaving the immutable receipt and `snapshotRef` unchanged. The SQLite database and its journal files MUST never be added to the routed Git repository.

Snapshot retention is denied unless `server.snapshotPolicies.<project>.sources.<source>.allow`
is explicitly `true`. `maskedColumns` on that source policy names exact returned column
names that are removed in the trusted execution path before snapshot bytes are encoded or
stored. A missing project, missing source, or `allow: false` still permits the immutable
execution receipt but leaves its `snapshotRef` absent. Example:

```yaml
server:
  snapshotPolicies:
    payments:
      sources:
        billing:
          allow: true
          maskedColumns: [cardNumber, secret]
```

### Pipes that run with permissions

#### REQ: allow-pipes

A pipeline run started over HTTP MUST run a pipe that needs a permission (a process, the network, files of the host) only when the operator allowed that pipe, with `--allow-pipes` or with `server.allowPipes` of the settings file (`~/.datatug.yaml` or the `--config` file). An entry is `<runtime>` or `<runtime>:<path>`; the runtimes are the script languages of the OpenFlange manifest (`python`, `r`, `node`) and the implementation types `executable` and `http`; a path is relative to the project root, names one pipe folder or one script file, and MUST NOT be absolute, leave the project or contain a pattern. The default is empty. An allowed pipe MUST be granted the permissions its manifest declares, except variables of the environment and secrets; these grants are checked before a process starts and do not confine it. A request MUST NOT be able to add to the list (`grants` in a request answers 403), and neither may a document of the project: a pipeline file (or the pipeline file of a composite pipe) whose nodes write `grants:` MUST NOT validate, and a pipe test whose files (at any depth) write `grants:` MUST NOT run. Each allowed pipe MUST be judged on its own: its permissions MUST NOT reach the other nodes of the pipeline, and a `std:` pipe whose permissions follow from its parameters (`std:file-source`, `std:file-sink`, `std:http-source`) MUST NOT run on a server. A server MUST pass no variable of its environment and no secret to a pipe: a process gets `PATH`, `HOME`, `LANG` and `TMPDIR` only, a declared variable has no value, and `{$env}`/`{$secret}` bindings do not resolve (the operator configures none in this version). `POST /datatug/pipes/test` MUST obey the same list, MUST be refused to an agent, and MUST NOT run a target outside the project or a `builtin:datatug/*` pipe; a case MUST be compiled with the grants and inputs of its run before it runs, and a case that does not compile MUST NOT run (fail closed). A server MUST NOT fetch, clone or read a remote registry index except to import or search (`POST /datatug/pipes/import`, `GET /datatug/pipes/search`). An import MUST NOT write into a folder the list allows by its path. Startup MUST say plainly that an allowed process pipe is not sandboxed and runs with the full authority of the user who runs the server. An entry matches the path as written (symbolic links are not resolved). A run that uses a pipe that is not allowed MUST be refused before anything starts, naming the node and the flag value that would allow it. `GET /datatug/pipes` MUST mark every pipe `runnable` or not, with the reason (`notRunnable`) and, where an entry can allow it, the exact flag value (`allowWith`), and MUST list the entries in force for the project with their source and scope (`allowPipes[]: {entry, source, scope}`).

#### REQ: pipeline-runs-bounded

A pipeline run started over HTTP MUST end within one hour (it is cancelled then). Cancelling a run, its time running out, and the shutdown of the server (Ctrl+C, SIGTERM, the idle timeout) MUST stop the processes its pipes started, with their children (the process group). A run MUST keep a bounded preview: an item above the preview item size is kept as its size only, and the items kept per run are bounded in bytes. Run logs, like previews, MUST be refused to an agent. A run MUST be read only under the session that started it (the same principal and policies) or by the local owner of the project: another session MUST NOT list it, read its status, previews or logs, or cancel it. Pipe tests MUST stop, with their processes, when the server shuts down or `datatug pipe test` is interrupted; a server MUST run at most 2 pipe tests at once.

#### REQ: pipeline-datasets-per-session

A session that may not read the rows of a pipeline dataset MUST NOT learn its row count, sizes, columns, sources or writer from a listing, and MUST NOT delete it, refresh it, or replace it from a run. `DELETE /datatug/pipeline-datasets/:name` MUST need `--allow-writes` and MUST be refused to an agent.

#### REQ: allow-pipes-operator-only

The list MUST be read from the flag and from the settings file of the person who runs the server only, never from a file of a served project. The settings file has two scopes: `all.entries` for every served project and `projects[].entries` for the project in the folder `path` (compared with symbolic links resolved; an optional `id` must match as well). Entries of the flag apply to every served project. Flag and file are joined (entries only add). A bad entry or an unknown key MUST stop the server before it listens, naming the file and the line. Startup MUST print every entry in force with its scope and its source. A server bound to a declared source profile MUST refuse to start with allowed pipes.

### URL agent suffix

#### REQ: agent-suffix-format

The URL the agent navigates the browser to MUST embed the agent's listening address as `<host>:<port>`, except when port equals `0` or `80`, in which case only `<host>` MUST be used (no `:port` suffix). This matches the current implementation.

## Parameters

| Flag | Aliases | Type | Default | Description |
|---|---|---|---|---|
| `--host` | `-h` | string | `localhost` | Bind address. |
| `--port` | `-o` | int | `8989` | Bind port. |
| `--web-ui` |  | string | `""` (`auto` when given bare) | Also serve the installed web UI; `=<version>` picks one. |
| `--ui-host` |  | string | `datatug-app.localhost` | Host name of the served web UI (`localhost`, `127.0.0.1` or `*.localhost`). |
| `--ui-connect-src` |  | string array | — | Exact https origin the served page may also reach (CSP `connect-src`). |
| `--client-url` |  | string | `""` | Override the Web UI URL the browser opens. |
| `--project` | `-p` | string | `""` | Serve only the project with this registry ID. |
| `--dir` | `-d` | string | `""` | Serve only the project rooted at this path. |
| `--evidence-dir` |  | string | `$DATATUG_EVIDENCE_DIR` or `~/.datatug/evidence` | Private SQLite snapshot directory. |
| `--snapshot-byte-cap` |  | int | `2097152` | Maximum canonical bytes retained for one snapshot. |
| `--snapshot-retention` |  | duration | `720h` | Retention before snapshot bytes expire. |
| `--idle-timeout` |  | duration | `0` | Exit after this long with no HTTP request (`0` = never). |
| `--allow-pipes` |  | string array | — | Pipes that may run with the permissions they declare in runs started over HTTP: `<runtime>` or `<runtime>:<path>`, comma-separated, repeatable. Joined with `server.allowPipes` of the settings file. |

## Exit codes

| Exit code | Meaning |
|---|---|
| `0` | Server stopped cleanly (graceful shutdown) |
| `2` | Conflict between flags (e.g., `--dir` with `;`-separated value) |
| `3` | `--project <id>` not found in registry, or `--dir <path>` is not a DataTug project |
| `4` | Failed to bind to host:port |
| `1` | Generic runtime error |

## Interaction with Other Features

| Feature | Interaction |
|---|---|
| [CLI](../README.md) | Parent. Uses shared host/port defaults from the user-level config. |
| [config](../config/README.md) | Reads `Settings.Server.Host` / `Settings.Server.Port` from the same file. |
| [projects](../projects/README.md) | Multi-project mode (no `--dir`) serves every entry in the projects registry. |
| [scan](../scan/README.md) | The Web UI may trigger scans against connected DBs through the agent's API. |
| [ui](../ui/README.md) | Independent. TUI does not consume the HTTP API. |

## Acceptance Criteria

### AC: only-allowed-pipes-run

**Requirements:** serve#req:allow-pipes, serve#req:allow-pipes-operator-only, serve#req:pipeline-runs-bounded, serve#req:pipeline-datasets-per-session

`pkg/pipeallow/pipeallow_test.go` covers the syntax, path escapes, matching, broad and narrowed entries, the scopes and the settings file with file and line. `pkg/pipelines/allow_test.go` and `pkg/server/endpoints/pipelines_allow_test.go` run a pipe that starts a process: refused by default and with grants in the request, refused under a scope of another project, run when allowed. `apps/datatugapp/commands/serve_allow_pipes_test.go` starts `serve` with the flag, the settings file, both, bad entries, and a project that carries its own list (ignored). `pkg/pipelines/security_test.go` and `pkg/pipelines/review_test.go` cover grants written in pipeline and test files, per-node judgment, pipe tests on a server, imports over allowed paths, offline validation, run time limits, cancel and shutdown stopping child processes, bounded previews and concurrent saves; `pkg/pipelines/datasets_cgo_test.go` and `pkg/server/endpoints/pipelines_datasets_cgo_test.go` cover the dataset redaction and the delete, refresh and overwrite refusals; `pkg/server/interrupt_test.go` covers the shutdown on Ctrl+C.

### AC: result-route-reads-the-files

**Requirements:** serve#req:result-route, serve#req:origins-and-token

With a stored result, `GET /datatug/results/<id>` with the session token from a listed origin answers its meta and rows; without the token it is `401`, from another origin `403`; a bad id, a missing, expired, incomplete or unknown-version result, a linked result directory and an unreadable store answer their reason codes with no id, path or value; the request log holds no result id.

### AC: execution-evidence-stays-out-of-git

**Requirements:** serve#req:execution-receipts-follow-incident-routing, serve#req:snapshot-bytes-are-private-sqlite-state

A recorded project execution writes its immutable receipt below the routed repository's `executions/YYYY/MM/` tree while its snapshot bytes appear only in the configured private SQLite sidecar. Dedicated and application routes write the receipt to their configured repository. Expiring a snapshot removes its bytes without changing the receipt.

### AC: saved-query-reads-two-databases

**Requirements:** serve#req:serve-cross-database-queries

A served project with sources `chinook` (catalog id `chinook-local`) and `geo` and a saved `support-reps.query.tugql` declaring `sales = 'datatug:///chinook'` and `geo` answers `exec/run_query` for it with the joined rows, `provenance.source` `chinook`, and every leaf checked against the labels of `chinook` or `geo`; the same query written with `crm = 'datatug:///chinook-local'` is checked against `chinook`'s labels and a label refusal answers `FIELD_PROTECTED`; with no label guard installed a policy-governed run answers `FIELD_PROTECTED`; a target naming another project or another environment answers `INVALID_REQUEST`, an unknown source `SOURCE_UNAVAILABLE`, a request with a `source` `INVALID_REQUEST`; an agent whose policy denies a table gets `ACCESS_DENIED`, and an agent's run otherwise stops at the first bound source raw-SQL judgement refuses. (`TestExecRunQueryRunsASavedQueryAcrossTwoDatabases`, `TestExecRunQueryFederatedLabelsUseTheCatalogID`, `TestExecRunQueryFederatedReadWithoutALabelGuardIsRefused`, `TestExecRunQueryFederatedBindingFailures`, `TestExecRunQueryFederatedRefusesASourceOrAnOverride`, `TestServedCatalog`, `TestExecRunQueryAgentFederatedReadDeniedByPolicy`, `TestExecRunQueryAgentFederatedReadIsGuardedPerSource`.)

### AC: defaults-bind-localhost-8989

**Requirements:** serve#req:default-host, serve#req:default-port

`datatug serve` with no flags and no server config binds to `localhost:8989` and opens the default browser to `https://datatug.app/pwa/repo/localhost:8989/agent/localhost:8989`.

### AC: web-ui-served-same-origin

**Requirements:** serve#req:web-ui-flag, serve#req:origins-and-token

`datatug serve --web-ui` with an installed web UI answers `GET /` with the app's `index.html` (runtime meta and CSP set) without a token, answers API routes only with the session token, refuses a foreign Host, and prints the `datatug-app.localhost` and `127.0.0.1` links, each with its own code.

### AC: ctrl-c-stops-cleanly

**Requirements:** serve#req:blocks-until-signal, serve#req:graceful-shutdown

Sending SIGINT to a running `datatug serve` causes the process to exit `0` within a bounded grace period.

### AC: missing-dir-fails-clearly

**Requirements:** serve#req:serve-single-via-dir

`datatug serve --dir ./not-a-project` exits `3` with a stderr message naming the missing/invalid project.

## Open Questions

- Graceful shutdown is currently a TODO in the implementation. Should that land alongside this spec or in a follow-up?
- Should the agent emit a structured "ready" line (e.g., a single JSON object) on stdout when it has bound the port, so test harnesses can wait deterministically?
- The default client URL hardcodes `https://datatug.app`. Should that be configurable via `Settings.Client.UrlConfig`?
- Should the browser auto-launch be disable-able via `--no-browser`? Useful in CI and headless setups.
- Today `--host` shadows the parent CLI's `-h`/`--help`. Should the short alias change to something else?

---
*This document follows the https://specscore.org/feature-specification*
