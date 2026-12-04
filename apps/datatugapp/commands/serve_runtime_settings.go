package commands

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/incidentstore"
	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-core/pkg/dtconfig"
	"gopkg.in/yaml.v3"
)

type serveRuntimeSettings struct {
	Server struct {
		IncidentStores              []incidentstore.ConfiguredStore          `yaml:"incidentStores"`
		EvidenceDir                 string                                   `yaml:"evidenceDir"`
		SnapshotByteCap             int                                      `yaml:"snapshotByteCap"`
		SnapshotRetention           time.Duration                            `yaml:"snapshotRetention"`
		SnapshotPolicies            map[string]api.SnapshotProjectPolicy     `yaml:"snapshotPolicies"`
		EnvironmentMetadataPolicies map[string]api.EnvironmentMetadataPolicy `yaml:"environmentMetadataPolicies"`
		EnvironmentPrivateDir       string                                   `yaml:"environmentPrivateDir"`
		EnvironmentAuthorityID      string                                   `yaml:"environmentAuthorityId"`
		UIHost                      string                                   `yaml:"uiHost"`
		// AllowPipes is the operator's allow-list of pipes (pkg/pipeallow).
		// It is read from this file only, the settings of the person who
		// runs the server: never from a file of a project.
		AllowPipes yaml.Node `yaml:"allowPipes"`
	} `yaml:"server"`
}

func loadServeRuntimeSettings() (serveRuntimeSettings, error) {
	var settings serveRuntimeSettings
	data, err := os.ReadFile(dtconfig.GetConfigFilePath())
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if err := decodeServeRuntimeSettings(data, &settings); err != nil {
		return settings, err
	}
	return settings, nil
}

func decodeServeRuntimeSettings(data []byte, settings *serveRuntimeSettings) error {
	return yaml.Unmarshal(data, settings)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func firstNonZero(values ...int) int {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func firstNonZeroDuration(values ...time.Duration) time.Duration {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

// serveAllowedPipes is the operator's allow-list of pipes: the values of
// --allow-pipes, which apply to every served project, joined with
// `server.allowPipes` of the settings file. Entries only add, so the two
// sources are a union. A bad entry is an error that names its source.
func serveAllowedPipes(flagValues []string, settings *serveRuntimeSettings) (pipeallow.Config, error) {
	config, err := pipeallow.Settings(&settings.Server.AllowPipes, dtconfig.GetConfigFilePath())
	if err != nil {
		return pipeallow.Config{}, err
	}
	var fromFlag []pipeallow.Entry
	for _, value := range flagValues {
		entries, err := pipeallow.Parse(value, "--"+pipeallow.FlagName)
		if err != nil {
			return pipeallow.Config{}, fmt.Errorf("--%s: %w", pipeallow.FlagName, err)
		}
		fromFlag = append(fromFlag, entries...)
	}
	config.All = append(fromFlag, config.All...)
	return config, nil
}

// allowedPipesNotice tells the person who starts the server which pipes may
// run with permissions, each entry with its scope and where it was given.
func allowedPipesNotice(config pipeallow.Config, served map[string]string) serveNotice {
	lines := config.Describe(served)
	if len(lines) == 0 {
		return serveNotice{text: "no pipes are allowed to run with permissions: a pipe that starts a process or reaches the network does not run over HTTP (allow with --" +
			pipeallow.FlagName + " or server.allowPipes in " + dtconfig.GetConfigFilePath() + ")"}
	}
	return serveNotice{warn: true, text: "--" + pipeallow.FlagName + ": these pipes are not sandboxed: a process they start runs as the user who runs this server, with all of that user's authority " +
		"(files, network, other processes); their manifests only say what they ask for, and no variable or secret of this server is passed to them. An entry narrowed to a path trusts whatever is at that path:\n    " +
		strings.Join(lines, "\n    ")}
}
