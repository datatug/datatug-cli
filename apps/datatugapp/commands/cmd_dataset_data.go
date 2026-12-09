package commands

import (
	"context"
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"os"
	"strconv"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// datasetDataCommand holds flags for the dataset data consoleCommand
// Kept as a struct for flag binding, but without an Execute method.
type datasetDataCommand struct {
	datasetBaseCommand
	File   string `long:"file" required:"true"`
	Format string `long:"format"`
	Indent string `long:"indent" description:"Pass a digit to specify number of spaces (default=1). Special value: 'TAB'."`
}

// datasetDataInitProject is a seam over the project initialisation of
// datasetDataCommandAction (see datasetInitProject). Always the real
// initProjectCommand in production.
var datasetDataInitProject = func(v *datasetDataCommand) error {
	return v.initProjectCommand(projectCommandOptions{projNameOrDirRequired: true})
}

func datasetDataCommandAction(_ *cobra.Command, _ []string) error {
	v := &datasetDataCommand{}
	if err := datasetDataInitProject(v); err != nil {
		return err
	}
	ctx := context.Background()
	store := v.store.GetProjectStore(v.projectID)
	recordset, err := store.LoadRecordsetData(ctx, v.File)
	if err != nil {
		return err
	}
	if v.Format == "" {
		v.Format = "yaml"
	}

	var encoder Encoder

	switch strings.ToUpper(v.Format) {
	case "YAML":
		yamlEncoder := yaml.NewEncoder(os.Stdout)
		if len(v.Indent) == 1 {
			indent, err := strconv.Atoi(v.Indent)
			if err == nil {
				yamlEncoder.SetIndent(indent)
			}
		} else if strings.ToUpper(v.Indent) == "TAB" {
			yamlEncoder.SetIndent(4)
		}
		encoder = yamlEncoder
		defer func() { _ = yamlEncoder.Close() }()
	case "JSON":
		jsonEncoder := json.NewEncoder(os.Stdout)
		switch strings.ToUpper(v.Indent) {
		case "":
			v.Indent = " "
		case "TAB":
			v.Indent = "\t"
		default:
			indent, err := strconv.Atoi(v.Indent)
			if err == nil {
				v.Indent = strings.Repeat(" ", indent)
			}
		}
		jsonEncoder.SetIndent("", v.Indent)
		encoder = jsonEncoder
	case "GRID":
		return showRecordsetInGrid(recordset)
	default:
		return fmt.Errorf("unknown or unsopported format (expected JSON, YAML, GRID): %v", v.Format)
	}
	return writeRows(recordset, encoder)
}

func datasetDataCommandArgs() *cobra.Command {
	return &cobra.Command{
		Use:   "dataset-data",
		Short: "Outputs dataset data in YAML/JSON or GRID",
		Long:  "Displays dataset data. Use --format yaml|json|grid and --indent for formatting.",
		RunE:  datasetDataCommandAction,
	}
}

// Encoder defines interface to encode
type Encoder interface {
	Encode(v interface{}) error
}

func writeRows(recordset datatug.Recordset, encoder Encoder) error {
	rows := make([]map[string]interface{}, 0, len(recordset.Rows))

	for _, values := range recordset.Rows {
		row := make(map[string]interface{})
		for i, col := range recordset.Columns {
			row[col.Name] = values[i]
		}
		rows = append(rows, row)
	}
	return encoder.Encode(rows)
}
