package pipelines

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/pipeline"
	"github.com/openflange/openflange-go/runner"
	"github.com/openflange/openflange-go/stream"
)

// Bounds of the run registry.
const (
	// DefaultPreviewLimit and MaxPreviewLimit bound the items kept per port.
	DefaultPreviewLimit = 100
	MaxPreviewLimit     = 1000
	// MaxPreviewItemBytes bounds one previewed item; a larger item is
	// replaced by a note of its size.
	MaxPreviewItemBytes = 64 << 10
	// MaxLogEntries is the size of a run's diagnostics ring.
	MaxLogEntries = 1000
	// MaxRuns is the number of runs a Manager keeps; MaxActiveRuns the number
	// it runs at once.
	MaxRuns       = 50
	MaxActiveRuns = 8
)

// maxRunPreviewBytes bounds the bytes of the items one run keeps for its
// previews, over all its ports; every item is still counted. A variable for
// tests.
var maxRunPreviewBytes = 16 << 20

// keptItem is an item a run keeps for a preview. An item above
// MaxPreviewItemBytes is kept as its size only.
type keptItem struct {
	item stream.Item
	// size is the size of an item that was not kept; 0 for a kept item.
	size int
}

// capture is what the tap keeps of one output: its counters and first items.
type capture struct {
	records int64
	bytes   int64
	items   []keptItem
}

// Run is one execution of a pipeline. Every method is safe for concurrent use.
type Run struct {
	// access is the session that started the run: its rows were read under
	// that session's principal and policies (MayRead).
	access     Access
	project    string
	id         string
	pipelineID string
	hash       string
	plan       *pipeline.Plan
	info       *runInfo
	limit      int
	secrets    [][]byte
	cancel     context.CancelFunc
	done       chan struct{}
	// producers maps `<node>.inputs.<port>` (and `outputs.<name>`) to the
	// tap points whose items arrive there.
	producers map[string][]runner.TapPoint

	mu sync.Mutex
	// kept is the size of the items kept for previews (maxRunPreviewBytes).
	kept     int
	revision int64
	changed  chan struct{}
	started  time.Time
	finished *time.Time
	snapshot map[string]runner.NodeProgress
	captures map[runner.TapPoint]*capture
	report   *runner.Report
	failure  *errs.Error
	logs     []LogEntry
	logSeq   int64
	nodeLogs map[string]int
}

// ID is the run id.
func (r *Run) ID() string { return r.id }

// PipelineID is the id of the pipeline the run executes.
func (r *Run) PipelineID() string { return r.pipelineID }

// Project is the id of the project the pipeline belongs to.
func (r *Run) Project() string { return r.project }

// Done is closed when the run has ended.
func (r *Run) Done() <-chan struct{} { return r.done }

// Cancel asks the run to stop. The run ends as cancelled soon after.
func (r *Run) Cancel() { r.cancel() }

// bump must be called with r.mu held.
func (r *Run) bump() {
	r.revision++
	close(r.changed)
	r.changed = make(chan struct{})
}

// Observe implements runner.Tap: it counts everything and keeps the first items.
func (r *Run) Observe(at runner.TapPoint, b stream.Batch) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.captures[at]
	if c == nil {
		c = &capture{}
		r.captures[at] = c
	}
	c.records += int64(b.Len())
	c.bytes += int64(b.Bytes())
	for _, item := range b.All() {
		if len(c.items) >= r.limit || r.kept >= maxRunPreviewBytes {
			break
		}
		size := len(item.Bytes())
		if size > MaxPreviewItemBytes {
			c.items = append(c.items, keptItem{size: size})
			continue
		}
		// A copy: the item must not hold the batch it came in.
		c.items = append(c.items, keptItem{item: stream.Raw(bytes.Clone(item.Bytes()))})
		r.kept += size
	}
	return true
}

func (r *Run) diagnostic(d adapter.Diagnostic) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logSeq++
	r.logs = append(r.logs, LogEntry{Seq: r.logSeq, Time: d.Time.UTC(), Level: d.Level, Node: d.Node, Message: r.redactText(d.Message)})
	if len(r.logs) > MaxLogEntries {
		r.logs = r.logs[len(r.logs)-MaxLogEntries:]
	}
	r.nodeLogs[d.Node]++
	r.bump()
}

func (r *Run) progress(s runner.Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for _, node := range s.Nodes {
		if r.snapshot[node.ID] != node {
			r.snapshot[node.ID] = node
			changed = true
		}
	}
	if changed {
		r.bump()
	}
}

