package pipelines

import (
	"encoding/json"
	"testing"

	"github.com/openflange/openflange-go/pipeline"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fullPipeline = `spec: openflange.org/pipeline/v0.1
parameters:
  character:
    default: '*'
    type: string
nodes:
  both:
    pipe: std:merge
    inputs:
      in: {from: [inputs.a, inputs.b]}
  mask:
    pipe: ../../pipes/mask-email
    inputs:
      email: {from: both.outputs.out}
    outputs:
      email: {discard: true}
      rejected: {enabled: false}
    parameters:
      character: {$param: character}
      flags: [1, 2.5, true, null, {deep: {}}]
      home: {$env: HOME}
      size: {$expr: 'params["n"] + 1'}
    secrets:
      token: {$secret: API_TOKEN}
    grants:
      network: ['example.com:443']
outputs:
  all: {from: both.outputs.out}
`

func TestDocumentRoundTripsThroughCanonicalYAML(t *testing.T) {
	parsed, err := pipeline.Parse([]byte(fullPipeline), "pipeline.yaml")
	require.NotNil(t, parsed, "%v", err)
	doc := documentOf(parsed, []byte(fullPipeline))
	assert.Equal(t, map[string]any{"character": map[string]any{"default": "*", "type": "string"}}, doc.Parameters)
	mask := doc.Nodes[1]
	assert.Equal(t, map[string]any{"$param": "character"}, mask.Parameters["character"])
	assert.Equal(t, map[string]any{"$env": "HOME"}, mask.Parameters["home"])
	assert.Equal(t, map[string]any{"$expr": `params["n"] + 1`}, mask.Parameters["size"])
	assert.Equal(t, SecretRef{Secret: "API_TOKEN"}, mask.Secrets["token"])
	assert.True(t, mask.Outputs["email"].Discard)
	assert.False(t, *mask.Outputs["rejected"].Enabled)
	assert.Equal(t, []string{"inputs.a", "inputs.b"}, doc.Nodes[0].Inputs["in"])
	assert.JSONEq(t, `{"network":["example.com:443"]}`, string(mask.Grants))

	// Through JSON, as the API carries it, and back to YAML: the same text, twice.
	wire, err := json.Marshal(doc)
	require.NoError(t, err)
	var received PipelineDocument
	require.NoError(t, json.Unmarshal(wire, &received))
	first := received.YAML()
	reparsed, err := pipeline.Parse(first, "pipeline.yaml")
	require.NotNil(t, reparsed, "%v\n%s", err, first)
	second := documentOf(reparsed, first).YAML()
	assert.Equal(t, string(first), string(second))
	assert.Equal(t, fullPipeline, string(second))

	enabled := true
	empty := PipelineDocument{Nodes: []NodeDocument{}}
	assert.Equal(t, "spec: openflange.org/pipeline/v0.1\nnodes: {}\n", string(empty.YAML()))
	on := PipelineDocument{Nodes: []NodeDocument{{ID: "a", Pipe: "std:stdin", Outputs: map[string]OutputControl{"out": {Enabled: &enabled}}}}}
	assert.Contains(t, string(on.YAML()), "out: {enabled: true}")
}

func TestYAMLValues(t *testing.T) {
	type odd struct {
		A int `json:"a"`
	}
	root := yamlValue(map[string]any{"big": json.Number("123456789012345678901234567890"), "n": json.Number("7"), "i": int64(3), "f": 2.5,
		"s": "yes", "empty": map[string]any{}, "go": odd{A: 1}, "none": nil, "list": []any{}})
	out := string(encodeYAML(root))
	assert.Equal(t, "big: 123456789012345678901234567890\nempty: {}\nf: 2.5\ngo:\n  a: 1\ni: 3\nlist: []\nn: 7\nnone: null\ns: yes\n", out)
	assert.Nil(t, decodeJSONValue([]byte("{")))
}

func TestLayout(t *testing.T) {
	layout := Layout{Nodes: map[string]map[string]any{"b": {"x": json.Number("1"), "y": int64(2), "x-note": "n"}, "a": {"x": 1, "y": 2.5}},
		Extensions: map[string]any{"x-zoom": 2}}
	require.NoError(t, layout.Validate())
	text := layout.YAML()
	assert.Equal(t, "spec: openflange.org/layout/v0.1\nnodes:\n  a: {x: 1, y: 2.5}\n  b: {x: 1, y: 2, x-note: n}\nx-zoom: 2\n", string(text))
	back := parseLayout(text)
	assert.Equal(t, map[string]any{"x": 1, "y": 2.5}, back.Nodes["a"])
	assert.Equal(t, 2, back.Extensions["x-zoom"])
	assert.Equal(t, "spec: openflange.org/layout/v0.1\n", string(Layout{}.YAML()))

	assert.Equal(t, &Layout{}, parseLayout([]byte("nodes: [")))
	lenient := parseLayout([]byte("spec: x\nnodes: {a: 1, b: {x: 1, y: 2}}\nother: 1\n"))
	assert.Equal(t, map[string]map[string]any{"b": {"x": 1, "y": 2}}, lenient.Nodes)
	assert.Nil(t, lenient.Extensions)

	assert.Error(t, Layout{Nodes: map[string]map[string]any{"a": {"x": 1}}}.Validate())
	assert.False(t, isExtensionKey("x-"))
	assert.True(t, isExternalPortKey("inputs.a"))
	assert.False(t, isExternalPortKey("inputs."))
	assert.False(t, isExternalPortKey("outputs."))
}
