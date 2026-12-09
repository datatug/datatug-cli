package pipelines

import (
	"bytes"
	"context"
	"embed"
	"errors"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/openflange/openflange-go/pipeline"
	"github.com/openflange/openflange-go/stream"
)

// Names of the DataTug builtins.
const (
	BuiltinQuery         = "builtin:datatug/query"
	BuiltinDataset       = "builtin:datatug/dataset"
	BuiltinDatasetSource = "builtin:datatug/dataset-source"
)

//go:embed manifests
var manifestFS embed.FS

// builtinManifest reads the embedded contract of a DataTug builtin. It is a
// variable so that tests can hand out a contract that does not fit.
var builtinManifest = readBuiltinManifest

func readBuiltinManifest(folder string) (*manifest.Manifest, error) {
	data, _ := manifestFS.ReadFile("manifests/" + folder + "/" + manifest.FileName)
	return manifest.Parse(data, manifest.ParseOptions{File: folder + "/" + manifest.FileName})
}

// registerBuiltins adds the DataTug builtins to the workspace's engine. A
// builtin the host cannot run is still registered, as unavailable, so that
// the library lists it and a pipeline that uses it is refused when planned.
func registerBuiltins(w *Workspace) error {
	queryUnavailable := ""
	if w.opts.Queries == nil {
		queryUnavailable = w.opts.QueriesUnavailable
		if queryUnavailable == "" {
			queryUnavailable = queryUnavailableDefault
		}
	}
	datasetsUnavailable := ""
	if w.opts.Datasets == nil {
		datasetsUnavailable = w.opts.DatasetsUnavailable
		if datasetsUnavailable == "" {
			datasetsUnavailable = datasetsUnavailableDefault
		}
	}
	for _, b := range []*adapter.Builtin{
		{Name: BuiltinQuery, Check: checkQuery, Run: w.runQuery, Unavailable: queryUnavailable},
		{Name: BuiltinDataset, Run: w.runDataset, Unavailable: datasetsUnavailable},
		{Name: BuiltinDatasetSource, Check: checkDatasetSource, Run: w.runDatasetSource, Unavailable: datasetsUnavailable},
	} {
		m, err := builtinManifest(strings.TrimPrefix(b.Name, "builtin:datatug/"))
		if err != nil {
			return err
		}
		b.Manifest = m
		if err := w.Engine.Registry.RegisterBuiltin(b); err != nil {
			return err
		}
	}
	return nil
}

// runInfo is what a run tells the builtins of its nodes: which pipeline and
// run they belong to, and where the rows of each source came from.
type runInfo struct {
	pipelineID string
	runID      string
	hash       string
	plan       *pipeline.Plan

	mu       sync.Mutex
	sources  map[string]pipedatasets.Source
	datasets []string
}

type runInfoKey struct{}

func withRunInfo(ctx context.Context, info *runInfo) context.Context {
	return context.WithValue(ctx, runInfoKey{}, info)
}

func runInfoOf(ctx context.Context) *runInfo {
	info, _ := ctx.Value(runInfoKey{}).(*runInfo)
	return info
}

func (r *runInfo) addSource(source pipedatasets.Source) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sources == nil {
		r.sources = map[string]pipedatasets.Source{}
	}
	r.sources[source.Node] = source
}

func (r *runInfo) addDataset(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.datasets = append(r.datasets, name)
}

func (r *runInfo) writtenDatasets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string{}, r.datasets...)
	sort.Strings(out)
	return out
}

// lineage lists the recorded sources that are upstream of a node, by node id.
func (r *runInfo) lineage(node string) []pipedatasets.Source {
	out := []pipedatasets.Source{}
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	upstream := map[string]bool{}
	if r.plan != nil {
		top, _, _ := strings.Cut(node, "/")
		queue := []string{top}
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			for _, edge := range r.plan.Edges {
				if edge.To.Node == current && edge.From.Node != "" && !upstream[edge.From.Node] {
					upstream[edge.From.Node] = true
					queue = append(queue, edge.From.Node)
				}
			}
		}
	}
	for _, id := range sortedKeys(r.sources) {
		top, _, _ := strings.Cut(id, "/")
		if upstream[top] {
			out = append(out, r.sources[id])
		}
	}
	return out
}