func (r *Run) finish(report *runner.Report, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	r.finished, r.report = &now, report
	if err != nil {
		r.failure = errs.As(err, errs.Runtime)
	}
	r.bump()
	close(r.done)
}

// Wait blocks until the run's revision is beyond since, the run has ended,
// or ctx is done; it returns the status then.
func (r *Run) Wait(ctx context.Context, since int64) RunStatus {
	for {
		r.mu.Lock()
		revision, changed, ended := r.revision, r.changed, r.finished != nil
		r.mu.Unlock()
		if revision > since || ended {
			return r.Status()
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return r.Status()
		}
	}
}

// Revision is the current revision of the run's status.
func (r *Run) Revision() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revision
}

func portStatus(report *runner.PortReport) PortStatus {
	return PortStatus{State: string(report.State), Records: report.Records, Bytes: report.Bytes, Preview: report.State != runner.PortDisconnected}
}

// live is the status of a port of a run that has not ended. Must be called
// with r.mu held.
func (r *Run) live(enabled bool, points []runner.TapPoint) PortStatus {
	if !enabled {
		return PortStatus{State: string(runner.PortDisconnected)}
	}
	status := PortStatus{State: string(runner.PortConnected), Preview: true}
	for _, point := range points {
		if c := r.captures[point]; c != nil {
			status.Records += c.records
			status.Bytes += c.bytes
		}
	}
	if status.Records > 0 {
		status.State = string(runner.PortActive)
	}
	return status
}

func (r *Run) problem(e *errs.Error) *Problem {
	p := Problem{Code: string(e.Code), Severity: SeverityError, Message: r.redactText(e.Message), Node: e.Node, Port: e.Port, Hint: e.Hint}
	return &p
}

// Status is the current state of the run.
func (r *Run) Status() RunStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := RunStatus{RunID: r.id, PipelineID: r.pipelineID, PipelineHash: r.hash, State: StateRunning, Revision: r.revision,
		StartedAt: r.started, FinishedAt: r.finished, DurationMs: time.Since(r.started).Milliseconds(),
		Nodes: []NodeStatus{}, Inputs: map[string]PortStatus{}, Outputs: map[string]PortStatus{},
		Conversions: []Conversion{}, Datasets: r.info.writtenDatasets(), PreviewLimit: r.limit, Logs: int(r.logSeq)}
	for _, c := range r.plan.Conversions {
		s.Conversions = append(s.Conversions, Conversion{From: c.From.String(), To: c.To.String(), Conversion: c.Conversion, MediaType: c.MediaType})
	}
	var failure *errs.Error
	if r.finished != nil {
		s.DurationMs = r.finished.Sub(r.started).Milliseconds()
		s.State = StateFailed
		failure = r.failure
		if r.report != nil {
			s.State, s.PartialOutput = string(r.report.State), r.report.PartialOutput
			if r.report.Error != nil {
				failure = r.report.Error
			}
		}
		if failure != nil {
			s.Error = r.problem(failure)
		}
	}
	for _, port := range r.plan.Inputs {
		s.Inputs[port.Name] = r.live(port.Enabled, []runner.TapPoint{{Port: port.Name}})
		if r.report != nil && r.report.Inputs[port.Name] != nil {
			s.Inputs[port.Name] = portStatus(r.report.Inputs[port.Name])
		}
	}
	for _, port := range r.plan.Outputs {
		s.Outputs[port.Name] = r.live(port.Enabled, r.producers["outputs."+port.Name])
		if r.report != nil && r.report.Outputs[port.Name] != nil {
			s.Outputs[port.Name] = portStatus(r.report.Outputs[port.Name])
		}
	}
	r.plan.Walk(func(path string, n *pipeline.Node) {
		node := NodeStatus{ID: path, Pipe: n.Pipe, Adapter: n.Adapter, Location: string(n.Location), State: StatePending,
			Inputs: map[string]PortStatus{}, Outputs: map[string]PortStatus{}, Logs: r.nodeLogs[path]}
		if progress, ok := r.snapshot[path]; ok {
			node.State = string(progress.State)
			node.RecordsIn, node.RecordsOut, node.BytesIn, node.BytesOut = progress.RecordsIn, progress.RecordsOut, progress.BytesIn, progress.BytesOut
		}
		for name, port := range n.Inputs {
			node.Inputs[name] = r.live(port.Enabled, r.producers[path+".inputs."+name])
		}
		for name, port := range n.Outputs {
			node.Outputs[name] = r.live(port.Enabled, []runner.TapPoint{{Node: path, Port: name}})
		}
		if r.report != nil && r.report.Nodes[path] != nil {
			final := r.report.Nodes[path]
			node.State, node.DurationMs, node.Usage = string(final.State), final.DurationMs, final.Usage
			node.RecordsIn, node.RecordsOut, node.BytesIn, node.BytesOut = 0, 0, 0, 0
			for name, port := range final.Ports.Inputs {
				node.Inputs[name] = portStatus(port)
				node.RecordsIn, node.BytesIn = node.RecordsIn+port.Records, node.BytesIn+port.Bytes
			}
			for name, port := range final.Ports.Outputs {
				node.Outputs[name] = portStatus(port)
				node.RecordsOut, node.BytesOut = node.RecordsOut+port.Records, node.BytesOut+port.Bytes
			}
		} else if r.finished != nil && node.State == StatePending {
			node.State = s.State
		}
		if failure != nil && failure.Node == path {
			node.Error = r.problem(failure)
		}
		s.Nodes = append(s.Nodes, node)
	})
	return s
}

