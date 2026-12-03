package pipeallow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestParse(t *testing.T) {
	entries, err := Parse("r, python:pipes/score/../score/score.py,executable:./tools/fetch", "--allow-pipes")
	require.NoError(t, err)
	assert.Equal(t, []Entry{
		{Runtime: "r", Source: "--allow-pipes"},
		{Runtime: "python", Path: "pipes/score/score.py", Source: "--allow-pipes"},
		{Runtime: "executable", Path: "tools/fetch", Source: "--allow-pipes"},
	}, entries)
	assert.Equal(t, "r", entries[0].String())
	assert.Equal(t, "python:pipes/score/score.py", entries[1].String())
	assert.Equal(t, []string{"executable", "http", "node", "python", "r"}, Runtimes())

	for value, reason := range map[string]string{
		"":                       "empty entry",
		"r,,python":              "empty entry",
		"ruby":                   `unknown runtime "ruby"; the runtimes are executable, http, node, python, r`,
		"starlark":               "unknown runtime",
		"subprocess":             "unknown runtime",
		"python:":                "the path after the colon is empty",
		"python:../other/x.py":   "the path leaves the project",
		"python:pipes/../../x":   "the path leaves the project",
		"python:..":              "the path leaves the project",
		"python:.":               "the path leaves the project",
		"python:/etc/x.py":       "must be relative to the root of the project",
		`python:C:\x.py`:         "patterns and backslashes are not supported",
		"python:C:/x.py":         "must be relative to the root of the project",
		"python:pipes/*":         "patterns and backslashes are not supported",
		"python:pipes/[ab]/x.py": "patterns and backslashes are not supported",
		"python:pipes/?.py":      "patterns and backslashes are not supported",
	} {
		_, err := Parse(value, "test")
		require.Error(t, err, value)
		assert.Contains(t, err.Error(), reason, value)
	}
}

func TestAllows(t *testing.T) {
	var none *List
	assert.False(t, none.Allows("python", "pipes/a", "pipes/a/a.py"))
	assert.Empty(t, none.Strings())
	assert.False(t, (&List{}).Allows("python", "pipes/a", "pipes/a/a.py"), "the default allows nothing")

	narrowed := &List{Entries: []Entry{{Runtime: "python", Path: "pipes/a"}, {Runtime: "r", Path: "pipes/b/b.R"}}}
	assert.True(t, narrowed.Allows("python", "pipes/a", "pipes/a/a.py"), "by its folder")
	assert.True(t, narrowed.Allows("r", "pipes/b", "pipes/b/b.R"), "by its script")
	assert.False(t, narrowed.Allows("python", "pipes/b", "pipes/b/b.py"), "another pipe of the runtime")
	assert.False(t, narrowed.Allows("node", "pipes/a", "pipes/a/a.py"), "the same path under another runtime")
	assert.False(t, narrowed.Allows("r", "pipes/b", ""), "a pipe without a script is not matched by a script entry")
	assert.False(t, narrowed.Allows("python", "", ""), "a pipe outside the project needs a broad entry")
	assert.False(t, narrowed.Allows("python", "pipes/a/sub", "pipes/a/sub/x.py"), "no prefix matching")
	assert.Equal(t, []string{"python:pipes/a", "r:pipes/b/b.R"}, narrowed.Strings())

	// Entries only add: a broad entry covers what a narrowed one names and more.
	both := &List{Entries: []Entry{{Runtime: "python", Path: "pipes/a"}, {Runtime: "python"}}}
	assert.True(t, both.Allows("python", "pipes/b", "pipes/b/b.py"))
	assert.True(t, both.Allows("python", "", ""))
	assert.False(t, both.Allows("http", "pipes/remote", ""), "http needs its own entry")

	assert.Equal(t, "python:pipes/a", Suggest("python", "pipes/a"))
	assert.Equal(t, "http", Suggest("http", ""))
	assert.Equal(t, "python", RuntimeOf("script", "python"))
	assert.Equal(t, "executable", RuntimeOf("executable", ""))
	assert.Equal(t, "script", RuntimeOf("script", ""))
}

