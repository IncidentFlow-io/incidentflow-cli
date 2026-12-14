package cli

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var integrationColumns = []column{
	col("NAME", "name"), col("STATUS", "status"), timeCol("LAST CHECKED", "last_checked_at"), col("DETAILS", "detail"),
}

func newIntegrationCmd() *cobra.Command {
	cmd := group("integration", "Inspect integrations")
	list := (&resource{
		use: "list", short: "List integrations and their state", op: "getIntegrationStatus",
		long: `List integrations and their state, as last recorded by IncidentFlow.

This does not contact the integrations: LAST CHECKED says how old the state is.`,
		list: &list{key: "items", noun: "integrations", columns: integrationColumns},
	}).command()

	status := &cobra.Command{
		Use: "status <integration>", Short: "Show the state of one integration", Args: exactArgs("integration"),
		Example: "  incidentflow integration status grafana",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, client, err := authClient()
			if err != nil {
				return err
			}
			resp, err := client.Get(cmd.Context(), openapi.MustFind("getIntegrationStatus").Path, nil)
			if err != nil {
				return err
			}
			var body struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(resp.Body, &body); err != nil {
				return invalidList("items")
			}
			names := []string{}
			for _, raw := range body.Items {
				name := itemID(raw, "name")
				if name != args[0] {
					names = append(names, name)
					continue
				}
				if output.IsJSON() {
					return output.Document(bytes.TrimSpace(raw), false)
				}
				o, err := parseObject(raw)
				if err != nil {
					return err
				}
				output.Pairs(output.Pair{Label: "Integration", Value: name}, output.Pair{Label: "Status", Value: o.str("status")},
					output.Pair{Label: "Last checked", Value: when(o.str("last_checked_at"))}, output.Pair{Label: "Details", Value: o.str("detail")})
				return nil
			}
			return errs.New(errs.NotFound, "integration_not_found", "unknown integration %q. Available: %s", args[0], strings.Join(names, ", "))
		},
	}
	annotate(status, operationAnnotation, "getIntegrationStatus")
	annotate(status, effectAnnotation, effectRead)
	annotate(status, outputAnnotation, "name,connected,status,detail,last_checked_at")
	cmd.AddCommand(list, status)
	return cmd
}
