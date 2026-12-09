// Package pipelines runs OpenFlange pipelines inside DataTug: it builds an
// OpenFlange engine for a project (its own pipes, the standard library, the
// registry and the DataTug builtins that read project queries and
// materialise pipeline datasets), validates and saves pipelines, and keeps
// the runs the CLI and the server start.
//
// This file is the JSON contract of the server API and of `--json` on the
// command line. Every type here is stable: a member is added, never renamed
// or given another meaning. Paths in it are relative to the project folder;
// no value of it holds a secret, a credential or a connection string.
package pipelines

import (
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
)

// Severities of a Problem.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// CodeDraft is the code of the warning a stored draft carries.
const CodeDraft = "W_DRAFT"

// Problem is one validation or run-time finding: an OpenFlange error code
// (E_* / W_*), a message, and where it is.
type Problem struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	// Node and Port locate the problem in the graph.
	Node string `json:"node,omitempty"`
	Port string `json:"port,omitempty"`
	// File is relative to the project folder; Line and Column are 1-based.
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
	// Path is the YAML path, such as `nodes.mask.inputs.email`.
	Path string `json:"path,omitempty"`
	// Hint is a concrete suggestion, when there is one.
	Hint    string         `json:"hint,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// PortContract is one named input or output of a pipe.
type PortContract struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Required    bool     `json:"required"`
	Variadic    bool     `json:"variadic,omitempty"`
	Description string   `json:"description,omitempty"`
	MediaTypes  []string `json:"mediaTypes"`
	// Schema is the port's schema as declared: {format, definition | path}.
	Schema any `json:"schema,omitempty"`
}

// ParameterContract is one parameter of a pipe.
type ParameterContract struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	HasDefault  bool     `json:"hasDefault"`
	Default     any      `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Enum        []any    `json:"enum,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
}

// Pipe sources of a library entry.
const (
	PipeSourceStd     = "std"
	PipeSourceBuiltin = "builtin"
	PipeSourceProject = "project"
)

// PipeContract is a pipe of the library with everything a designer needs to
// place it: how to reference it, its ports and parameters, where it runs and
// whether this host can run it.
type PipeContract struct {
	// Ref is the reference to write in `nodes.<id>.pipe` of a pipeline of
	// this project: `std:filter`, `builtin:datatug/query`, `../../pipes/mask-email`.
	Ref string `json:"ref"`
	// Source is std, builtin or project.
	Source string `json:"source"`
	// ID and Version are the pipe's own.
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	License     string   `json:"license,omitempty"`
	Keywords    []string `json:"keywords,omitempty"`
	Maturity    string   `json:"maturity,omitempty"`
	// Kind is source, sink or pipe.
	Kind          string              `json:"kind"`
	Cardinality   string              `json:"cardinality,omitempty"`
	Deterministic bool                `json:"deterministic,omitempty"`
	Inputs        []PortContract      `json:"inputs"`
	Outputs       []PortContract      `json:"outputs"`
	Parameters    []ParameterContract `json:"parameters"`
	// Implementation is the implementation type (builtin, expression, script,
	// executable, pipeline, http) and Language its language, when it has one.
	Implementation string `json:"implementation"`
	Language       string `json:"language,omitempty"`
	// Location is where a node of this pipe runs: local-go, subprocess, remote-http.
	Location string `json:"location,omitempty"`
	// Permissions are what the pipe needs granted before it runs.
	Permissions any `json:"permissions,omitempty"`
	// Supported is false when this host cannot run the pipe; Unsupported says why.
	Supported   bool   `json:"supported"`
	Unsupported string `json:"unsupported,omitempty"`
	// Runtime is what the operator's allow-list names: the language of a
	// script (`python`, `r`, `node`), else the implementation type.
	Runtime string `json:"runtime"`
	// Runnable is whether a run started on this host may use the pipe: it is
	// supported and, where the host keeps an allow-list of pipes, it needs no
	// permission or is on the list. NotRunnable is the reason when it is
	// not; AllowWith is the flag of `datatug serve` that would allow it.
	Runnable    bool   `json:"runnable"`
	NotRunnable string `json:"notRunnable,omitempty"`
	AllowWith   string `json:"allowWith,omitempty"`
	// Batch is the batch mode the manifest declares, read-only: the
	// implementation gets its input in slices of at most maxItems items held
	// back for at most maxWaitMs milliseconds.
	Batch *BatchContract `json:"batch,omitempty"`
	// Files are the pipe's files (project pipes), relative to its folder.
	Files []string `json:"files,omitempty"`
	// Documentation is the Markdown body of the manifest (single-pipe answers).
	Documentation string `json:"documentation,omitempty"`
	// Imported is set for a project pipe that was imported from the registry.
	Imported *ImportedPipe `json:"imported,omitempty"`
	// Problems are the findings of a project pipe whose manifest is not valid.
	Problems []Problem `json:"problems,omitempty"`
}

// BatchContract is the `batch` of a pipe manifest.
type BatchContract struct {
	MaxItems  int    `json:"maxItems"`
	MaxWaitMs int    `json:"maxWaitMs"`
	Delivery  string `json:"delivery,omitempty"`
}

// AllowedPipes is one entry of the operator's allow-list in force for a
// project: the entry in the syntax of the flag, where it was given (the flag,
// or a settings file and line) and its scope (`all` for every served
// project, `project` for this project's folder only).
type AllowedPipes struct {
	Entry  string `json:"entry"`
	Source string `json:"source,omitempty"`
	Scope  string `json:"scope,omitempty"`
}

// ImportedPipe is the lockfile pin of a project pipe that came from the registry.
type ImportedPipe struct {
	// Reference is the registry reference it was imported by.
	Reference string `json:"reference"`
	// Resolved is the exact distribution it was fetched from.
	Resolved  string `json:"resolved"`
	Version   string `json:"version"`
	Revision  string `json:"revision,omitempty"`
	Integrity string `json:"integrity"`
	// Modified is true when the files no longer hash to the locked integrity.
	Modified bool `json:"modified"`
}

// AdapterCapability says whether this host can run one kind of implementation.
type AdapterCapability struct {
	Adapter   string `json:"adapter"`
	Type      string `json:"type"`
	Language  string `json:"language,omitempty"`
	Location  string `json:"location"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
}

