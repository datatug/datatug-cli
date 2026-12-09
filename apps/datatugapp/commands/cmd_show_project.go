package commands

// specscore: feature/cli/show

import (
	"context"
	"errors"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/dbcopy"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dbconnection"
	"github.com/datatug/datatug-core/pkg/storage"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	showFormatText = "text"
	showFormatJSON = "json"

	// The depths of the listing: how far down it goes.
	showDepthSources = "sources"
	showDepthTables  = "tables"
	showDepthColumns = "columns"
)

func showCommandArgs() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Lists what a project holds: its environments, sources, schemas, tables and columns",
		Long: "Lists what a scan wrote into a project: the project's ID; each environment; each source with its driver " +
			"(a PostgreSQL source with the name of the environment variable that holds its URL, never the URL); " +
			"each schema; each table and view with its columns, their types and their place in the primary key.\n\n" +
			"The project is the folder of --directory, or the registered project of --project, or else the current folder. " +
			"The text is stable from one run to the next, so two runs can be compared; --format json prints the same as one JSON document, which also carries the project's title and access.\n\n" +
			"--depth stops the listing at sources or at tables.",
		Args: cobra.NoArgs,
		RunE: showCommandAction,
	}
	flags := cmd.Flags()
	flags.StringP("project", "p", "", "Registered project id/name")
	flags.StringP("directory", "d", "", "Path to the project directory (alternative to --project; --dir is the same flag)")
	flags.String("format", showFormatText, "Output format: "+showFormatText+" or "+showFormatJSON)
	flags.String("depth", showDepthColumns, "How far down the listing goes: "+showDepthSources+", "+showDepthTables+" or "+showDepthColumns)
	flags.SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "dir" {
			name = "directory"
		}
		return pflag.NormalizedName(name)
	})
	return cmd
}

// showProjectCommand defines parameters for the show project command.
type showProjectCommand struct {
	projectBaseCommand
}

// showDirectoryAbs preserves path spelling without resolving project-root links.
var showDirectoryAbs = filepath.Abs