// redactText masks secret values in a message. Callers hold no lock: the
// secrets of a run never change.
func (r *Run) redactText(text string) string {
	for _, secret := range r.secrets {
		text = strings.ReplaceAll(text, string(secret), "***")
	}
	return text
}

// redact masks the secret values of the run in one item.
func (r *Run) redact(item []byte) ([]byte, bool) {
	masked := false
	for _, secret := range r.secrets {
		if bytes.Contains(item, secret) {
			item, masked = bytes.ReplaceAll(item, secret, []byte("***")), true
		}
	}
	return item, masked
}

func jsonType(item []byte) string {
	switch item[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	}
	return "number"
}

// inferColumns names the columns of previewed items: the fields of the
// objects in first-seen order, or one column `value` for anything else.
func inferColumns(items []json.RawMessage) []PreviewColumn {
	columns := []PreviewColumn{}
	index := map[string]int{}
	note := func(name, kind string) {
		at, seen := index[name]
		if !seen {
			index[name] = len(columns)
			columns = append(columns, PreviewColumn{Name: name, Type: kind})
			return
		}
		switch {
		case columns[at].Type == "null":
			columns[at].Type = kind
		case kind != "null" && columns[at].Type != kind:
			columns[at].Type = "mixed"
		}
	}
	for _, item := range items {
		fields, isObject, err := stream.Raw(item).Fields()
		if err != nil || !isObject {
			note("value", jsonType(item))
			continue
		}
		for _, field := range fields {
			note(field.Name, jsonType(field.Value.Bytes()))
		}
	}
	return columns
}

// previewItems turns captured items into the JSON values of a preview.
func (r *Run) previewItems(kind stream.Kind, captured []keptItem) (items []json.RawMessage, redacted int) {
	items = make([]json.RawMessage, 0, len(captured))
	if kind == stream.Binary || kind == stream.Batches {
		return items, 0
	}
	for _, kept := range captured {
		if kept.size > 0 {
			raw, _ := json.Marshal(map[string]any{"$truncated": true, "bytes": kept.size})
			items = append(items, raw)
			continue
		}
		raw := kept.item.Bytes()
		if kind == stream.Text || !json.Valid(raw) {
			raw, _ = json.Marshal(string(raw))
		}
		if len(raw) > MaxPreviewItemBytes {
			raw, _ = json.Marshal(map[string]any{"$truncated": true, "bytes": len(raw)})
		}
		raw, masked := r.redact(raw)
		if masked {
			redacted++
		}
		items = append(items, raw)
	}
	return items, redacted
}

