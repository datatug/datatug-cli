// Package pipeallow is the operator's allow-list of pipes that may run with
// permissions on a host that takes runs from other programs (`datatug serve
// --allow-pipes`, `server.allowPipes` of the user's settings file).
//
// The list says WHAT may run, not which abstract permission is given: an
// allowed pipe gets exactly the permissions its own manifest declares and
// nothing more. A pipe that needs a permission and is not on the list does
// not run. The list is a decision of the person who operates the machine: it
// is never read from the files of a project.
package pipeallow

import (
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/openflange/openflange-go/manifest"
	"gopkg.in/yaml.v3"
)

// FlagName is the flag of `datatug serve` that fills the list.
const FlagName = "allow-pipes"

// Entry allows the pipes of one runtime, or one pipe or script of it.
type Entry struct {
	// Runtime is the language of a script implementation (`python`, `r`,
	// `node`: the interpreters of the OpenFlange manifest) or the
	// implementation type `executable` or `http`.
	Runtime string
	// Path, when set, narrows the entry to one pipe folder or one script
	// file, relative to the root of the project, slash-separated and clean.
	Path string
	// Source says where the entry was given, for people: the flag, or a
	// settings file and line.
	Source string
	// Scope is ScopeAll or ScopeProject in the list in force for a project
	// (Config.For); empty in a Config.
	Scope string
}

// The scopes of an entry in the list in force for one project.
const (
	// ScopeAll is an entry for every project the host serves: the flag, or
	// `all` of the settings file.
	ScopeAll = "all"
	// ScopeProject is an entry of `projects[]` of the settings file whose
	// folder is that of the project.
	ScopeProject = "project"
)

// String is the entry in the syntax it is given in.
func (e Entry) String() string {
	if e.Path == "" {
		return e.Runtime
	}
	return e.Runtime + ":" + e.Path
}

// Runtimes lists the runtimes an entry may name, sorted. They are the script
// interpreters of the OpenFlange manifest and the two implementation types
// that leave the process. Everything else (builtins, expressions, Starlark,
// composites) runs inside the host and needs no entry.
func Runtimes() []string {
	out := []string{manifest.ImplExecutable, manifest.ImplHTTP}
	for language := range manifest.ScriptInterpreters {
		out = append(out, language)
	}
	sort.Strings(out)
	return out
}

// RuntimeOf is the runtime of a pipe: the language of a script, else the
// type of its implementation.
func RuntimeOf(implementationType, language string) string {
	if implementationType == manifest.ImplScript && language != "" {
		return language
	}
	return implementationType
}