func TestConfigScopes(t *testing.T) {
	shop := t.TempDir()
	link := filepath.Join(t.TempDir(), "shop-link")
	require.NoError(t, os.Symlink(shop, link))
	other := t.TempDir()
	assert.NotNil(t, Config{}.For("p", other))
	assert.Empty(t, Config{}.Describe(nil))

	config := Config{
		All: []Entry{{Runtime: "r", Source: "--allow-pipes"}},
		Projects: []ProjectScope{
			{Path: shop, Entries: []Entry{{Runtime: "python", Path: "pipes/a", Source: "settings.yaml:4"}}},
			{Path: shop, ID: "shop", Entries: []Entry{{Runtime: "node", Source: "settings.yaml:7"}}},
			{Path: filepath.Join(other, "gone"), Entries: []Entry{{Runtime: "http", Source: "settings.yaml:9"}}},
		},
	}
	assert.Equal(t, []string{"r", "python:pipes/a", "node"}, config.For("shop", shop).Strings())
	scopes := []string{}
	for _, entry := range config.For("shop", shop).Entries {
		scopes = append(scopes, entry.Scope+" "+entry.Source)
	}
	assert.Equal(t, []string{"all --allow-pipes", "project settings.yaml:4", "project settings.yaml:7"}, scopes)
	assert.Empty(t, config.All[0].Scope, "a Config holds no scope on its entries")
	assert.Equal(t, []string{"r", "python:pipes/a", "node"}, config.For("shop", link).Strings(), "the folder is compared with its links resolved")
	// A project states its own id: a clone that claims the id of another gets nothing of it.
	assert.Equal(t, []string{"r"}, config.For("shop", other).Strings())
	assert.Equal(t, []string{"r", "python:pipes/a"}, config.For("renamed", shop).Strings(), "a scope with an id needs the id as well")
	assert.Equal(t, []string{"r"}, config.For("shop", "").Strings())
	assert.Len(t, config.All, 1, "For does not grow the shared entries")

	assert.Equal(t, []string{
		"r (all projects; --allow-pipes)",
		"python:pipes/a (project " + shop + " only; settings.yaml:4)",
		"node (project " + shop + " only; settings.yaml:7)",
		"http (project " + filepath.Join(other, "gone") + " only; settings.yaml:9; applies to no served project)",
	}, config.Describe(map[string]string{"shop": shop}))
}

func settingsOf(t *testing.T, text string) (Config, error) {
	t.Helper()
	var file struct {
		Server struct {
			AllowPipes yaml.Node `yaml:"allowPipes"`
		} `yaml:"server"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(text), &file))
	return Settings(&file.Server.AllowPipes, "/home/me/.datatug.yaml")
}

func TestSettings(t *testing.T) {
	config, err := Settings(nil, "x")
	require.NoError(t, err)
	assert.Empty(t, config.All)
	config, err = settingsOf(t, "server: {uiHost: x}\n")
	require.NoError(t, err)
	assert.Empty(t, config.All)

	config, err = settingsOf(t, `server:
  allowPipes:
    all:
      entries:
        - r
        - "python:pipes/score/score.py, node"
    projects:
      - path: /home/me/projects/shop
        id: shop
        entries: ["executable:tools/fetch"]
      - path: /home/me/projects/blog
`)
	require.NoError(t, err)
	assert.Equal(t, []Entry{
		{Runtime: "r", Source: "/home/me/.datatug.yaml:5"},
		{Runtime: "python", Path: "pipes/score/score.py", Source: "/home/me/.datatug.yaml:6"},
		{Runtime: "node", Source: "/home/me/.datatug.yaml:6"},
	}, config.All)
	assert.Equal(t, []ProjectScope{
		{Path: "/home/me/projects/shop", ID: "shop", Entries: []Entry{{Runtime: "executable", Path: "tools/fetch", Source: "/home/me/.datatug.yaml:10"}}},
		{Path: "/home/me/projects/blog"},
	}, config.Projects)

	for text, want := range map[string]string{
		"server:\n  allowPipes: [r]\n":                                                      "/home/me/.datatug.yaml:2: server.allowPipes: expected the keys `all` and `projects`",
		"server:\n  allowPipes:\n    everything: [r]\n":                                     "/home/me/.datatug.yaml:3: server.allowPipes: unknown key \"everything\"; the keys are `all` and `projects`",
		"server:\n  allowPipes:\n    all: [r]\n":                                            ":3: server.allowPipes: `all` holds `entries`",
		"server:\n  allowPipes:\n    all:\n      approvals: []\n":                           ":4: server.allowPipes: unknown key \"approvals\" under `all`",
		"server:\n  allowPipes:\n    all:\n      entries: r\n":                              ":4: server.allowPipes: `entries` is a list of entries",
		"server:\n  allowPipes:\n    all:\n      entries:\n        - r\n        - ruby\n":   ":6: server.allowPipes: \"ruby\": unknown runtime \"ruby\"",
		"server:\n  allowPipes:\n    all:\n      entries:\n        - {r: 1}\n":              ":5: server.allowPipes: an entry is a text",
		"server:\n  allowPipes:\n    all:\n      entries:\n        - python:../x\n":         ":5: server.allowPipes: \"python:../x\": the path leaves the project",
		"server:\n  allowPipes:\n    projects: {shop: [r]}\n":                               ":3: server.allowPipes: `projects` is a list of {path, id, entries}",
		"server:\n  allowPipes:\n    projects:\n      - shop\n":                             ":4: server.allowPipes: a project is {path, id, entries}",
		"server:\n  allowPipes:\n    projects:\n      - id: shop\n        entries: [r]\n":   ":4: server.allowPipes: a project needs `path`, the absolute folder of the project",
		"server:\n  allowPipes:\n    projects:\n      - path: shop\n":                       ":4: server.allowPipes: a project needs `path`",
		"server:\n  allowPipes:\n    projects:\n      - path: /p\n        name: x\n":        ":5: server.allowPipes: unknown key \"name\" of a project",
		"server:\n  allowPipes:\n    projects:\n      - path: /p\n        entries: [bad]\n": ":5: server.allowPipes: \"bad\": unknown runtime",
	} {
		_, err := settingsOf(t, text)
		require.Error(t, err, text)
		assert.Contains(t, err.Error(), want, text)
	}
}