// Preview is the bounded sample of one port. node is "" for a port of the
// pipeline itself; direction is inputs or outputs. An input shows what its
// producers emitted, in producer order.
func (r *Run) Preview(node, direction, port string) (*Preview, error) {
	if direction != DirectionInputs && direction != DirectionOutputs {
		return nil, errs.New(errs.Param, "a port direction is `inputs` or `outputs`, not %q", direction)
	}
	p := &Preview{RunID: r.id, Node: node, Port: port, Direction: direction, Limit: r.limit, Columns: []PreviewColumn{}}
	var points []runner.TapPoint
	var kind stream.Kind
	found := false
	if node == "" {
		ports := r.plan.Outputs
		if direction == DirectionInputs {
			ports = r.plan.Inputs
		}
		for _, external := range ports {
			if external.Name == port {
				found, kind, p.MediaType = true, external.Kind, external.MediaType
			}
		}
		points = r.producers["outputs."+port]
		if direction == DirectionInputs {
			points = []runner.TapPoint{{Port: port}}
		}
	} else {
		known := false
		var names []string
		r.plan.Walk(func(path string, n *pipeline.Node) {
			names = append(names, path)
			if path != node {
				return
			}
			known = true
			ports := n.Outputs
			if direction == DirectionInputs {
				ports = n.Inputs
			}
			if planned := ports[port]; planned != nil {
				found, kind, p.MediaType = true, planned.Kind, planned.MediaType
			}
		})
		if !known {
			return nil, notFound("node", node, names).WithNode(node)
		}
		points = r.producers[node+".inputs."+port]
		if direction == DirectionOutputs {
			points = []runner.TapPoint{{Node: node, Port: port}}
		}
	}
	if !found {
		return nil, errs.New(errs.Ref, "there is no port %s.%s", direction, port).WithNode(node).WithPort(port)
	}
	p.Kind = string(kind)
	r.mu.Lock()
	var captured []keptItem
	for _, point := range points {
		if len(points) > 1 || direction == DirectionInputs || node == "" {
			p.Producers = append(p.Producers, point.String())
		}
		if c := r.captures[point]; c != nil {
			p.Records += c.records
			for _, item := range c.items {
				if len(captured) < r.limit {
					captured = append(captured, item)
				}
			}
		}
	}
	p.Complete = r.finished != nil
	r.mu.Unlock()
	if len(points) > 0 {
		p.From = points[0].String()
	}
	p.Items, p.Redacted = r.previewItems(kind, captured)
	p.Truncated = p.Records > int64(len(p.Items))
	if kind.JSONLines() {
		p.Columns = inferColumns(p.Items)
	}
	return p, nil
}

// Logs returns the diagnostics after seq `since`, of one node or (node "")
// of the whole run.
func (r *Run) Logs(node string, since int64) Logs {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := Logs{RunID: r.id, Node: node, Entries: []LogEntry{}, Next: r.logSeq}
	out.Dropped = len(r.logs) > 0 && r.logs[0].Seq > since+1
	for _, entry := range r.logs {
		if entry.Seq > since && (node == "" || entry.Node == node || strings.HasPrefix(entry.Node, node+"/")) {
			out.Entries = append(out.Entries, entry)
		}
	}
	return out
}

// producersOf indexes, for every input of every node and every output of the
// pipeline, the tap points that feed it. Inside a nested pipeline, an input
// of the pipeline itself is fed by what feeds the composite node's input.
func producersOf(plan *pipeline.Plan, prefix string, outer map[string][]runner.TapPoint, into map[string][]runner.TapPoint) {
	type link struct {
		index  int
		points []runner.TapPoint
	}
	byConsumer := map[string][]link{}
	for _, edge := range plan.Edges {
		var points []runner.TapPoint
		switch {
		case edge.From.Node != "":
			points = []runner.TapPoint{{Node: prefix + edge.From.Node, Port: edge.From.Port}}
		case prefix == "":
			points = []runner.TapPoint{{Port: edge.From.Port}}
		default:
			points = outer[strings.TrimSuffix(prefix, "/")+".inputs."+edge.From.Port]
		}
		key := "outputs." + edge.To.Port
		if edge.To.Node != "" {
			key = prefix + edge.To.Node + ".inputs." + edge.To.Port
		} else if prefix != "" {
			continue
		}
		byConsumer[key] = append(byConsumer[key], link{edge.To.Index, points})
	}
	for key, links := range byConsumer {
		sort.SliceStable(links, func(i, j int) bool { return links[i].index < links[j].index })
		for _, l := range links {
			into[key] = append(into[key], l.points...)
		}
	}
	for _, node := range plan.Nodes {
		if node.Sub != nil {
			producersOf(node.Sub, prefix+node.ID+"/", into, into)
		}
	}
}

// Manager keeps the runs of one host: at most MaxRuns, the oldest ended run
// making room for a new one.
type Manager struct {
	// RunTimeout, when positive, is the longest a run lasts: it is
	// cancelled then. Set it before the first run.
	RunTimeout time.Duration

	mu       sync.Mutex
	runs     map[string]*Run
	order    []string
	shutdown bool
	// tracked is the work other than runs that stops with the host: pipe
	// tests (Track).
	tracked map[*tracked]struct{}
}

// tracked is one piece of work Shutdown cancels and waits for.
type tracked struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// MaxActiveTests is the number of pipe tests a Manager runs at once.
const MaxActiveTests = 2