// Library is the pipes a pipeline of the project can use.
type Library struct {
	Std     []PipeContract `json:"std"`
	Builtin []PipeContract `json:"builtin"`
	Project []PipeContract `json:"project"`
	// Adapters are the implementation kinds of this host, available or not.
	Adapters []AdapterCapability `json:"adapters"`
	// Features are the optional features of this host, by name.
	Features map[string]bool `json:"features"`
	// References are the reference schemes (npm, git, https, registry) this
	// host resolves.
	References map[string]bool `json:"references"`
	// Registry is the location of the registry index that search uses.
	Registry string `json:"registry"`
	// AllowPipes is the operator's allow-list in force for this project, on a
	// host that keeps one (the server); absent on a host where the person who
	// runs a pipeline grants permissions themselves (the command line).
	AllowPipes []AllowedPipes `json:"allowPipes,omitempty"`
	// AllowPipesEnforced is true on a host that keeps an allow-list, also
	// when the list is empty.
	AllowPipesEnforced bool `json:"allowPipesEnforced"`
}

// PipelineSummary is a pipeline in a listing.
type PipelineSummary struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	HasManifest bool   `json:"hasManifest"`
	HasLayout   bool   `json:"hasLayout"`
	// Draft is true for a pipeline stored as work in progress: it did not
	// validate when it was saved and does not run.
	Draft bool `json:"draft"`
	// Nodes is the number of nodes; -1 when the file cannot be parsed.
	Nodes int `json:"nodes"`
	// Hash is the digest of the pipeline definition (see Pipeline.Hash).
	Hash string `json:"hash"`
}