func queryRequest(n *adapter.Node) QueryRequest {
	req := QueryRequest{Node: n.ID, QueryID: n.Params.String("query"), SQL: n.Params.String("sql"), TugQL: n.Params.String("tugql"),
		Environment: n.Params.String("environment"), Database: n.Params.String("database"),
		Limit: int(n.Params.Int("limit", DefaultQueryRows))}
	req.Variables, _ = n.Params["variables"].(map[string]any)
	return req
}

func checkQuery(_ context.Context, n *adapter.Node) error {
	req := queryRequest(n)
	given := 0
	for _, text := range []string{req.QueryID, req.SQL, req.TugQL} {
		if strings.TrimSpace(text) != "" {
			given++
		}
	}
	switch {
	case given != 1:
		return errs.New(errs.Param, "give exactly one of the parameters `query`, `sql` and `tugql`").
			WithHint("`query` names a saved query of the project; `sql` and `tugql` are inline text")
	case req.QueryID == "" && req.Database == "":
		return errs.New(errs.Param, "inline `%s` needs the parameter `database`", req.Kind()).
			WithHint("name the project database (catalog) the text runs against")
	}
	return nil
}

// errRowLimit stops a query runner once the node has emitted its limit.
var errRowLimit = errors.New("row limit reached")

// appendRecord appends the row as one JSON object with the columns in order.
func appendRecord(dst []byte, columns []string, row map[string]any) ([]byte, error) {
	dst = append(dst, '{')
	for i, column := range columns {
		if i > 0 {
			dst = append(dst, ',')
		}
		key, _ := json.Marshal(column)
		value, err := json.Marshal(row[column])
		if err != nil {
			return nil, errs.New(errs.Format, "column %q holds a value that is not JSON: %v", column, err)
		}
		dst = append(append(append(dst, key...), ':'), value...)
	}
	return append(dst, '}'), nil
}

func (w *Workspace) runQuery(ctx context.Context, n *adapter.Node, io *adapter.IO) error {
	req := queryRequest(n)
	out := stream.NewBatcher(io.Out("records"), 0)
	emitted, more := 0, false
	result, err := w.opts.Queries.RunQuery(ctx, req, func(columns []string, rows []map[string]any) error {
		for _, row := range rows {
			if emitted >= req.Limit {
				more = true
				return errRowLimit
			}
			record, err := appendRecord(nil, columns, row)
			if err != nil {
				return err
			}
			if err := out.Add(ctx, stream.Raw(record)); err != nil {
				return err
			}
			emitted++
		}
		return nil
	})
	if err != nil && !errors.Is(err, errRowLimit) {
		return err
	}
	if err := out.Flush(ctx); err != nil {
		return err
	}
	source := pipedatasets.Source{Node: n.ID, Kind: req.Kind(), QueryID: result.QueryID, Environment: result.Environment, Connection: result.Connection}
	if text := req.SQL + req.TugQL; text != "" {
		source.TextHash = textHash(text)
	}
	runInfoOf(ctx).addSource(source)
	for _, limitation := range result.Limitations {
		io.Logf("warn", "policy: %s", limitation)
	}
	if more || result.Truncated {
		io.Logf("warn", "the result was cut at %d rows; raise the parameter `limit` (at most %d) to read more", emitted, MaxQueryRows)
	}
	io.ReportUsage(map[string]any{"rows": emitted, "truncated": more || result.Truncated, "limitations": len(result.Limitations)})
	return nil
}

// datasetError turns a store error into an OpenFlange error.
func datasetError(err error, name string) error {
	switch {
	case errors.Is(err, pipedatasets.ErrBusy):
		return errs.New(errs.Resource, "pipeline dataset %q is being written by another run", name).WithHint("wait for that run to end, or cancel it")
	case errors.Is(err, pipedatasets.ErrTooLarge):
		return errs.New(errs.Resource, "%s", err.Error())
	case errors.Is(err, pipedatasets.ErrNotFound):
		return errs.New(errs.Runtime, "there is no pipeline dataset %q", name).
			WithHint("run the pipeline that writes it: `datatug pipeline dataset refresh %s`", name)
	case errors.Is(err, pipedatasets.ErrRequiresCGO):
		return errs.New(errs.Unsupported, "%s", err.Error())
	}
	var coded *errs.Error
	if errors.As(err, &coded) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errs.New(errs.Runtime, "pipeline dataset %q: %s", name, err.Error())
}

