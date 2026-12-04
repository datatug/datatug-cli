package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-core/pkg/dtconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The allow-list of a server is the flag joined with the settings file of
// the person who runs it, and nothing a project carries.
func TestServeAllowedPipesComeFromTheFlagAndTheUserSettingsOnly(t *testing.T) {
	project := cov100eProject(t)
	// A cloned project that tries to allow its own scripts, in every place a
	// settings loader could plausibly look: none of them is read.
	for _, name := range []string{".datatug.yaml", "datatug.yaml", "datatug-project.json.yaml", filepath.Join(".datatug", "settings.yaml")} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(project, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(project, name), []byte("server:\n  allowPipes:\n    all:\n      entries: [python, executable, http]\n"), 0o600))
	}
	home := cov100eHome(t, "")
	settingsFile := filepath.Join(home, dtconfig.ConfigFileName)
	serve := func(t *testing.T, flagValues ...string) (*cov100eServeCall, error) {
		t.Helper()
		call, _ := cov100eSeams(t, nil)
		cmd := serveCommandArgs()
		require.NoError(t, cmd.Flags().Set(serveProjectFlag, project))
		for _, value := range flagValues {
			require.NoError(t, cmd.Flags().Set(pipeallow.FlagName, value))
		}
		t.Chdir(project) // even started inside the project
		return call, serveCommandAction(cmd, nil)
	}

	call, err := serve(t)
	require.NoError(t, err)
	assert.Empty(t, call.caps.AllowPipes.All, "the default allows nothing, whatever the project says")
	assert.Empty(t, call.caps.AllowPipes.Projects)
	assert.Empty(t, call.caps.AllowPipes.For("p1", project).Entries)

	// The flag: repeatable and comma-separated, for every served project.
	call, err = serve(t, "r,python:pipes/score/score.py", "node")
	require.NoError(t, err)
	assert.Equal(t, []string{"r", "python:pipes/score/score.py", "node"}, call.caps.AllowPipes.For("p1", project).Strings())
	assert.Equal(t, "--allow-pipes", call.caps.AllowPipes.All[0].Source)

	// The settings file: both scopes; joined with the flag (entries only add).
	require.NoError(t, os.WriteFile(settingsFile, []byte("server:\n  allowPipes:\n    all:\n      entries: [executable]\n    projects:\n      - path: "+project+
		"\n        entries: [\"python:pipes/a\"]\n      - path: "+t.TempDir()+"\n        entries: [http]\n"), 0o600))
	call, err = serve(t, "r")
	require.NoError(t, err)
	assert.Equal(t, []string{"r", "executable", "python:pipes/a"}, call.caps.AllowPipes.For("p1", project).Strings())
	assert.Equal(t, []string{"r", "executable"}, call.caps.AllowPipes.For("p1", t.TempDir()).Strings(), "a project scope is that project's only")
	assert.Equal(t, settingsFile+":4", call.caps.AllowPipes.All[1].Source)

	// A bad entry stops the server before it listens, naming where it is.
	_, err = serve(t, "ruby")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `--allow-pipes: "ruby": unknown runtime "ruby"`)
	_, err = serve(t, "python:../outside")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the path leaves the project")
	require.NoError(t, os.WriteFile(settingsFile, []byte("server:\n  allowPipes:\n    all:\n      entries:\n        - r\n        - python:/etc/x.py\n"), 0o600))
	call, err = serve(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), settingsFile+":6: server.allowPipes: ")
	assert.Contains(t, err.Error(), "must be relative to the root of the project")
	assert.Nil(t, call.paths, "nothing was served")
	var exit *exitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, exitCodeUsage, exit.code)
}

func TestAllowedPipesNoticeAndConfigCommand(t *testing.T) {
	home := cov100eHome(t, "")
	settingsFile := filepath.Join(home, dtconfig.ConfigFileName)
	none := allowedPipesNotice(pipeallow.Config{}, nil)
	assert.False(t, none.warn)
	assert.Contains(t, none.text, "no pipes are allowed to run with permissions")
	assert.Contains(t, none.text, settingsFile)

	project := t.TempDir()
	require.NoError(t, os.WriteFile(settingsFile, []byte("projects:\n  - id: shop\n    path: "+project+"\nserver:\n  allowPipes:\n    all:\n      entries: [r]\n    projects:\n      - path: "+project+
		"\n        entries: [\"python:pipes/a\"]\n      - path: /nowhere/else\n        entries: [http]\n"), 0o600))
	settings, err := loadServeRuntimeSettings()
	require.NoError(t, err)
	allowed, err := serveAllowedPipes([]string{"node"}, &settings)
	require.NoError(t, err)
	notice := allowedPipesNotice(allowed, map[string]string{"shop": project})
	assert.True(t, notice.warn)
	assert.Equal(t, "--allow-pipes: these pipes are not sandboxed: a process they start runs as the user who runs this server, with all of that user's authority "+
		"(files, network, other processes); their manifests only say what they ask for, and no variable or secret of this server is passed to them. An entry narrowed to a path trusts whatever is at that path:\n"+
		"    node (all projects; --allow-pipes)\n"+
		"    r (all projects; "+settingsFile+":7)\n"+
		"    python:pipes/a (project "+project+" only; "+settingsFile+":10)\n"+
		"    http (project /nowhere/else only; "+settingsFile+":12; applies to no served project)", notice.text)

	run := func() (string, error) {
		var out bytes.Buffer
		cmd := configCommand()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"allowed-pipes"})
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run()
	require.NoError(t, err)
	assert.Equal(t, "r (all projects; "+settingsFile+":7)\n"+
		"python:pipes/a (project "+project+" only; "+settingsFile+":10)\n"+
		"http (project /nowhere/else only; "+settingsFile+":12; applies to no served project)\n", out)

	require.NoError(t, os.WriteFile(settingsFile, []byte("server:\n  allowPipes:\n    everyone: {}\n"), 0o600))
	_, err = run()
	require.Error(t, err)
	assert.Contains(t, err.Error(), settingsFile+":3: server.allowPipes: unknown key \"everyone\"")
	require.NoError(t, os.WriteFile(settingsFile, []byte("server: {uiHost: x}\n"), 0o600))
	out, err = run()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "no pipes are allowed in "+settingsFile), out)
	require.NoError(t, os.WriteFile(settingsFile, []byte("server: [unclosed"), 0o600))
	_, err = run()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read "+settingsFile)
	assert.Empty(t, configuredProjects().Projects)
}
