package commands

import (
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"os"
	"path/filepath"
	"strings"

	"github.com/datatug/datatug-cli/pkg/dbcopy"
	"github.com/spf13/cobra"
)

// Last-used chat options are local UI preferences, not project configuration.
// In particular, API keys are never persisted here.
type lastChatOptions struct {
	Project       string   `json:"project,omitempty"`
	Env           string   `json:"env,omitempty"`
	Database      string   `json:"database,omitempty"`
	AI            string   `json:"ai,omitempty"`
	Model         string   `json:"model,omitempty"`
	BaseURL       string   `json:"base_url,omitempty"`
	Thinking      string   `json:"thinking,omitempty"`
	As            string   `json:"as,omitempty"`
	Roles         []string `json:"roles,omitempty"`
	Groups        []string `json:"groups,omitempty"`
	CloudModel    string   `json:"cloud_model,omitempty"`
	CloudProject  string   `json:"cloud_project,omitempty"`
	CloudIdentity string   `json:"cloud_identity,omitempty"`
	CloudScope    string   `json:"cloud_scope,omitempty"`
	CloudAPI      string   `json:"cloud_api,omitempty"`
}

// lastChatOptionsPath is a seam so tests never touch the real user config
// directory. Always defaultLastChatOptionsPath in production.
var lastChatOptionsPath = defaultLastChatOptionsPath

func defaultLastChatOptionsPath() (string, error) {
	if dir := os.Getenv("DATATUG_CHAT_PREFERENCES_DIR"); dir != "" {
		return filepath.Join(dir, "chat-last.json"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "datatug", "chat-last.json"), nil
}

// lastChatTempFile is the subset of *os.File saveLastChatOptions writes through.
type lastChatTempFile interface {
	Name() string
	Write([]byte) (int, error)
	Sync() error
	Close() error
}

// Seams over the marshal and temp-file calls saveLastChatOptions makes, so
// tests can drive their failure branches (a real temp file in a directory that
// was just created essentially never fails a Write/Sync/Close). Always
// json.MarshalIndent and os.CreateTemp in production.
var (
	lastChatMarshal    = json.MarshalIndent
	lastChatCreateTemp = func(dir string) (lastChatTempFile, error) {
		f, err := os.CreateTemp(dir, ".chat-last-*")
		if err != nil {
			return nil, err
		}
		return f, nil
	}
)

func applyLastChatOptions(cmd *cobra.Command, options *chatOptions) error {
	path, err := lastChatOptionsPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved lastChatOptions
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	flags := cmd.Flags()
	explicitCloud := flags.Changed("model") && options.model == "cloud"
	// A remembered directory may have been moved or deleted. Keep the other
	// preferences, but resolve the current project's environment and database
	// independently. A bare name may be a registered project ID.
	if filepath.IsAbs(saved.Project) || strings.Contains(saved.Project, string(filepath.Separator)) {
		info, statErr := os.Stat(saved.Project)
		if statErr != nil || !info.IsDir() {
			if !flags.Changed("project") {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: saved chat project %q is unavailable; trying the current directory instead.\n", saved.Project)
			}
			saved.Project = ""
			saved.Env = ""
			saved.Database = ""
		}
	}
	if !flags.Changed("project") && saved.Project != "" {
		options.project = saved.Project
	}
	if !flags.Changed("env") && saved.Env != "" {
		options.env = saved.Env
	}
	if !flags.Changed("database") &&
		(!flags.Changed("project") || options.project == saved.Project) &&
		(!flags.Changed("env") || options.env == saved.Env) {
		// A file an older version wrote holds whatever was typed, a source string with
		// its password included: only a plain name is applied, and the next start
		// overwrites the rest.
		options.database = rememberedDatabase(saved.Database)
	}
	sameAI := !flags.Changed("ai") || options.ai == saved.AI
	if !flags.Changed("ai") && !explicitCloud {
		options.ai = saved.AI
	}
	// Mark model overrides as changed so an AI profile does not replace one
	// that was explicitly chosen in the previous invocation.
	for _, field := range []struct{ flag, value string }{
		{"model", saved.Model},
		{"base-url", saved.BaseURL},
		{"thinking", saved.Thinking},
	} {
		if explicitCloud && field.flag == "base-url" {
			continue // a remembered BYOK endpoint is never a cloud bearer destination
		}
		if sameAI && field.value != "" && !flags.Changed(field.flag) {
			if err := flags.Set(field.flag, field.value); err != nil {
				return err
			}
			switch field.flag {
			case "model":
				options.model = field.value
				options.modelRemembered = true
			case "base-url":
				options.baseURL = field.value
			case "thinking":
				options.thinking = field.value
			}
		}
	}
	if !flags.Changed("as") {
		options.as = saved.As
	}
	if !flags.Changed("role") {
		options.roles = append([]string(nil), saved.Roles...)
	}
	if !flags.Changed("group") {
		options.groups = append([]string(nil), saved.Groups...)
	}
	if saved.CloudIdentity != "" {
		if !flags.Changed("cloud-model") {
			options.cloudModel = saved.CloudModel
		}
		if !flags.Changed("cloud-project") {
			options.cloudProject = saved.CloudProject
		}
		options.cloudIdentity, options.cloudScope, options.cloudAPI = saved.CloudIdentity, saved.CloudScope, saved.CloudAPI
	}
	return nil
}

// rememberedDatabase is the --database value that is written to the user's
// config directory, and the one read back from it: a plain catalog ID, or
// nothing. A source string can be typed where a catalog ID belongs, and a file in
// the config directory must not hold a password.
func rememberedDatabase(database string) string {
	if !dbcopy.IsPlainSourceID(database) {
		return ""
	}
	return database
}

func saveLastChatOptions(cmd *cobra.Command, options chatOptions) error {
	path, err := lastChatOptionsPath()
	if err != nil {
		return err
	}
	saved := lastChatOptions{
		Project: options.project, Env: options.env, Database: rememberedDatabase(options.database),
		AI: options.ai, As: options.as,
		Roles: append([]string(nil), options.roles...), Groups: append([]string(nil), options.groups...),
	}
	if cmd.Flags().Changed("model") {
		saved.Model = options.model
	}
	if cmd.Flags().Changed("base-url") {
		saved.BaseURL = options.baseURL
	}
	if cmd.Flags().Changed("thinking") {
		saved.Thinking = options.thinking
	}
	if options.model == "cloud" {
		saved.CloudModel, saved.CloudProject = options.cloudModel, options.cloudProject
		saved.CloudIdentity, saved.CloudScope = options.cloudIdentity, options.cloudScope
		saved.CloudAPI = options.cloudAPI
	}
	data, err := lastChatMarshal(saved, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temp, err := lastChatCreateTemp(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.Write(append(data, '\n')); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}
