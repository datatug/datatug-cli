package pipelines

import (
	"bytes"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"sort"
	"strconv"
	"strings"

	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/pipeline"
	"gopkg.in/yaml.v3"
)

// LayoutSpec is the `spec` of a layout file.
const LayoutSpec = pipeline.LayoutSpec

func scalar(tag, value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}

func str(value string) *yaml.Node {
	n := &yaml.Node{}
	n.SetString(value)
	return n
}

// number is a number literal, kept as written.
func number(literal string) *yaml.Node {
	// yaml.v3 reads an integer beyond 64 bits as a float, and writes a tag
	// for any literal it would read as another type than the one named here.
	if _, err := strconv.ParseInt(literal, 10, 64); err != nil {
		return scalar("!!float", literal)
	}
	return scalar("!!int", literal)
}

func mapping(flow bool, pairs ...*yaml.Node) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: pairs}
	if flow {
		n.Style = yaml.FlowStyle
	}
	return n
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// yamlValue renders a JSON-shaped value as YAML with sorted keys, keeping
// number literals as they were written.
func yamlValue(v any) *yaml.Node {
	switch t := v.(type) {
	case nil:
		return scalar("!!null", "null")
	case bool:
		return scalar("!!bool", strconv.FormatBool(t))
	case string:
		return str(t)
	case json.Number:
		return number(t.String())
	case int64:
		return number(strconv.FormatInt(t, 10))
	case float64:
		return number(strconv.FormatFloat(t, 'g', -1, 64))
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, e := range t {
			n.Content = append(n.Content, yamlValue(e))
		}
		return n
	case map[string]any:
		n := mapping(false)
		for _, k := range sortedKeys(t) {
			n.Content = append(n.Content, str(k), yamlValue(t[k]))
		}
		// An empty mapping and a binding (`{$param: name}`) stay on one line.
		if len(t) == 0 || len(t) == 1 && strings.HasPrefix(n.Content[0].Value, "$") {
			n.Style = yaml.FlowStyle
		}
		return n
	}
	// Anything else came from Go, not from JSON: through JSON it becomes one
	// of the shapes above.
	data, _ := json.Marshal(v)
	return yamlValue(decodeJSONValue(data))
}

// decodeJSONValue decodes JSON keeping number literals; invalid JSON is null.
func decodeJSONValue(data []byte) any {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v)
	return v
}

func encodeYAML(root *yaml.Node) []byte {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	_ = enc.Encode(root) // a tree of plain nodes written to memory cannot fail
	_ = enc.Close()
	return buf.Bytes()
}