func (w *Workspace) runDataset(ctx context.Context, n *adapter.Node, nio *adapter.IO) error {
	name := n.Params.String("name")
	writer, err := w.opts.Datasets.NewWriter(name)
	if err != nil {
		return datasetError(err, name)
	}
	defer writer.Abort()
	// Judged while this run holds the writer: no other run replaces the
	// dataset in between.
	if existing, err := w.opts.Datasets.Get(name); err == nil {
		if err := w.mayWrite(existing, "replace"); err != nil {
			return err
		}
	}
	in := nio.In("records")
	for {
		batch, err := in.Read(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		for _, item := range batch.All() {
			if err := writer.Write(item.Bytes()); err != nil {
				return datasetError(err, name)
			}
		}
	}
	info := runInfoOf(ctx)
	provenance := pipedatasets.Provenance{Node: n.ID, Sources: info.lineage(n.ID)}
	if info != nil {
		provenance.PipelineID, provenance.RunID, provenance.PipelineHash = info.pipelineID, info.runID, info.hash
	}
	if access := w.opts.Access; access.Context != "" {
		provenance.WrittenBy = &pipedatasets.WrittenBy{Principal: access.Principal, Context: access.Context}
	}
	written, err := writer.Commit(ctx, provenance)
	if err != nil {
		return datasetError(err, name)
	}
	info.addDataset(name)
	columns := make([]string, 0, len(written.Columns))
	for _, column := range written.Columns {
		columns = append(columns, column.Name+" "+column.Type)
	}
	nio.Logf("info", "pipeline dataset %q: %d rows, columns: %s", name, written.Rows, strings.Join(columns, ", "))
	if written.Wrapped {
		nio.Logf("warn", "pipeline dataset %q: items that are not objects were stored as {\"%s\": item}", name, pipedatasets.ValueColumn)
	}
	nio.ReportUsage(map[string]any{"rows": written.Rows, "fileBytes": written.FileBytes})
	return nil
}

func checkDatasetSource(_ context.Context, n *adapter.Node) error {
	name, sqlText := n.Params.String("name"), strings.TrimSpace(n.Params.String("sql"))
	datasets, listed := n.Params.Strings("datasets")
	switch {
	case (name == "") == (sqlText == ""):
		return errs.New(errs.Param, "give exactly one of the parameters `name` and `sql`")
	case !listed:
		return errs.New(errs.Param, "the parameter `datasets` is a list of dataset names")
	case sqlText != "" && len(datasets) == 0:
		return errs.New(errs.Param, "`sql` needs the parameter `datasets`: the pipeline datasets it reads").
			WithHint("a dataset is a table named like the dataset, with `-` written as `_`")
	case name != "" && len(datasets) > 0:
		return errs.New(errs.Param, "`datasets` is used with `sql`, not with `name`")
	}
	for _, dataset := range datasets {
		if !pipedatasets.ValidName(dataset) {
			return errs.New(errs.Param, "%q is not a pipeline dataset name", dataset)
		}
	}
	return nil
}

func (w *Workspace) runDatasetSource(ctx context.Context, n *adapter.Node, nio *adapter.IO) error {
	name, sqlText := n.Params.String("name"), strings.TrimSpace(n.Params.String("sql"))
	datasets, _ := n.Params.Strings("datasets")
	out := stream.NewBatcher(nio.Out("records"), 0)
	rows := int64(0)
	emit := func(row []byte) error {
		rows++
		return out.Add(ctx, stream.Raw(bytes.Clone(row)))
	}
	read := datasets
	if sqlText == "" {
		read = []string{name}
	}
	if err := w.mayReadDatasets(read); err != nil {
		return err
	}
	var err error
	if sqlText != "" {
		err = w.opts.Datasets.Query(ctx, sqlText, datasets, emit)
		name = strings.Join(datasets, ",")
	} else {
		err = w.opts.Datasets.Read(ctx, name, pipedatasets.ReadOptions{Limit: int(n.Params.Int("limit", 0))}, emit)
	}
	if err != nil {
		return datasetError(err, name)
	}
	source := pipedatasets.Source{Node: n.ID, Kind: "dataset", QueryID: name}
	if sqlText != "" {
		source.TextHash = textHash(sqlText)
	}
	runInfoOf(ctx).addSource(source)
	nio.ReportUsage(map[string]any{"rows": rows})
	return out.Flush(ctx)
}