// Track starts work that stops with the host, such as the tests of pipes:
// the returned context is cancelled by Shutdown, which waits until done is
// called. It refuses work after Shutdown and beyond MaxActiveTests.
func (m *Manager) Track(ctx context.Context) (context.Context, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shutdown {
		return nil, nil, errs.New(errs.Unsupported, "the host is shutting down; it starts no test")
	}
	if len(m.tracked) >= MaxActiveTests {
		return nil, nil, errs.New(errs.Resource, "%d pipe tests are in progress; this host runs at most %d at once", len(m.tracked), MaxActiveTests).
			WithHint("wait for a test to end")
	}
	tctx, cancel := context.WithCancel(ctx)
	t := &tracked{cancel: cancel, done: make(chan struct{})}
	m.tracked[t] = struct{}{}
	var once sync.Once
	return tctx, func() {
		once.Do(func() {
			cancel()
			m.mu.Lock()
			delete(m.tracked, t)
			m.mu.Unlock()
			close(t.done)
		})
	}, nil
}

// Shutdown cancels every run in progress and the work it tracks (Track),
// starts no other, and waits until they have ended (their processes
// stopped) or ctx is done.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.shutdown = true
	var waits []<-chan struct{}
	for _, run := range m.runs {
		run.Cancel()
		waits = append(waits, run.Done())
	}
	for t := range m.tracked {
		t.cancel()
		waits = append(waits, t.done)
	}
	m.mu.Unlock()
	for _, done := range waits {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// NewManager creates an empty run registry.
func NewManager() *Manager {
	return &Manager{runs: map[string]*Run{}, tracked: map[*tracked]struct{}{}}
}

// MayRead reports whether a session reads the run: its status, previews and
// logs. A run is read under the session that started it (the same principal
// and policies) or by the owner of the project; a run started with no
// session is the owner's alone.
func (r *Run) MayRead(a Access) bool {
	return a.Operator || r.access.Context != "" && a.Context == r.access.Context
}

// Get returns a run by id.
func (m *Manager) Get(id string) (*Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if run := m.runs[id]; run != nil {
		return run, nil
	}
	return nil, errs.New(errs.Ref, "there is no run %q", id).WithHint("a run is kept in memory until newer runs replace it or the host stops")
}

// List returns the status of every kept run, newest first; pipelineID, when
// given, selects the runs of one pipeline.
func (m *Manager) List(pipelineID string) []RunStatus {
	m.mu.Lock()
	runs := make([]*Run, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		runs = append(runs, m.runs[m.order[i]])
	}
	m.mu.Unlock()
	out := []RunStatus{}
	for _, run := range runs {
		if pipelineID == "" || run.pipelineID == pipelineID {
			out = append(out, run.Status())
		}
	}
	return out
}

// ListProject is List for the runs of one project that a session reads
// (Run.MayRead): a host that serves several projects and sessions keeps
// their runs apart.
func (m *Manager) ListProject(project, pipelineID string, a Access) []RunStatus {
	m.mu.Lock()
	runs := make([]*Run, 0, len(m.order))
	for i := len(m.order) - 1; i >= 0; i-- {
		if run := m.runs[m.order[i]]; run.project == project && run.pipelineID == pipelineID && run.MayRead(a) {
			runs = append(runs, run)
		}
	}
	m.mu.Unlock()
	out := []RunStatus{}
	for _, run := range runs {
		out = append(out, run.Status())
	}
	return out
}

func ended(r *Run) bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// admit makes room for one more run. Must be called with m.mu held.
func (m *Manager) admit() error {
	if m.shutdown {
		return errs.New(errs.Unsupported, "the host is shutting down; it starts no run")
	}
	active := 0
	for _, run := range m.runs {
		if !ended(run) {
			active++
		}
	}
	if active >= MaxActiveRuns {
		return errs.New(errs.Resource, "%d runs are in progress; this host runs at most %d at once", active, MaxActiveRuns).
			WithHint("wait for a run to end, or cancel one")
	}
	for len(m.order) >= MaxRuns {
		// Fewer than MaxActiveRuns runs are in progress and MaxActiveRuns is
		// below MaxRuns: one of the kept runs has ended.
		i := slices.IndexFunc(m.order, func(id string) bool { return ended(m.runs[id]) })
		delete(m.runs, m.order[i])
		m.order = slices.Delete(m.order, i, i+1)
	}
	return nil
}

// newRunID is a seam for tests.
var newRunID = func() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "run-" + hex.EncodeToString(b[:])
}