// YAML renders the document as canonical pipeline.yaml: `spec` first, the
// nodes in their order, every other key sorted, consumer-side mappings only.
func (d PipelineDocument) YAML() []byte {
	root := mapping(false, str("spec"), str(pipeline.Spec))
	if len(d.Parameters) > 0 {
		root.Content = append(root.Content, str("parameters"), yamlValue(map[string]any(d.Parameters)))
	}
	nodes := mapping(false)
	for _, node := range d.Nodes {
		n := mapping(false, str("pipe"), str(node.Pipe))
		if len(node.Inputs) > 0 {
			inputs := mapping(false)
			for _, port := range sortedKeys(node.Inputs) {
				sources := node.Inputs[port]
				var from *yaml.Node
				if len(sources) == 1 {
					from = str(sources[0])
				} else {
					from = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
					for _, source := range sources {
						from.Content = append(from.Content, str(source))
					}
				}
				inputs.Content = append(inputs.Content, str(port), mapping(true, str("from"), from))
			}
			n.Content = append(n.Content, str("inputs"), inputs)
		}
		if len(node.Outputs) > 0 {
			outputs := mapping(false)
			for _, port := range sortedKeys(node.Outputs) {
				control := mapping(true)
				if node.Outputs[port].Discard {
					control.Content = append(control.Content, str("discard"), scalar("!!bool", "true"))
				}
				if enabled := node.Outputs[port].Enabled; enabled != nil {
					control.Content = append(control.Content, str("enabled"), scalar("!!bool", strconv.FormatBool(*enabled)))
				}
				outputs.Content = append(outputs.Content, str(port), control)
			}
			n.Content = append(n.Content, str("outputs"), outputs)
		}
		if len(node.Parameters) > 0 {
			n.Content = append(n.Content, str("parameters"), yamlValue(map[string]any(node.Parameters)))
		}
		if len(node.Secrets) > 0 {
			secrets := mapping(false)
			for _, name := range sortedKeys(node.Secrets) {
				secrets.Content = append(secrets.Content, str(name), mapping(true, str("$secret"), str(node.Secrets[name].Secret)))
			}
			n.Content = append(n.Content, str("secrets"), secrets)
		}
		if grants, ok := decodeJSONValue(node.Grants).(map[string]any); ok && len(grants) > 0 {
			n.Content = append(n.Content, str("grants"), yamlValue(grants))
		}
		nodes.Content = append(nodes.Content, str(node.ID), n)
	}
	if len(d.Nodes) == 0 {
		nodes.Style = yaml.FlowStyle
	}
	root.Content = append(root.Content, str("nodes"), nodes)
	if len(d.Outputs) > 0 {
		outputs := mapping(false)
		for _, name := range sortedKeys(d.Outputs) {
			outputs.Content = append(outputs.Content, str(name), mapping(true, str("from"), str(d.Outputs[name])))
		}
		root.Content = append(root.Content, str("outputs"), outputs)
	}
	return encodeYAML(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}})
}

func bindingValue(b pipeline.Binding) any {
	switch b.Kind {
	case pipeline.BindParam:
		return map[string]any{"$param": b.Name}
	case pipeline.BindEnv:
		return map[string]any{"$env": b.Name}
	case pipeline.BindExpr:
		return map[string]any{"$expr": b.Name}
	}
	return b.Value
}

// documentOf is the structured form of a parsed pipeline file. raw is the
// file's content, from which the pipeline's own parameters are taken as
// declared.
func documentOf(f *pipeline.File, raw []byte) *PipelineDocument {
	doc := &PipelineDocument{Nodes: make([]NodeDocument, 0, len(f.Nodes))}
	if len(f.Parameters) > 0 {
		var top struct {
			Parameters map[string]any `yaml:"parameters"`
		}
		_ = yaml.Unmarshal(raw, &top) // the file has just been parsed
		doc.Parameters = top.Parameters
	}
	for _, def := range f.Nodes {
		node := NodeDocument{ID: def.ID, Pipe: def.Pipe}
		for port, sources := range def.Inputs {
			if node.Inputs == nil {
				node.Inputs = map[string][]string{}
			}
			raws := make([]string, 0, len(sources))
			for _, source := range sources {
				raws = append(raws, source.Raw)
			}
			node.Inputs[port] = raws
		}
		for port, control := range def.Outputs {
			if node.Outputs == nil {
				node.Outputs = map[string]OutputControl{}
			}
			out := OutputControl{Discard: control.Discard}
			if control.Disabled {
				disabled := false
				out.Enabled = &disabled
			}
			node.Outputs[port] = out
		}
		for name, binding := range def.Parameters {
			if node.Parameters == nil {
				node.Parameters = map[string]any{}
			}
			node.Parameters[name] = bindingValue(binding)
		}
		for name, ref := range def.Secrets {
			if node.Secrets == nil {
				node.Secrets = map[string]SecretRef{}
			}
			node.Secrets[name] = SecretRef{Secret: ref}
		}
		if !def.Grants.IsZero() {
			node.Grants, _ = json.Marshal(def.Grants)
		}
		doc.Nodes = append(doc.Nodes, node)
	}
	for _, out := range f.Outputs {
		if doc.Outputs == nil {
			doc.Outputs = map[string]string{}
		}
		doc.Outputs[out.Name] = out.From.Raw
	}
	return doc
}