func showCommandAction(cmd *cobra.Command, _ []string) error {
	flags := cmd.Flags()
	v := &showProjectCommand{}
	v.ProjectName, _ = flags.GetString("project")
	v.ProjectDir, _ = flags.GetString("directory")
	format, _ := flags.GetString("format")
	if format != showFormatText && format != showFormatJSON {
		return Exit(fmt.Sprintf("unsupported --format %q: want %s or %s", format, showFormatText, showFormatJSON), exitCodeUsage)
	}
	depth, _ := flags.GetString("depth")
	if depth != showDepthSources && depth != showDepthTables && depth != showDepthColumns {
		return Exit(fmt.Sprintf("unsupported --depth %q: want %s, %s or %s", depth, showDepthSources, showDepthTables, showDepthColumns), exitCodeUsage)
	}
	if v.ProjectName != "" && v.ProjectDir != "" {
		return Exit("--project and --directory cannot be used together: give the registered name or the folder", exitCodeUsage)
	}
	if v.ProjectName == "" && v.ProjectDir == "" {
		v.ProjectDir = "." // the folder it runs in
	}
	base, err := openProjectForRead(v.ProjectName, v.ProjectDir)
	if err != nil {
		return err
	}
	v.projectBaseCommand = *base
	if !filepath.IsAbs(v.ProjectDir) {
		absoluteDir, err := showDirectoryAbs(v.ProjectDir)
		if err != nil {
			return fmt.Errorf("could not locate project directory: %w", err)
		}
		v.ProjectDir = absoluteDir
		v.store, v.projectID = filestore.NewSingleProjectStore(v.ProjectDir, v.projectID)
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	projectStore := v.store.GetProjectStore(v.projectID)
	project, err := projectStore.LoadProject(ctx)
	if err != nil {
		return fmt.Errorf("failed to load project from [%v]: %w", v.ProjectDir, err)
	}
	doc, err := readShowDocument(ctx, projectStore, project, v.ProjectDir)
	if err != nil {
		return err
	}
	trimShowDocument(doc, depth)
	if format == showFormatJSON {
		return writeShowJSON(cmd.OutOrStdout(), doc)
	}
	return writeShowText(cmd.OutOrStdout(), doc)
}

// openProjectForRead resolves the project a command that only reads it works on: the registered
// project name, or else the folder dir. It is the one place `show` and the commands that take
// --project resolve it: a name that is not among the registered projects, and a folder with no
// project file in it, are exit 3 (not found); a project that lives at an address is exit 2.
func openProjectForRead(name, dir string) (*projectBaseCommand, error) {
	v := &projectBaseCommand{}
	v.ProjectName, v.ProjectDir = name, dir
	if err := v.initProjectCommand(projectCommandOptions{projNameOrDirRequired: true}); err != nil {
		// A person who has registered no project has no settings file: no project of that name either.
		if errors.Is(err, ErrUnknownProjectName) || (v.ProjectName != "" && errors.Is(err, fs.ErrNotExist)) {
			return nil, Exit(fmt.Sprintf("unknown project %q: it is not in the list of `datatug projects`", v.ProjectName), exitCodeNotFound)
		}
		return nil, err
	}
	if strings.Contains(v.ProjectDir, "://") {
		return nil, Exit(fmt.Sprintf("%q is an address, not a folder on this machine: a project is read from a folder", v.ProjectDir), exitCodeUsage)
	}
	// A folder with no project file is not a project (and a project that lacks one of its other files is a
	// project that cannot be loaded, which is another failure). A path that is a file, not a folder, has no
	// project file in it either.
	_, err := os.Stat(filepath.Join(v.ProjectDir, storage.ProjectSummaryFileName))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, Exit(notAProjectSentence(v.ProjectDir), exitCodeNotFound)
	}
	return v, nil
}

// notAProjectSentence is the one sentence of a folder that holds no project: it names the folder and the command
// that makes a project. A folder with a project file one folder deeper, in the folder datatug (where the create
// screen of the terminal UI wrote it until issue 263 was fixed), is told so, and what to do about it as a whole:
// that file holds an ID and a title and nothing else, so moving it up lets `show` list the project, and a scan
// into it needs the two fields that a project file is not valid without (its access and the time it was made);
// the other way out is a new project.
func notAProjectSentence(folder string) string {
	const makeProject = `datatug scan -d "%s" -D sqlite3 --path <database file> --db <name> --env <environment>`
	if _, err := os.Stat(filepath.Join(folder, "datatug", storage.ProjectSummaryFileName)); err == nil {
		return fmt.Sprintf(`"%s" is not a DataTug project: its project file is in the folder datatug, where an earlier version of the terminal UI wrote it; `+
			`to keep this project, move datatug/%s up into "%s" and add to it "access": "private" and "created": {"at": "<a time, such as 2026-01-02T15:04:05Z>"}, which a scan needs; `+
			`or make a new project in another folder with `+makeProject,
			folder, storage.ProjectSummaryFileName, folder, "<new folder>")
	}
	return fmt.Sprintf(`"%s" is not a DataTug project: make one with `+makeProject, folder, folder)
}

// exitCodeNotFound is the exit code of a project, a dataset, a file or a database that is not there (the
// shared contract of spec/features/cli/README.md).
const exitCodeNotFound = 3

// showDocument is what `datatug show` prints: the project as a scan left it, in the order it is printed.
type showDocument struct {
	Project      string            `json:"project"`
	Title        string            `json:"title,omitempty"`
	Access       string            `json:"access,omitempty"`
	Environments []showEnvironment `json:"environments"`
}

type showEnvironment struct {
	ID      string       `json:"id"`
	Sources []showSource `json:"sources"`
}