// enabledOutputs names the external outputs a plan produces.
func enabledOutputs(plan *pipeline.Plan) []string {
	var names []string
	for _, port := range plan.Outputs {
		if port.Enabled {
			names = append(names, port.Name)
		}
	}
	return names
}

// StartOptions are what the caller of Start binds itself.
type StartOptions struct {
	// Inputs and Outputs bind external ports to streams of the caller. An
	// output that is not bound is drained; its preview is still kept.
	Inputs  map[string]stream.Reader
	Outputs map[string]stream.Writer
	// DefaultOutput receives the pipeline's output when it has exactly one
	// and Outputs does not bind it: the standard output of a command.
	DefaultOutput stream.Writer
}

// Start compiles the stored pipeline and starts running it. It returns as
// soon as the run exists; a pipeline that does not validate is not started
// and the error is its validation errors. ctx bounds the whole run, so a
// server passes one that outlives the request.
func (m *Manager) Start(ctx context.Context, w *Workspace, pipelineID string, req RunRequest, o StartOptions) (*Run, error) {
	if w.IsDraft(ctx, pipelineID) {
		return nil, errs.New(errs.Unsupported, "pipelines/%s is a draft: it does not run", pipelineID).
			WithHint("save it again without `draft` once it validates")
	}
	c, err := w.compile(ctx, pipelineID, nil, nil, req.Parameters, req.CoerceParameters, req.Grants, false, false)
	if err != nil {
		return nil, err
	}
	limit := req.PreviewLimit
	switch {
	case limit <= 0:
		limit = DefaultPreviewLimit
	case limit > MaxPreviewLimit:
		limit = MaxPreviewLimit
	}
	run := &Run{access: w.opts.Access, id: newRunID(), project: w.Project.ID, pipelineID: pipelineID, hash: c.hash, plan: c.plan, limit: limit, done: make(chan struct{}),
		changed: make(chan struct{}), started: time.Now().UTC(), snapshot: map[string]runner.NodeProgress{},
		captures: map[runner.TapPoint]*capture{}, nodeLogs: map[string]int{}, producers: map[string][]runner.TapPoint{}}
	run.info = &runInfo{pipelineID: pipelineID, runID: run.id, hash: c.hash, plan: c.plan}
	producersOf(c.plan, "", nil, run.producers)
	// A compiled plan has the runtime handle (Spec) of every node.
	c.plan.Walk(func(_ string, n *pipeline.Node) {
		for _, value := range n.Spec.Secrets {
			if value == "" {
				continue
			}
			run.secrets = append(run.secrets, []byte(value))
			if quoted, _ := json.Marshal(value); string(quoted[1:len(quoted)-1]) != value {
				run.secrets = append(run.secrets, quoted[1:len(quoted)-1])
			}
		}
	})
	inputs := map[string]stream.Reader{}
	for name, reader := range o.Inputs {
		inputs[name] = reader
	}
	for name, raws := range req.Inputs {
		items := make([]stream.Item, 0, len(raws))
		for i, raw := range raws {
			item, err := stream.ParseJSON(raw)
			if err != nil {
				return nil, errs.New(errs.Format, "item %d of the input %q is not a JSON value", i, name).WithPort(name)
			}
			items = append(items, item)
		}
		inputs[name] = stream.FromItems(items...)
	}
	outputs := map[string]stream.Writer{}
	for name, writer := range o.Outputs {
		outputs[name] = writer
	}
	if enabled := enabledOutputs(c.plan); o.DefaultOutput != nil && len(enabled) == 1 && outputs[enabled[0]] == nil {
		outputs[enabled[0]] = o.DefaultOutput
	}
	m.mu.Lock()
	if err := m.admit(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.runs[run.id] = run
	m.order = append(m.order, run.id)
	m.mu.Unlock()

	runCtx, cancel := context.WithCancel(withRunInfo(ctx, run.info))
	if m.RunTimeout > 0 {
		cancel()
		runCtx, cancel = context.WithTimeout(withRunInfo(ctx, run.info), m.RunTimeout)
	}
	run.cancel = cancel
	go func() {
		defer cancel()
		report, err := w.Engine.Run(runCtx, c.plan, runner.Options{Inputs: inputs, Outputs: outputs, DiscardUnbound: true,
			Diagnostics: run.diagnostic, Tap: run, Progress: run.progress, ProgressInterval: 100 * time.Millisecond, RunID: run.id})
		run.finish(report, err)
	}()
	return run, nil
}