// NodeDocument is one node of a pipeline, as written.
type NodeDocument struct {
	ID string `json:"id"`
	// Pipe is the reference, as written.
	Pipe string `json:"pipe"`
	// Inputs maps an input port to its sources, consumer side:
	// `inputs.<name>` or `<node>.outputs.<port>`. A variadic port has several.
	Inputs map[string][]string `json:"inputs,omitempty"`
	// Outputs holds the consumer-side controls of outputs.
	Outputs map[string]OutputControl `json:"outputs,omitempty"`
	// Parameters holds literal values and bindings: {"$param": name},
	// {"$env": NAME}, {"$expr": "<starlark>"}.
	Parameters map[string]any `json:"parameters,omitempty"`
	// Secrets maps a declared secret to {"$secret": REF}. A value is never stored.
	Secrets map[string]SecretRef `json:"secrets,omitempty"`
	// Grants are the permissions granted to this node.
	Grants json.RawMessage `json:"grants,omitempty"`
}

// OutputControl is a consumer-side control of a node output.
type OutputControl struct {
	// Discard drains the output; Enabled false leaves an optional output off.
	Discard bool  `json:"discard,omitempty"`
	Enabled *bool `json:"enabled,omitempty"`
}

// SecretRef names an entry of the runner's secret provider.
type SecretRef struct {
	Secret string `json:"$secret"`
}

// PipelineDocument is the structured form of pipeline.yaml. Saving it writes
// canonical YAML: the nodes in the order given here, every other key sorted.
type PipelineDocument struct {
	// Parameters are the pipeline's own parameters, as declared.
	Parameters map[string]any `json:"parameters,omitempty"`
	Nodes      []NodeDocument `json:"nodes"`
	// Outputs maps a pipeline output to its one source.
	Outputs map[string]string `json:"outputs,omitempty"`
}

// Layout is the content of pipeline.layout.yaml: positions by node id (or
// `inputs.<name>` / `outputs.<name>`), and the tool's own `x-` keys.
type Layout struct {
	Nodes map[string]map[string]any `json:"nodes,omitempty"`
	// Extensions are the top-level `x-` keys.
	Extensions map[string]any `json:"extensions,omitempty"`
}

// Pipeline is one pipeline with everything the designer opens it with.
type Pipeline struct {
	ID string `json:"id"`
	// YAML is pipeline.yaml as stored.
	YAML string `json:"yaml"`
	// Document is the structured form; nil when the file cannot be parsed
	// (Validation then says why).
	Document *PipelineDocument `json:"document"`
	// Manifest is the optional OPENFLANGE.md as stored.
	Manifest string `json:"manifest,omitempty"`
	// Layout is the stored layout; nil when there is none.
	Layout *Layout `json:"layout"`
	// Hash is `sha256-<hex>` over the pipeline file and its manifest. A save
	// can be made conditional on it, and a pipeline dataset is stale when its
	// pipeline no longer has the hash it was written under.
	Hash string `json:"hash"`
	// Draft is true for a pipeline stored as work in progress: it did not
	// validate when it was saved and does not run.
	Draft bool `json:"draft"`
	// Validation is the result of validating the stored pipeline.
	Validation *Validation `json:"validation,omitempty"`
}

// Validation is every error and warning of a pipeline, and its execution
// plan when there is no error.
type Validation struct {
	OK       bool      `json:"ok"`
	Errors   []Problem `json:"errors"`
	Warnings []Problem `json:"warnings"`
	// Draft is true when the stored pipeline is marked as a draft; the
	// warnings then say so (`W_DRAFT`).
	Draft bool `json:"draft,omitempty"`
	// Plan is the execution plan of the OpenFlange Pipeline specification
	// (section 6.5): nodes with their adapter, location, enabled ports,
	// resolved parameters and grants, edges with media types, and the
	// conversions the planner inserted. Secret values are never part of it.
	Plan json.RawMessage `json:"plan,omitempty"`
}