// showSource is one database of an environment. DSNEnv is, for a PostgreSQL source, the name of the
// environment variable that holds its URL: the project holds nothing else of the connection.
type showSource struct {
	ID     string `json:"id"`
	Driver string `json:"driver"`
	DSNEnv string `json:"dsnEnv,omitempty"`
	// Path is, for a SQLite source, the file its catalog's path resolves to (api.ResolveCatalogPath), the file
	// `db add` compares a database with. It is left out for a source of another driver, and for a SQLite source
	// whose path does not resolve (a URL, which is never shown).
	Path string `json:"path,omitempty"`
	// NotScanned is true for a source the project records and no scan has described (its catalog has no
	// dbModel): it has no schemas to list.
	NotScanned bool `json:"notScanned,omitempty"`
	// Empty is true for a source that was scanned and has no table and no view to list: a database with none,
	// or a catalog whose model has no files (its dbmodels folder was removed). It is not "notScanned": a scan
	// did describe the source, and what it described is nothing.
	Empty bool `json:"empty,omitempty"`
	// Schemas is nil at the depth "sources" (and then has no key in JSON), and empty, never nil, otherwise.
	Schemas []showSchema `json:"schemas,omitzero"`
}

type showSchema struct {
	Name   string         `json:"name"`
	Tables []showRelation `json:"tables"`
	Views  []showRelation `json:"views"`
}

type showRelation struct {
	Name string `json:"name"`
	// Columns is nil at the depths "sources" and "tables" (and then has no key in JSON), and empty, never nil, otherwise.
	Columns []showColumn `json:"columns,omitzero"`
	// ForeignKeys are the keys a table holds (never a view), in the order of the foreign keys file. It is nil
	// at the depths "sources" and "tables", and for a table that holds none (and then has no key in JSON).
	ForeignKeys []showForeignKey `json:"foreignKeys,omitzero"`
}

// showForeignKey is a foreign key as the project's foreign keys file holds it.
type showForeignKey struct {
	Name       string       `json:"name"`
	Columns    []string     `json:"columns"`
	RefTable   showTableRef `json:"refTable"`
	RefColumns []string     `json:"refColumns"`
}

// showTableRef names the referenced table; the schema is left out for a source that reports none.
type showTableRef struct {
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name"`
}

// showColumn is a column as the scan stored it. PrimaryKeyPosition is its 1-based place in the primary
// key of its table, and 0 when it is not part of the key.
type showColumn struct {
	Name               string `json:"name"`
	Type               string `json:"type,omitempty"`
	PrimaryKeyPosition int    `json:"primaryKeyPosition,omitempty"`
	// Nullable is nil (and has no key in JSON) for a source whose driver does not report nullability.
	Nullable *bool `json:"nullable,omitempty"`
}

// showNullabilityDrivers are the drivers whose scan reports nullability, so that isNullable of the columns
// file is a fact and not the false of a driver that said nothing.
var showNullabilityDrivers = map[string]bool{dbconnection.DriverSQLite3: true, "sqlserver": true, api.DriverPostgres: true}

// showUnknownDriver is what is printed in place of a driver that is not a plain name: the catalog file is
// read from a project that may have come from anywhere, and a driver there can hold anything (a URL with a
// password, a line break).
const showUnknownDriver = "unknown driver"

// absPath is the absolute path of a folder, a seam for the failure of the working directory.
var absPath = filepath.Abs

// showProjectID is the ID the first line shows. A project file with no ID leaves the ID the command was
// given (the single-project placeholder "."), and the folder's own name is the better answer then.
func showProjectID(project *datatug.Project, projectDir string) string {
	if project.ID != "" && project.ID != storage.SingleProjectID {
		return project.ID
	}
	abs, err := absPath(projectDir)
	if err != nil {
		abs = projectDir
	}
	return filepath.Base(abs)
}