// Parse reads one value of the flag or of a settings list: entries separated
// by commas, each `<runtime>` or `<runtime>:<path>`. source is recorded on
// every entry.
func Parse(value, source string) ([]Entry, error) {
	var entries []Entry
	for _, text := range strings.Split(value, ",") {
		text = strings.TrimSpace(text)
		if text == "" {
			return nil, fmt.Errorf("%q has an empty entry; an entry is <runtime> or <runtime>:<path>", value)
		}
		runtime, target, narrowed := strings.Cut(text, ":")
		known := false
		for _, name := range Runtimes() {
			known = known || name == runtime
		}
		if !known {
			return nil, fmt.Errorf("%q: unknown runtime %q; the runtimes are %s", text, runtime, strings.Join(Runtimes(), ", "))
		}
		entry := Entry{Runtime: runtime, Source: source}
		if narrowed {
			clean, err := cleanPath(target)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", text, err)
			}
			entry.Path = clean
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// cleanPath checks and cleans the path of a narrowed entry.
func cleanPath(target string) (string, error) {
	switch {
	case target == "":
		return "", fmt.Errorf("the path after the colon is empty")
	case strings.ContainsAny(target, "*?[\\"):
		return "", fmt.Errorf("patterns and backslashes are not supported; name one pipe folder or one script file")
	case strings.HasPrefix(target, "/") || (len(target) > 1 && target[1] == ':'):
		return "", fmt.Errorf("the path must be relative to the root of the project")
	}
	clean := path.Clean(target)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("the path leaves the project")
	}
	return clean, nil
}

// List is the allow-list in force for one project. The zero value allows
// nothing.
type List struct {
	Entries []Entry
}

// Allows reports whether a pipe may run with the permissions it declares:
// runtime is its runtime, dir its folder and script its script file (empty
// when it has none), both relative to the project root. Entries only add: a
// pipe is allowed when any entry names its runtime, broadly or narrowed to
// its folder or its script. A pipe outside the project has no dir and is
// allowed by a broad entry only.
func (l *List) Allows(runtime, dir, script string) bool {
	if l == nil {
		return false
	}
	for _, entry := range l.Entries {
		if entry.Runtime != runtime {
			continue
		}
		if entry.Path == "" || (dir != "" && entry.Path == dir) || (script != "" && entry.Path == script) {
			return true
		}
	}
	return false
}

// Suggest is the narrowest entry that would allow a pipe.
func Suggest(runtime, dir string) string {
	return Entry{Runtime: runtime, Path: dir}.String()
}

// Strings lists the entries in their syntax.
func (l *List) Strings() []string {
	out := []string{}
	if l != nil {
		for _, entry := range l.Entries {
			out = append(out, entry.String())
		}
	}
	return out
}

// Config is what an operator configured: entries for every project the host
// serves, and entries for single projects.
type Config struct {
	All      []Entry
	Projects []ProjectScope
}

// ProjectScope holds entries that apply to one project only. The project is
// named by the folder it lies in, which the operator chose, and optionally
// by its id as well: the id alone would not do, because a project states its
// own id and a cloned project could state the id of another.
type ProjectScope struct {
	// Path is the absolute folder of the project. It is compared after
	// symbolic links are resolved. A project that moves no longer matches:
	// its entries stop applying until the operator updates the path.
	Path string
	// ID, when set, must be the id of the project as well.
	ID      string
	Entries []Entry
}

// canonical is a folder with its symbolic links resolved, where it exists.
func canonical(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

// matches reports whether the scope is that of the project id in dir.
func (p ProjectScope) matches(id, dir string) bool {
	return dir != "" && canonical(p.Path) == canonical(dir) && (p.ID == "" || p.ID == id)
}

// For is the list in force for the project id that lies in dir: the entries
// for all projects, then its own. It is never nil.
func (c Config) For(id, dir string) *List {
	list := &List{Entries: []Entry{}}
	for _, entry := range c.All {
		entry.Scope = ScopeAll
		list.Entries = append(list.Entries, entry)
	}
	for _, scope := range c.Projects {
		if scope.matches(id, dir) {
			for _, entry := range scope.Entries {
				entry.Scope = ScopeProject
				list.Entries = append(list.Entries, entry)
			}
		}
	}
	return list
}

// Describe lists every entry with its scope and its source, one per line,
// for the person who starts the host. served maps the id of each served
// project to its folder: a project scope that matches none of them is said
// to apply to nothing.
func (c Config) Describe(served map[string]string) []string {
	var lines []string
	for _, entry := range c.All {
		lines = append(lines, fmt.Sprintf("%s (all projects; %s)", entry, entry.Source))
	}
	for _, scope := range c.Projects {
		applies := ""
		matched := false
		for id, dir := range served {
			matched = matched || scope.matches(id, dir)
		}
		if !matched {
			applies = "; applies to no served project"
		}
		for _, entry := range scope.Entries {
			lines = append(lines, fmt.Sprintf("%s (project %s only; %s%s)", entry, scope.Path, entry.Source, applies))
		}
	}
	return lines
}

// Settings reads the `server.allowPipes` value of a settings file of the
// person who operates the host:
//
//	allowPipes:
//	  all:
//	    entries: [r, "python:pipes/score/score.py"]
//	  projects:
//	    - path: /home/me/projects/shop
//	      id: shop            # optional
//	      entries: ["python:pipes/score"]
//
// Every entry has the syntax of the flag. An error names the file and the
// line. A key that is not known is an error, so that a mistyped scope never
// silently allows less or more than was meant.
func Settings(node *yaml.Node, file string) (Config, error) {
	var config Config
	if node == nil || node.Kind == 0 {
		return config, nil
	}
	fail := func(n *yaml.Node, format string, args ...any) (Config, error) {
		return Config{}, fmt.Errorf("%s:%d: server.allowPipes: %s", file, n.Line, fmt.Sprintf(format, args...))
	}
	entriesOf := func(n *yaml.Node) ([]Entry, *yaml.Node, error) {
		if n.Kind != yaml.SequenceNode {
			return nil, n, fmt.Errorf("`entries` is a list of entries")
		}
		var entries []Entry
		for _, item := range n.Content {
			if item.Kind != yaml.ScalarNode {
				return nil, item, fmt.Errorf("an entry is a text: <runtime> or <runtime>:<path>")
			}
			parsed, err := Parse(item.Value, fmt.Sprintf("%s:%d", file, item.Line))
			if err != nil {
				return nil, item, err
			}
			entries = append(entries, parsed...)
		}
		return entries, nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return fail(node, "expected the keys `all` and `projects`")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		switch key.Value {
		case "all":
			if value.Kind != yaml.MappingNode {
				return fail(value, "`all` holds `entries`")
			}
			for j := 0; j+1 < len(value.Content); j += 2 {
				if value.Content[j].Value != "entries" {
					return fail(value.Content[j], "unknown key %q under `all`", value.Content[j].Value)
				}
				entries, at, err := entriesOf(value.Content[j+1])
				if err != nil {
					return fail(at, "%s", err)
				}
				config.All = append(config.All, entries...)
			}
		case "projects":
			if value.Kind != yaml.SequenceNode {
				return fail(value, "`projects` is a list of {path, id, entries}")
			}
			for _, item := range value.Content {
				if item.Kind != yaml.MappingNode {
					return fail(item, "a project is {path, id, entries}")
				}
				var scope ProjectScope
				for j := 0; j+1 < len(item.Content); j += 2 {
					k, v := item.Content[j], item.Content[j+1]
					switch k.Value {
					case "path":
						scope.Path = v.Value
					case "id":
						scope.ID = v.Value
					case "entries":
						entries, at, err := entriesOf(v)
						if err != nil {
							return fail(at, "%s", err)
						}
						scope.Entries = entries
					default:
						return fail(k, "unknown key %q of a project", k.Value)
					}
				}
				if !filepath.IsAbs(scope.Path) {
					return fail(item, "a project needs `path`, the absolute folder of the project")
				}
				config.Projects = append(config.Projects, scope)
			}
		default:
			return fail(key, "unknown key %q; the keys are `all` and `projects`", key.Value)
		}
	}
	return config, nil
}
