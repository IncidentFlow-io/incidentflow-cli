package cli

import (
	"net/url"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var apiCmd = &cobra.Command{
	Use:   "api [operation]",
	Short: "Read any published API operation",
	Long: `Read any published API operation and print its JSON response unchanged.

Without an argument, lists the operations. Only read operations of the
published Public API can be called; paths, hosts and write operations are not
accepted. Use the dedicated commands for changes.`,
	Example: `  incidentflow api
  incidentflow api listIncidents --param status=active --param limit=5
  incidentflow api getIncident --param incident_id=<incident-id> | jq .title`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		raw, _ := cmd.Flags().GetStringArray("param")
		if len(args) == 0 {
			if len(raw) > 0 {
				return errs.Usage("--param needs an operation. Run `incidentflow api` to list them")
			}
			return listOperations()
		}
		op, err := readableOperation(args[0])
		if err != nil {
			return err
		}
		params := url.Values{}
		for _, kv := range raw {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return errs.Usage("invalid --param %q: use key=value", kv)
			}
			params.Add(k, v)
		}
		path, query, err := op.Request(params)
		if err != nil {
			return err
		}
		_, client, err := authClient()
		if err != nil {
			return err
		}
		resp, err := client.Get(cmd.Context(), path, query)
		if err != nil {
			return err
		}
		if op.ID == incidentList.op {
			if err := incidentList.list.checkApplied(query, resp.Header.Get(appliedFilters)); err != nil {
				return err
			}
		}
		compact, _ := cmd.Flags().GetBool("compact")
		return output.Document(resp.Body, compact)
	},
}

func readableOperation(id string) (*openapi.Operation, error) {
	op, ok := openapi.Find(id)
	if !ok {
		names := []string{}
		for _, o := range openapi.Operations() {
			if o.ReadOnly() {
				names = append(names, o.ID)
			}
		}
		return nil, errs.Usage("unknown operation %q. Available: %s", id, strings.Join(names, ", "))
	}
	if !op.ReadOnly() {
		return nil, errs.Usage("%s changes data and is not available here. Use the dedicated command", id)
	}
	return op, nil
}

type operationInfo struct {
	Operation string   `json:"operation"`
	Path      string   `json:"path"`
	Summary   string   `json:"summary"`
	Scopes    []string `json:"required_scopes"`
	Params    []string `json:"params"`
}

func listOperations() error {
	items, rows := []operationInfo{}, [][]string{}
	for _, op := range openapi.Operations() {
		if !op.ReadOnly() {
			continue
		}
		info := operationInfo{Operation: op.ID, Path: op.Path, Summary: op.Summary, Scopes: op.Scopes, Params: []string{}}
		if info.Scopes == nil {
			info.Scopes = []string{}
		}
		for _, p := range op.Params {
			name := p.Name
			if p.Required {
				name += " (required)"
			}
			info.Params = append(info.Params, name)
		}
		items = append(items, info)
		rows = append(rows, []string{op.ID, strings.Join(op.Scopes, ","), op.Summary})
	}
	if output.IsJSON() {
		b, err := marshal(map[string]any{"items": items})
		if err != nil {
			return err
		}
		return output.Document(b, false)
	}
	return output.Table([]string{"OPERATION", "SCOPE", "SUMMARY"}, rows)
}

func init() {
	apiCmd.Flags().StringArray("param", nil, "Parameter as key=value; repeatable")
	apiCmd.Flags().Bool("compact", false, "Print the JSON on one line")
	annotate(apiCmd, effectAnnotation, effectRead)
}