// readShowDocument reads the project into the document. The sources of an environment are its catalogs,
// listed as chat lists them (the store's LoadEnvDbCatalogs, which lists the catalogs folder of the
// environment: a catalog the environment file does not list is a source, and a catalog the file lists that
// has no folder is not one, see pkg/api/resolver.go catalogSources). The tables and the columns of a
// source come from api.GetCatalogSchema, the reader that chat and serve use for the same files, so that
// what is listed here cannot differ from what they find. A source whose catalog has no dbModel was never
// scanned and is listed as such. Environments and sources are in the order of their IDs.
func readShowDocument(ctx context.Context, store datatug.ProjectStore, project *datatug.Project, projectDir string) (*showDocument, error) {
	doc := &showDocument{Project: showProjectID(project, projectDir), Title: project.Title, Access: project.Access, Environments: []showEnvironment{}}
	for _, env := range project.Environments {
		shown := showEnvironment{ID: env.ID, Sources: []showSource{}}
		catalogs, err := store.LoadEnvDbCatalogs(ctx, env.ID)
		if err != nil {
			// The store's text quotes a path of the project: the answer names the environment only.
			return nil, fmt.Errorf("environment %q: its catalogs cannot be read", dbcopy.SourceIDDisplay(env.ID))
		}
		for _, catalog := range catalogs {
			if catalog == nil {
				continue
			}
			source, err := readShowSource(projectDir, env.ID, catalog)
			if err != nil {
				return nil, err
			}
			shown.Sources = append(shown.Sources, source)
		}
		sort.Slice(shown.Sources, func(i, j int) bool { return shown.Sources[i].ID < shown.Sources[j].ID })
		doc.Environments = append(doc.Environments, shown)
	}
	sort.Slice(doc.Environments, func(i, j int) bool { return doc.Environments[i].ID < doc.Environments[j].ID })
	return doc, nil
}

func readShowSource(projectDir, envID string, catalog *datatug.DbCatalog) (showSource, error) {
	driver := showUnknownDriver
	if dbcopy.IsPlainSourceID(catalog.Driver) {
		driver = catalog.Driver
	}
	source := showSource{ID: catalog.ID, Driver: driver, Schemas: []showSchema{}}
	if catalog.Driver == api.DriverPostgres {
		var err error
		if source.DSNEnv, err = showDescriptorVariable(projectDir, catalog.Path); err != nil {
			return showSource{}, fmt.Errorf("source %q in environment %q: %s", dbcopy.SourceIDDisplay(catalog.ID), dbcopy.SourceIDDisplay(envID), err.Error())
		}
	}
	if catalog.Driver == dbconnection.DriverSQLite3 || catalog.Driver == "sqlite" {
		if path, err := api.ResolveCatalogPath(projectDir, catalog.Path); err == nil {
			source.Path = path
		}
	}
	if catalog.DbModel == "" {
		source.NotScanned = true
		return source, nil
	}
	schema, err := api.GetCatalogSchema(projectDir, envID, catalog.ID)
	if err != nil {
		return showSource{}, err
	}
	foreignKeys, err := loadShowForeignKeys(projectDir, catalog.DbModel)
	if err != nil {
		// The loader's text names a file of the project: the answer names the source and the environment only.
		return showSource{}, fmt.Errorf("source %q in environment %q: its foreign keys file cannot be read", dbcopy.SourceIDDisplay(catalog.ID), dbcopy.SourceIDDisplay(envID))
	}
	source.Empty = len(schema.Relations) == 0
	// The relations are in the order of their schema and name: the relations of one schema are together.
	for _, relation := range schema.Relations {
		if len(source.Schemas) == 0 || source.Schemas[len(source.Schemas)-1].Name != relation.Schema {
			source.Schemas = append(source.Schemas, showSchema{Name: relation.Schema, Tables: []showRelation{}, Views: []showRelation{}})
		}
		shown := showRelation{Name: relation.Name, Columns: make([]showColumn, len(relation.Columns))}
		for i, column := range relation.Columns {
			shown.Columns[i] = showColumn{Name: column.Name, Type: column.DbType, PrimaryKeyPosition: column.PrimaryKeyPosition}
			if showNullabilityDrivers[catalog.Driver] {
				nullable := column.IsNullable
				shown.Columns[i].Nullable = &nullable
			}
		}
		current := &source.Schemas[len(source.Schemas)-1]
		if relation.DbType == "VIEW" {
			current.Views = append(current.Views, shown)
		} else {
			shown.ForeignKeys = foreignKeys[showTableKey{relation.Schema, relation.Name}]
			current.Tables = append(current.Tables, shown)
		}
	}
	return source, nil
}