// SavePipelineRequest saves a pipeline. Exactly one of YAML and Document is
// given.
type SavePipelineRequest struct {
	YAML     *string           `json:"yaml,omitempty"`
	Document *PipelineDocument `json:"document,omitempty"`
	// Manifest, when given, replaces OPENFLANGE.md; an empty string removes it.
	Manifest *string `json:"manifest,omitempty"`
	// Layout, when given, replaces the layout.
	Layout *Layout `json:"layout,omitempty"`
	// IfHash, when given, must be the stored pipeline's hash ("" for a
	// pipeline that must not exist yet); otherwise the save is refused.
	IfHash *string `json:"ifHash,omitempty"`
	// Draft keeps work in progress: a pipeline that does not validate is
	// refused unless Draft is set, and is then stored marked as a draft. A
	// draft is listed and read as one and does not run until it is saved
	// again and validates.
	Draft bool `json:"draft,omitempty"`
}

// ValidateRequest validates the stored pipeline, or a draft that is not saved.
type ValidateRequest struct {
	// YAML or Document is a draft to validate instead of the stored file.
	YAML     *string           `json:"yaml,omitempty"`
	Document *PipelineDocument `json:"document,omitempty"`
	Manifest *string           `json:"manifest,omitempty"`
	// Parameters and Grants are those of a run (see RunRequest).
	Parameters map[string]any `json:"parameters,omitempty"`
	Grants     []string       `json:"grants,omitempty"`
	// CoerceParameters parses string values as the command line does.
	CoerceParameters bool `json:"-"`
	// forSave validates what a save stores: the permissions of its pipes are
	// not asked for, they are checked when the pipeline runs.
	forSave bool
}

// RunRequest starts a run.
type RunRequest struct {
	// Parameters are the values of the pipeline's own parameters.
	Parameters map[string]any `json:"parameters,omitempty"`
	// Grants are run-wide permission grants in the form of the command line:
	// `subprocess`, `network=host:port`, `fs.read=path`, `fs.write=path`,
	// `env=NAME`, `secret=NAME`, `remoteData=host`.
	Grants []string `json:"grants,omitempty"`
	// Inputs are the items of the pipeline's external inputs, by name.
	Inputs map[string][]json.RawMessage `json:"inputs,omitempty"`
	// PreviewLimit is the number of items kept per port (default 100, at most 1000).
	PreviewLimit int `json:"previewLimit,omitempty"`
	// CoerceParameters parses string values as the command line does.
	CoerceParameters bool `json:"-"`
}

// Run and node states.
const (
	StatePending   = "pending"
	StateRunning   = "running"
	StateCompleted = "completed"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
)

// PortStatus is the state and the counters of one port.
type PortStatus struct {
	// State is disconnected, connected, active, completed or failed.
	State   string `json:"state"`
	Records int64  `json:"records"`
	Bytes   int64  `json:"bytes"`
	// Preview is true when a preview of the port can be asked for.
	Preview bool `json:"preview"`
}

// NodeStatus is the state of one node of a run. Nodes of a nested pipeline
// have the id `<outer>/<inner>`.
type NodeStatus struct {
	ID string `json:"id"`
	// Pipe is the reference as written; Adapter and Location say what runs it.
	Pipe       string `json:"pipe,omitempty"`
	Adapter    string `json:"adapter,omitempty"`
	Location   string `json:"location,omitempty"`
	State      string `json:"state"`
	DurationMs int64  `json:"durationMs"`
	RecordsIn  int64  `json:"recordsIn"`
	RecordsOut int64  `json:"recordsOut"`
	BytesIn    int64  `json:"bytesIn"`
	BytesOut   int64  `json:"bytesOut"`
	// Inputs and Outputs are the node's ports by name.
	Inputs  map[string]PortStatus `json:"inputs"`
	Outputs map[string]PortStatus `json:"outputs"`
	// Error is set on the node that failed the run.
	Error *Problem `json:"error,omitempty"`
	// Usage holds what the node reported about itself (a dataset written,
	// policy limitations applied).
	Usage map[string]any `json:"usage,omitempty"`
	// Logs is the number of diagnostics the node has emitted so far.
	Logs int `json:"logs"`
}

