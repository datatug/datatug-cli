package commands

import (
	"fmt"
	json "github.com/datatug/datatug-cli/internal/jsoncompat"
	"io"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

const (
	pipelinesParamFlag = "param"
	pipelinesGrantFlag = "grant"
	pipelinesPlanFlag  = "plan"
)

// addPipelinesRunInputFlags adds the flags that both validate and run take.
func addPipelinesRunInputFlags(cmd *cobra.Command) {
	cmd.Flags().StringArray(pipelinesParamFlag, nil, "Value of a pipeline parameter, name=value (repeatable)")
	cmd.Flags().StringArray(pipelinesGrantFlag, nil, "Permission granted to the run: subprocess, network=host:port, fs.read=path, fs.write=path, env=NAME, secret=NAME (repeatable)")
}

// pipelineParams reads --param name=value pairs.
func pipelineParams(cmd *cobra.Command) (map[string]any, error) {
	pairs, _ := cmd.Flags().GetStringArray(pipelinesParamFlag)
	params := map[string]any{}
	for _, pair := range pairs {
		name, value, ok := cutPair(pair)
		if !ok {
			return nil, Exit(fmt.Sprintf("--%s takes name=value, not %q", pipelinesParamFlag, pair), exitCodeUsage)
		}
		params[name] = value
	}
	return params, nil
}

// cutPair splits name=value; the name must not be empty.
func cutPair(pair string) (name, value string, ok bool) {
	for i := 0; i < len(pair); i++ {
		if pair[i] == '=' {
			return pair[:i], pair[i+1:], i > 0
		}
	}
	return "", "", false
}

// writePipelinePlan renders the nodes and edges of an execution plan for a person.
func writePipelinePlan(w io.Writer, raw json.RawMessage) {
	var plan struct {
		Order []string `json:"order"`
		Nodes map[string]struct {
			Pipe     string `json:"pipe"`
			Adapter  string `json:"adapter"`
			Location string `json:"location"`
		} `json:"nodes"`
		Edges []struct {
			From       string `json:"from"`
			To         string `json:"to"`
			MediaType  string `json:"mediaType"`
			Conversion string `json:"conversion"`
		} `json:"edges"`
	}
	_ = json.Unmarshal(raw, &plan) // written by this program
	table := newTable(w)
	_, _ = fmt.Fprintln(table, "NODE\tPIPE\tADAPTER\tRUNS")
	for _, id := range plan.Order {
		node := plan.Nodes[id]
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", id, node.Pipe, node.Adapter, node.Location)
	}
	_ = table.Flush()
	for _, edge := range plan.Edges {
		conversion := ""
		if edge.Conversion != "" {
			conversion = "  [converted: " + edge.Conversion + "]"
		}
		_, _ = fmt.Fprintf(w, "%s -> %s  (%s)%s\n", edge.From, edge.To, edge.MediaType, conversion)
	}
}

// pipelinesValidateCommand is `datatug pipeline validate <id>`.
func pipelinesValidateCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "validate <id>", Short: "Validate a pipeline without running it; --plan shows what would run where",
		Long: `Checks the whole pipeline: every reference, connection, parameter, media type
and permission. Every problem is reported at once with its code (E_...), its
location and a hint. Nothing is executed and no database is opened.`,
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			params, err := pipelineParams(cmd)
			if err != nil {
				return err
			}
			grants, _ := cmd.Flags().GetStringArray(pipelinesGrantFlag)
			showPlan, _ := cmd.Flags().GetBool(pipelinesPlanFlag)
			validation := workspace.Validate(cmd.Context(), args[0], pipelines.ValidateRequest{Parameters: params, CoerceParameters: true, Grants: grants})
			if pipelinesJSON(cmd) {
				if !showPlan {
					validation.Plan = nil
				}
				if err := writePipelinesJSON(cmd.OutOrStdout(), validation); err != nil {
					return err
				}
			} else {
				if validation.OK && showPlan {
					writePipelinePlan(cmd.OutOrStdout(), validation.Plan)
				}
				writeValidation(cmd.ErrOrStderr(), "pipelines/"+args[0], validation)
			}
			if !validation.OK {
				return Reported("the pipeline is not valid", exitCodePipelineFailed)
			}
			return nil
		}}
	addPipelinesFlags(cmd)
	addPipelinesRunInputFlags(cmd)
	cmd.Flags().Bool(pipelinesPlanFlag, false, "Show the execution plan: nodes, adapters, connections and conversions")
	return cmd
}