type showTableKey struct{ schema, name string }

// loadShowForeignKeys reads the foreign keys of a model through datatug-core's loader of the foreign keys file
// (the one reader of it), by the table that holds them. A model with no file has none.
func loadShowForeignKeys(projectDir, modelID string) (map[showTableKey][]showForeignKey, error) {
	tables, err := filestore.LoadModelForeignKeys(projectDir, modelID)
	if err != nil {
		return nil, err
	}
	byTable := make(map[showTableKey][]showForeignKey, len(tables))
	for _, table := range tables {
		key := showTableKey{table.Table.Schema(), table.Table.Name()}
		for _, fk := range table.ForeignKeys {
			byTable[key] = append(byTable[key], showForeignKey{
				Name:       fk.Name,
				Columns:    fk.Columns,
				RefTable:   showTableRef{Schema: fk.RefTable.Schema(), Name: fk.RefTable.Name()},
				RefColumns: fk.RefColumns,
			})
		}
	}
	return byTable, nil
}

// trimShowDocument cuts the document at the depth: the one place the depth is applied, so that the two writers
// print what is left. A nil slice is what the writers and the JSON encoder (omitzero) leave out; the flags
// notScanned and empty are kept at every depth.
func trimShowDocument(doc *showDocument, depth string) {
	if depth == showDepthColumns {
		return
	}
	for _, env := range doc.Environments {
		for i := range env.Sources {
			source := &env.Sources[i]
			if depth == showDepthSources {
				source.Schemas = nil
				continue
			}
			for _, schema := range source.Schemas {
				for _, relations := range [][]showRelation{schema.Tables, schema.Views} {
					for j := range relations {
						relations[j].Columns = nil
						relations[j].ForeignKeys = nil
					}
				}
			}
		}
	}
}

// showDescriptorVariable is the name of the environment variable that the connection descriptor of a
// PostgreSQL catalog names. The descriptor is read as the readers of the source read it (it must be a
// file inside the project that names a variable a project may name), and the variable need not be set:
// listing a project does not connect. The answer for a descriptor that cannot be read is a fixed
// sentence: the system's own text quotes a path.
func showDescriptorVariable(projectDir, descriptorPath string) (string, error) {
	file, err := api.ResolveDescriptorPath(projectDir, descriptorPath)
	if err != nil {
		return "", err
	}
	descriptor, err := dbcopy.ReadPostgresDescriptor(file)
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return "", errors.New("the PostgreSQL connection descriptor cannot be read")
	}
	if err != nil {
		return "", err
	}
	return descriptor.DSNEnv, nil
}

// showText is a value that comes from the project as the text prints it: as it is when every character is
// printable and it has no space at all and no double quote, and else as a quoted string (a name may hold a
// line break or a terminal escape sequence, which would forge lines of the output or act on the terminal; a
// name with a space or a quote in it, such as a column "Order Details" or "id INTEGER pk", could not be told
// from the name, the type and the key that follow it on the line). A name of an ordinary kind, one word
// of printable characters, is never changed. JSON is exact and is never quoted this way.
func showText(value string) string {
	if value == "" || !utf8.ValidString(value) || strings.ContainsAny(value, ` "`) {
		return strconv.Quote(value)
	}
	for _, r := range value {
		if !unicode.IsPrint(r) {
			return strconv.Quote(value)
		}
	}
	return value
}