// Validate checks a layout against the OpenFlange layout specification: every
// position has numeric `x` and `y`, and every other key starts with `x-`.
func (l Layout) Validate() error {
	for _, id := range sortedKeys(l.Nodes) {
		position := l.Nodes[id]
		for _, axis := range []string{"x", "y"} {
			switch position[axis].(type) {
			case float64, int64, int, json.Number:
			default:
				return errs.New(errs.Manifest, "layout position of %q needs a numeric `%s`", id, axis).
					WithPath("nodes." + id).WithHint("a position is `{x: <number>, y: <number>}`")
			}
		}
		for _, key := range sortedKeys(position) {
			if key != "x" && key != "y" && !isExtensionKey(key) {
				return errs.New(errs.Manifest, "layout position of %q has the unknown key %q", id, key).
					WithPath("nodes." + id + "." + key).WithHint("tool state goes under keys that start with `x-`")
			}
		}
	}
	for _, key := range sortedKeys(l.Extensions) {
		if !isExtensionKey(key) {
			return errs.New(errs.Manifest, "layout has the unknown key %q", key).
				WithPath(key).WithHint("tool state goes under keys that start with `x-`")
		}
	}
	return nil
}

func isExtensionKey(key string) bool { return len(key) > 2 && key[:2] == "x-" }

// YAML renders the layout as pipeline.layout.yaml: `spec`, the positions
// sorted by id, then the extension keys.
func (l Layout) YAML() []byte {
	root := mapping(false, str("spec"), str(LayoutSpec))
	if len(l.Nodes) > 0 {
		nodes := mapping(false)
		for _, id := range sortedKeys(l.Nodes) {
			position := l.Nodes[id]
			entry := mapping(true, str("x"), yamlValue(position["x"]), str("y"), yamlValue(position["y"]))
			for _, key := range sortedKeys(position) {
				if key != "x" && key != "y" {
					entry.Content = append(entry.Content, str(key), yamlValue(position[key]))
				}
			}
			nodes.Content = append(nodes.Content, str(id), entry)
		}
		root.Content = append(root.Content, str("nodes"), nodes)
	}
	for _, key := range sortedKeys(l.Extensions) {
		root.Content = append(root.Content, str(key), yamlValue(l.Extensions[key]))
	}
	return encodeYAML(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}})
}

// parseLayout reads a stored layout file leniently: a tool tolerates a layout
// that is stale or damaged, so what cannot be read is left out.
func parseLayout(data []byte) *Layout {
	var top map[string]any
	if yaml.Unmarshal(data, &top) != nil {
		return &Layout{}
	}
	layout := &Layout{}
	for key, value := range top {
		switch {
		case key == "nodes":
			nodes, _ := value.(map[string]any)
			for id, position := range nodes {
				if p, ok := position.(map[string]any); ok {
					if layout.Nodes == nil {
						layout.Nodes = map[string]map[string]any{}
					}
					layout.Nodes[id] = p
				}
			}
		case isExtensionKey(key):
			if layout.Extensions == nil {
				layout.Extensions = map[string]any{}
			}
			layout.Extensions[key] = value
		}
	}
	return layout
}

// prune drops the positions of nodes the pipeline no longer has.
func (l *Layout) prune(doc *PipelineDocument) {
	known := map[string]bool{}
	for _, node := range doc.Nodes {
		known[node.ID] = true
	}
	for id := range l.Nodes {
		if !known[id] && !isExternalPortKey(id) {
			delete(l.Nodes, id)
		}
	}
}

func isExternalPortKey(id string) bool {
	return len(id) > 7 && id[:7] == "inputs." || len(id) > 8 && id[:8] == "outputs."
}

func pipelineHash(pipelineYAML, manifest []byte) string {
	return textHash(fmt.Sprintf("%d\x00%s\x00%s", len(pipelineYAML), pipelineYAML, manifest))
}
