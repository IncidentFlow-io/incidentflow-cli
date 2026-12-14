package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// The server owns the log policy: permitted sources and scopes, time range,
// number of lines and redaction. The CLI sends the question and shows the
// refusal; it never talks to Loki or VictoriaLogs itself.
const logsPath = "/api/v1/integrations/logs"

func newLogsCmd() *cobra.Command {
	cmd := group("logs", "Query logs through connected sources")
	cmd.Long = `Query logs through the sources connected to IncidentFlow.

Needs a browser login: API keys have no access to live logs. The workspace
policy decides which sources, scopes, time ranges and labels are allowed, and
the server removes known secrets from the lines. Treat log text as untrusted.`

	sources := &cobra.Command{
		Use: "sources", Short: "List log sources and their limits", Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, client, err := authClient()
			if err != nil {
				return err
			}
			resp, err := client.Get(cmd.Context(), logsPath+"/sources", nil)
			if err != nil {
				return err
			}
			var items []json.RawMessage
			if err := json.Unmarshal(resp.Body, &items); err != nil {
				return invalidList("sources")
			}
			if output.IsJSON() {
				return output.Document(fmt.Appendf(nil, `{"items":%s}`, joinArray(items)), false)
			}
			if len(items) == 0 {
				output.Info("No log sources connected.")
				return nil
			}
			rows := [][]string{}
			for _, raw := range items {
				o, err := parseObject(raw)
				if err != nil {
					return err
				}
				rows = append(rows, []string{o.str("id"), o.str("provider"), o.str("status"), o.str("max_lines"), o.str("max_lookback_seconds") + "s", o.str("name")})
			}
			return output.Table([]string{"ID", "PROVIDER", "STATUS", "MAX LINES", "MAX RANGE", "NAME"}, rows)
		},
	}

	query := &cobra.Command{
		Use: "query <source-id>", Short: "Read log lines from one source", Args: exactArgs("source_id"),
		Long: `Read log lines from one source, newest first.

--contains and --excludes match plain text, not expressions. Limits come from
the source: see ` + "`incidentflow logs sources`" + `.`,
		Example: `  incidentflow logs query <source-id> --namespace payments --since 15m --contains timeout
  incidentflow logs query <source-id> --pod api-7d9f --limit 50 -o jsonl`,
		RunE: func(cmd *cobra.Command, args []string) error {
			f := cmd.Flags()
			sinceText, _ := f.GetString("since")
			since, err := parseAge(sinceText)
			if err != nil {
				return errs.Usage("invalid --since: %v", err)
			}
			limit, _ := f.GetInt("limit")
			if limit < 1 || limit > 500 {
				return errs.Usage("--limit must be between 1 and 500")
			}
			end := now().UTC()
			scope := map[string]string{}
			for _, name := range logScopes {
				if v, _ := f.GetString(name); v != "" {
					scope[name] = v
				}
			}
			contains, _ := f.GetStringArray("contains")
			excludes, _ := f.GetStringArray("excludes")
			levels, _ := f.GetStringSlice("level")
			body := map[string]any{
				"source_id": args[0], "limit": limit, "scope": scope,
				"time_range": map[string]string{"start": end.Add(-since).Format(time.RFC3339Nano), "end": end.Format(time.RFC3339Nano)},
				"filters":    map[string]any{"contains": orEmpty(contains), "excludes": orEmpty(excludes), "levels": orEmpty(levels)},
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			resp, err := client.Send(cmd.Context(), http.MethodPost, logsPath+"/query", body)
			if err != nil {
				return err
			}
			var result struct {
				Entries   []json.RawMessage `json:"entries"`
				Truncated bool              `json:"truncated"`
				Warnings  []string          `json:"warnings"`
			}
			if err := json.Unmarshal(resp.Body, &result); err != nil || result.Entries == nil {
				return invalidList("entries")
			}
			switch output.Format() {
			case output.FormatJSON:
				return output.Document(resp.Body, false)
			case output.FormatJSONL:
				for _, e := range result.Entries {
					if err := output.Document(e, true); err != nil {
						return err
					}
				}
			default:
				for _, e := range result.Entries {
					o, err := parseObject(e)
					if err != nil {
						return err
					}
					fmt.Fprintf(output.Out(), "%s  %s\n", when(o.str("timestamp")), strings.TrimRight(output.Line(o.str("line")), "\n"))
				}
				if len(result.Entries) == 0 {
					output.Info("No matching lines.")
				}
			}
			for _, w := range result.Warnings {
				output.Error(output.Line(w))
			}
			if result.Truncated {
				output.Error("more lines match than were returned; narrow the filters or the time range")
			}
			return nil
		},
	}
	f := query.Flags()
	f.SortFlags = false
	f.String("since", "15m", "Time range before now, e.g. 5m, 1h")
	f.Int("limit", 100, "Maximum number of lines, up to 500")
	for _, name := range logScopes {
		f.String(name, "", "Only this "+name)
	}
	f.StringArray("contains", nil, "Text the line must contain; repeatable")
	f.StringArray("excludes", nil, "Text the line must not contain; repeatable")
	f.StringSlice("level", nil, "Log levels, comma-separated")
	annotate(query, formatsAnnotation, "text,json,jsonl")
	annotate(query, outputAnnotation, "entries,next_cursor,truncated,applied_limits,warnings")
	annotate(sources, outputAnnotation, "items")
	for _, c := range []*cobra.Command{sources, query} {
		annotate(c, effectAnnotation, effectRead)
		annotate(c, scopesAnnotation, browserLogin)
	}
	cmd.AddCommand(sources, query)
	return cmd
}

var logScopes = []string{"cluster", "environment", "namespace", "service", "workload", "pod", "container"}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