// showDriverText is the driver of a source as the text shows it: a real driver is a plain name and is shown as
// any name is, and the label that stands in place of one that is not (it holds a space) is shown as it is, with
// no quotes, as the specification says.
func showDriverText(driver string) string {
	if driver == showUnknownDriver {
		return driver
	}
	return showText(driver)
}

// writeShowText prints the document as plain text: one item per line, two spaces of indent for each level,
// no tab, no emoji.
func writeShowText(w io.Writer, doc *showDocument) error {
	var out strings.Builder
	line := func(depth int, format string, args ...any) {
		out.WriteString(strings.Repeat("  ", depth))
		_, _ = fmt.Fprintf(&out, format, args...)
		out.WriteByte('\n')
	}
	line(0, "Project %s", showText(doc.Project))
	sources := 0
	for _, env := range doc.Environments {
		line(0, "Environment %s", showText(env.ID))
		for _, source := range env.Sources {
			sources++
			if source.DSNEnv == "" {
				line(1, "Source %s (%s)", showText(source.ID), showDriverText(source.Driver))
			} else {
				line(1, "Source %s (%s, URL in $%s)", showText(source.ID), showDriverText(source.Driver), showText(source.DSNEnv))
			}
			if source.NotScanned {
				line(2, "not scanned")
			}
			if source.Empty {
				line(2, "no tables or views")
			}
			for _, schema := range source.Schemas {
				line(2, "Schema %s", showText(schema.Name))
				for _, kind := range []struct {
					label     string
					relations []showRelation
				}{{"Table", schema.Tables}, {"View", schema.Views}} {
					for _, relation := range kind.relations {
						line(3, "%s %s", kind.label, showText(relation.Name))
						writeShowColumns(line, relation)
						writeShowForeignKeys(line, relation)
					}
				}
			}
		}
	}
	if sources == 0 {
		line(0, "No database has been scanned into this project yet: scan one with datatug scan.")
	}
	_, err := io.WriteString(w, out.String())
	return err
}

// writeShowColumns prints the columns of a table or a view, each with its type ("-" when the scan stored
// none) and, when it is part of the primary key, "pk": followed by its place in the key when the key has
// more than one column.
func writeShowColumns(line func(depth int, format string, args ...any), relation showRelation) {
	keyColumns := 0
	for _, column := range relation.Columns {
		if column.PrimaryKeyPosition > 0 {
			keyColumns++
		}
	}
	for _, column := range relation.Columns {
		dbType := "-"
		if column.Type != "" {
			dbType = showText(column.Type)
		}
		name := showText(column.Name)
		switch {
		case column.PrimaryKeyPosition == 0:
			line(4, "%s %s", name, dbType)
		case keyColumns == 1:
			line(4, "%s %s pk", name, dbType)
		default:
			line(4, "%s %s pk %d", name, dbType, column.PrimaryKeyPosition)
		}
	}
}

// writeShowForeignKeys prints the foreign keys of a table below its columns, one line each.
func writeShowForeignKeys(line func(depth int, format string, args ...any), relation showRelation) {
	names := func(names []string) string {
		shown := make([]string, len(names))
		for i, name := range names {
			shown[i] = showText(name)
		}
		return strings.Join(shown, ", ")
	}
	for _, fk := range relation.ForeignKeys {
		target := showText(fk.RefTable.Name)
		if fk.RefTable.Schema != "" {
			target = showText(fk.RefTable.Schema) + "." + target
		}
		line(4, "ForeignKey %s (%s) -> %s (%s)", showText(fk.Name), names(fk.Columns), target, names(fk.RefColumns))
	}
}

// writeShowJSON prints the document as one JSON document.
func writeShowJSON(w io.Writer, doc *showDocument) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(doc)
}