// Conversion is a lossless conversion the planner inserted on an edge.
type Conversion struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Conversion string `json:"conversion"`
	MediaType  string `json:"mediaType"`
}

// RunStatus is the state of a run. Revision grows whenever anything in the
// status changes, so a client polls with `since=<revision>`.
type RunStatus struct {
	RunID      string `json:"runId"`
	PipelineID string `json:"pipelineId"`
	// PipelineHash is the digest of the definition the run executes.
	PipelineHash string     `json:"pipelineHash"`
	State        string     `json:"state"`
	Revision     int64      `json:"revision"`
	StartedAt    time.Time  `json:"startedAt"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
	DurationMs   int64      `json:"durationMs"`
	// Error is why the run failed or was cancelled.
	Error *Problem `json:"error,omitempty"`
	// PartialOutput is true when a run that did not complete had already
	// delivered output.
	PartialOutput bool `json:"partialOutput"`
	// Nodes are in execution order, nested nodes after their parent.
	Nodes []NodeStatus `json:"nodes"`
	// Inputs and Outputs are the pipeline's external ports.
	Inputs  map[string]PortStatus `json:"inputs"`
	Outputs map[string]PortStatus `json:"outputs"`
	// Conversions are the automatic conversions of this run's plan.
	Conversions []Conversion `json:"conversions"`
	// Datasets are the pipeline datasets the run wrote.
	Datasets []string `json:"datasets"`
	// PreviewLimit is the number of items kept per port.
	PreviewLimit int `json:"previewLimit"`
	// Logs is the number of diagnostics of the run so far.
	Logs int `json:"logs"`
}

// Terminal reports whether the run has ended.
func (s RunStatus) Terminal() bool {
	return s.State == StateCompleted || s.State == StateFailed || s.State == StateCancelled
}

// Port directions.
const (
	DirectionInputs  = "inputs"
	DirectionOutputs = "outputs"
)

// PreviewColumn is one column of a preview, for a grid.
type PreviewColumn struct {
	Name string `json:"name"`
	// Type is string, number, boolean, object, array, null or mixed.
	Type string `json:"type"`
}

// Preview is the first items that passed one port of a run: a bounded sample,
// never the stream.
type Preview struct {
	RunID string `json:"runId"`
	// Node is "" for a port of the pipeline itself.
	Node      string `json:"node"`
	Port      string `json:"port"`
	Direction string `json:"direction"`
	// From is the output the items were captured at: the port itself, or the
	// producer of an input.
	From string `json:"from"`
	// Producers lists every producer of a variadic input; From is one of them.
	Producers []string `json:"producers,omitempty"`
	Kind      string   `json:"kind"`
	MediaType string   `json:"mediaType,omitempty"`
	// Items are JSON values for a records, values or windows port, and
	// strings for a text port. A binary port has no items.
	Items   []json.RawMessage `json:"items"`
	Columns []PreviewColumn   `json:"columns"`
	// Limit is the most items a preview keeps; Truncated is true when more
	// items passed the port than are here; Records is how many passed so far.
	Limit     int   `json:"limit"`
	Truncated bool  `json:"truncated"`
	Records   int64 `json:"records"`
	// Complete is true when the run has ended, so the preview will not grow.
	Complete bool `json:"complete"`
	// Redacted is the number of items in which a secret value was masked.
	Redacted int `json:"redacted,omitempty"`
}

// LogEntry is one diagnostic of a run.
type LogEntry struct {
	// Seq grows by one per entry of the run; ask for `since=<seq>` to get the rest.
	Seq     int64     `json:"seq"`
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Node    string    `json:"node,omitempty"`
	Message string    `json:"message"`
}

// Logs is a page of diagnostics.
type Logs struct {
	RunID   string     `json:"runId"`
	Node    string     `json:"node,omitempty"`
	Entries []LogEntry `json:"entries"`
	// Next is the `since` of the next page.
	Next int64 `json:"next"`
	// Dropped is true when older entries were dropped: the log is a bounded ring.
	Dropped bool `json:"dropped"`
}

// Dataset is a pipeline dataset with its provenance and freshness.
type Dataset struct {
	pipedatasets.Provenance
	Freshness pipedatasets.Freshness `json:"freshness"`
	// Table is the SQL name of the dataset in `builtin:datatug/dataset-source`.
	Table string `json:"table"`
	// Readable is whether this session reads the rows of the dataset: it
	// wrote it under the same principal and policies, or it is the local
	// owner of the project. Unreadable is the reason when it does not.
	Readable   bool   `json:"readable"`
	Unreadable string `json:"unreadable,omitempty"`
}

// DatasetPreview is the first rows of a pipeline dataset.
type DatasetPreview struct {
	Name      string                 `json:"name"`
	Items     []json.RawMessage      `json:"items"`
	Columns   []PreviewColumn        `json:"columns"`
	Limit     int                    `json:"limit"`
	Truncated bool                   `json:"truncated"`
	Rows      int64                  `json:"rows"`
	Freshness pipedatasets.Freshness `json:"freshness"`
}

// RegistryPipe is one hit of a registry search.
type RegistryPipe struct {
	// ID is `<publisher>/<name>`, the reference to import it by.
	ID           string   `json:"id"`
	Title        string   `json:"title,omitempty"`
	Description  string   `json:"description,omitempty"`
	License      string   `json:"license,omitempty"`
	Keywords     []string `json:"keywords"`
	Languages    []string `json:"languages"`
	Runtimes     []string `json:"runtimes"`
	Latest       string   `json:"latest"`
	Distribution string   `json:"distribution"`
	Deprecated   bool     `json:"deprecated"`
	Score        int      `json:"score"`
}

// RegistrySearch is the answer of a registry search.
type RegistrySearch struct {
	// Registry is the location of the index that was searched.
	Registry string         `json:"registry"`
	Pipes    []RegistryPipe `json:"pipes"`
	Warnings []string       `json:"warnings,omitempty"`
}

// ImportRequest imports a registry pipe into the project's pipes/ folder.
type ImportRequest struct {
	// Reference is `<publisher>/<name>[@range]`.
	Reference string `json:"reference"`
	// As is the id of the project pipe; the pipe's own id when empty.
	As string `json:"as,omitempty"`
	// Replace allows overwriting a project pipe of that id.
	Replace bool `json:"replace,omitempty"`
}

// ImportResult is what an import did.
type ImportResult struct {
	Pipe PipeContract `json:"pipe"`
	// Lockfile is the lockfile that pins it, relative to the project folder.
	Lockfile string   `json:"lockfile"`
	Warnings []string `json:"warnings,omitempty"`
}

// TestResult is the outcome of the portable tests of pipes.
type TestResult struct {
	Passed  int        `json:"passed"`
	Failed  int        `json:"failed"`
	Files   int        `json:"files"`
	Results []TestCase `json:"results"`
}

// TestCase is one portable test.
type TestCase struct {
	File       string        `json:"file"`
	Name       string        `json:"name"`
	Line       int           `json:"line,omitempty"`
	Passed     bool          `json:"passed"`
	DurationMs int64         `json:"durationMs"`
	Status     string        `json:"status"`
	Error      string        `json:"error,omitempty"`
	Failures   []TestFailure `json:"failures,omitempty"`
}

// TestFailure is one unmet expectation of a test.
type TestFailure struct {
	Port    string `json:"port,omitempty"`
	Message string `json:"message"`
	Diff    string `json:"diff,omitempty"`
}
