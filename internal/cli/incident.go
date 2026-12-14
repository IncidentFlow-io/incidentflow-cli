package cli

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// now is replaced in tests.
var now = time.Now

// compactContextBytes is the --compact size limit, applied by the server.
const compactContextBytes = "8192"

func newIncidentCmd() *cobra.Command {
	cmd := group("incident", "Explore incidents and evidence", "inc")
	cmd.Long = `Explore incidents and evidence.

Start with ` + "`incident context <id>`" + `: one request returns what is needed to decide
what to do next. Use the other commands for the full records behind it.`

	id := []string{"incident_id"}
	cmd.AddCommand(
		incidentList.command(),
		(&resource{
			use: "get <incident-id>", short: "Show one incident", op: "getIncident", args: id,
			compact: []string{"id", "title", "status", "severity", "environment", "primary_service_ref",
				"opened_at", "resolved_at", "last_event_at", "summary_current"},
			text: printIncident,
		}).command(),
		(&resource{
			use: "summary <incident-id>", short: "Show the state, causes and next action",
			long: `Show the state, causes and next action of an incident.

A short form of ` + "`incident context`" + ` without signals, decisions and knowledge.
Reads stored results only: it never starts an investigation.`,
			op: "getIncidentContext", args: id,
			compactParams: url.Values{},
			params: func(_ *cobra.Command, q url.Values) error {
				q.Set("view", "summary")
				return nil
			},
			text: printContext,
		}).command(),
		(&resource{
			use: "context <incident-id>", short: "Show everything needed to act on an incident",
			long: `Show everything needed to act on an incident, in one request.

Includes the affected resources, confirmed and suspected causes, investigations
with evidence counts, primary signals, decisions and related knowledge. Only
stored data is read: no investigation is started and no cluster, dashboard or
log system is queried.

Causes and investigations need the investigations:read scope, knowledge needs
knowledge:read. Sections left out are named in "omitted".
"truncation.sections" lists the lists that were cut to fit --max-bytes, with
their full size; a list that is not there is complete. Fields without a value
are absent, and so is a title or recommendation that only repeats the one of
the incident.`,
			example: "  incidentflow incident context <incident-id>\n" +
				"  incidentflow incident context <incident-id> --compact -o json",
			op: "getIncidentContext", args: id,
			compactParams: url.Values{"max_bytes": {compactContextBytes}},
			flags: func(cmd *cobra.Command) {
				cmd.Flags().Int("max-bytes", 0, "Size limit of the document (default 16384, --compact 8192)")
			},
			params: func(cmd *cobra.Command, q url.Values) error {
				if cmd.Flags().Changed("max-bytes") {
					n, _ := cmd.Flags().GetInt("max-bytes")
					q.Set("max_bytes", strconv.Itoa(n))
				}
				return nil
			},
			text: printContext,
		}).command(),
		(&resource{
			use: "timeline <incident-id>", short: "List events of an incident", op: "getIncidentTimeline", args: id,
			compact: []string{"event_id", "occurred_at", "event_name", "event_category", "service_ref"},
			list: &list{
				key: "events", noun: "events", id: "event_id", limit: true, empty: "No events recorded.",
				columns: []column{timeCol("TIME", "occurred_at"), col("CATEGORY", "event_category"),
					col("SERVICE", "service_ref"), col("EVENT", "event_name")},
			},
		}).command(),
		(&resource{
			use: "classifications <incident-id>", short: "List classifier decisions", op: "listIncidentClassifications", args: id,
			compact: []string{"id", "category", "priority_suggestion", "needs_deep_investigation", "confidence", "reason_codes", "created_at"},
			list: &list{
				key: "items", noun: "classifications", id: "id", limit: true,
				columns: []column{timeCol("TIME", "created_at"), col("CATEGORY", "category"), col("PRIORITY", "priority_suggestion"),
					col("CONFIDENCE", "confidence"), col("MODE", "classifier_mode"), col("REASONS", "reason_codes")},
			},
		}).command(),
		(&resource{
			use: "review <incident-id>", short: "Show the human review and its evidence", op: "getIncidentEvalReview", args: id,
			compact: []string{"incident_id", "latest_evaluation", "latest_classification.category", "latest_classification.confidence"},
			text:    printReview,
		}).command(),
		(&resource{
			use: "memory <incident-id>", short: "Show the saved incident memory", op: "getIncidentMemory", args: id,
			compact: []string{"id", "investigation_id", "title", "status", "text", "updated_at"},
			text: func(o object) {
				output.Pairs(output.Pair{Label: "Title", Value: o.str("title")}, output.Pair{Label: "Status", Value: o.str("status")},
					output.Pair{Label: "Investigation", Value: o.str("investigation_id")},
					output.Pair{Label: "Evidence", Value: o.str("source_evidence_ids")},
					output.Pair{Label: "Reviewed by", Value: o.str("reviewed_by")},
					output.Pair{Label: "Updated", Value: when(o.str("updated_at"))})
				paragraph("Text", o.str("text"))
			},
		}).command(),
	)

	slack := group("slack", "Slack records linked to an incident")
	slack.AddCommand(
		(&resource{
			use: "threads <incident-id>", short: "List linked Slack threads", op: "listIncidentSlackThreads", args: id,
			compact: []string{"id", "channel_id", "thread_ts", "reason", "created_at"},
			list: &list{
				key: "items", noun: "Slack threads", id: "id", limit: true, paging: pagingOffset, total: true, counted: true,
				columns: []column{timeCol("LINKED", "created_at"), col("CHANNEL", "channel_id"), col("THREAD", "thread_ts"), col("REASON", "reason")},
			},
		}).command(),
		(&resource{
			use: "decisions <incident-id>", short: "List decisions found in Slack threads", op: "listIncidentSlackDecisions", args: id,
			compact: []string{"id", "claim_type", "claim_text", "review_status", "message_at"},
			list: &list{
				key: "items", noun: "decisions", id: "id", limit: true, paging: pagingOffset, total: true, counted: true,
				columns: []column{timeCol("TIME", "message_at"), col("TYPE", "claim_type"), col("REVIEW", "review_status"), col("TEXT", "claim_text")},
			},
		}).command(),
		(&resource{
			use: "evidence <incident-id>", short: "List evidence that can support a Slack decision", op: "listIncidentSlackDecisionEvidence", args: id,
			compact: []string{"evidence_id", "tool", "summary", "collected_at"},
			list: &list{
				key: "items", noun: "evidence items", id: "evidence_id", limit: true, paging: pagingOffset, total: true, counted: true,
				columns: []column{col("ID", "evidence_id"), timeCol("COLLECTED", "collected_at"), col("TOOL", "tool"), col("SUMMARY", "summary")},
			},
		}).command(),
	)
	cmd.AddCommand(slack)
	return cmd
}

var incidentList = &resource{
	use: "list", short: "List incidents in the current workspace",
	long: `List incidents in the current workspace, most recently active first.

Filters run on the server. If the server does not support one of them the
command fails instead of printing an unfiltered list.

Time filters select by the moment an incident was opened (opened_at), as the
interval from <= opened_at < to. --since 6h is the same as --from six hours ago.`,
	example: `  incidentflow incident list --status active --severity sev1
  incidentflow incident list --since 24h --compact -o json
  incidentflow incident list --status active --count
  incidentflow incident list --status active -q | xargs -n1 incidentflow incident summary`,
	op: "listIncidents",
	filters: []filter{
		{flag: "status", param: "status", usage: "Status", values: []string{"active", "resolved", "open", "critical", "attention"}},
		{flag: "severity", param: "severity", usage: "Severity", values: []string{"sev1", "sev2", "sev3", "unknown"}},
		{flag: "service", param: "service", usage: "Service"},
		{flag: "cluster", param: "cluster", usage: "Cluster"},
		{flag: "namespace", param: "namespace", usage: "Kubernetes namespace"},
		{flag: "source", param: "source", usage: "Provider, e.g. alertmanager"},
		{flag: "search", param: "q", usage: "Text to search for"},
		{flag: "range", param: "range", usage: "Opened within"},
		{flag: "from", param: "from", usage: "Opened at or after this RFC 3339 time"},
		{flag: "to", param: "to", usage: "Opened before this RFC 3339 time"},
		{flag: "sort", param: "sort", usage: "Sort by"},
		{flag: "direction", param: "direction", usage: "Sort direction"},
	},
	flags: func(cmd *cobra.Command) {
		cmd.Flags().String("since", "", "Opened within this duration before now, e.g. 90m, 24h, 7d")
		_ = cmd.Flags().SetAnnotation("since", paramAnnotation, []string{"from"})
	},
	params: func(cmd *cobra.Command, q url.Values) error {
		f := cmd.Flags()
		if f.Changed("since") {
			if f.Changed("from") {
				return errs.Usage("--since and --from cannot be combined")
			}
			d, err := parseAge(f.Lookup("since").Value.String())
			if err != nil {
				return errs.Usage("invalid --since: %v", err)
			}
			q.Set("from", now().Add(-d).UTC().Format(time.RFC3339))
		}
		if q.Has("range") && (q.Has("from") || q.Has("to")) {
			return errs.Usage("--range cannot be combined with --since, --from or --to")
		}
		return nil
	},
	compact: []string{"id", "title", "status", "severity", "primary_service_ref", "environment", "opened_at",
		"last_event_at", "needs_attention", "investigation_count"},
	list: &list{
		key: "items", noun: "incidents", id: "id", limit: true, paging: pagingOffset, total: true,
		confirm: []string{"severity", "service", "cluster", "namespace", "source", "q", "range", "from", "to", "sort", "direction"},
		columns: []column{col("ID", "id"), col("SEVERITY", "severity"), col("STATUS", "status"),
			timeCol("OPENED", "opened_at"), col("SERVICE", "primary_service_ref"), col("TITLE", "title")},
	},
}

var age = regexp.MustCompile(`^(\d+)([dw])$`)

// parseAge reads a Go duration, plus days and weeks.
func parseAge(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if m := age.FindStringSubmatch(s); m != nil {
		n, convErr := strconv.Atoi(m[1])
		unit := 24 * time.Hour
		if m[2] == "w" {
			unit *= 7
		}
		// 100 years keeps the multiplication far from overflow.
		if convErr != nil || n > 36500 {
			return 0, fmt.Errorf("%q is too long", s)
		}
		d, err = time.Duration(n)*unit, nil
	}
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q is not a positive duration such as 90m, 24h or 7d", s)
	}
	return d, nil
}

func printIncident(o object) {
	output.Pairs(
		output.Pair{Label: "ID", Value: o.str("id")},
		output.Pair{Label: "Title", Value: o.str("title")},
		output.Pair{Label: "Status", Value: o.str("status")},
		output.Pair{Label: "Severity", Value: o.str("severity")},
		output.Pair{Label: "Service", Value: o.str("primary_service_ref")},
		output.Pair{Label: "Environment", Value: o.str("environment")},
		output.Pair{Label: "Provider", Value: o.str("provider")},
		output.Pair{Label: "Opened", Value: when(o.str("opened_at"))},
		output.Pair{Label: "Last event", Value: when(o.str("last_event_at"))},
		output.Pair{Label: "Resolved", Value: when(o.str("resolved_at"))},
	)
	paragraph("Summary", o.str("summary_current"))
	lines := []string{}
	for _, s := range o.list("contributing_signals") {
		lines = append(lines, joinNonEmpty(" · ", s.str("kind"), s.str("status"), s.str("role"), s.str("service_ref"), s.str("namespace"), s.str("cluster_id")))
	}
	section("Signals", lines)
}

func printReview(o object) {
	e := o.obj("latest_evaluation")
	if e == nil {
		output.Pairs(output.Pair{Label: "Incident", Value: o.str("incident_id")}, output.Pair{Label: "Review", Value: "none recorded"})
	} else {
		output.Pairs(
			output.Pair{Label: "Incident", Value: o.str("incident_id")},
			output.Pair{Label: "Review", Value: e.str("label_status")},
			output.Pair{Label: "Category", Value: e.str("actual_category")},
			output.Pair{Label: "Verified root cause", Value: e.str("verified_root_cause")},
			output.Pair{Label: "Reviewed", Value: when(e.str("reviewed_at"))},
			output.Pair{Label: "Notes", Value: e.str("notes_redacted")},
		)
	}
	if c := o.obj("latest_classification"); c != nil {
		output.Pairs(output.Pair{Label: "Classifier", Value: joinNonEmpty(", ", c.str("category"), c.str("confidence"))})
	}
	lines := []string{}
	for _, ev := range o.list("evidence") {
		lines = append(lines, joinNonEmpty(" · ", ev.str("id"), ev.str("tool"), ev.str("status"), ev.str("summary")))
	}
	section("Evidence", lines)
}

// printContext prints the summary and context views of an incident.
func printContext(o object) {
	in := o.obj("incident")
	output.Pairs(
		output.Pair{Label: "Incident", Value: in.str("id")},
		output.Pair{Label: "Title", Value: in.str("title")},
		output.Pair{Label: "State", Value: joinNonEmpty(", ", in.str("severity"), in.str("status"), in.str("environment"))},
		output.Pair{Label: "Opened", Value: when(in.str("opened_at"))},
		output.Pair{Label: "Resolved", Value: when(in.str("resolved_at"))},
		output.Pair{Label: "Services", Value: o.str("affected", "services")},
		output.Pair{Label: "Workloads", Value: o.str("affected", "workloads")},
		output.Pair{Label: "Namespaces", Value: o.str("affected", "namespaces")},
		output.Pair{Label: "Clusters", Value: o.str("affected", "clusters")},
	)
	paragraph("Summary", in.str("summary"))
	printCauses(o)
	paragraph("Next action", o.str("next_action"))
	lines := []string{}
	for _, inv := range o.list("investigations") {
		lines = append(lines, joinNonEmpty(" · ", inv.str("id"), inv.str("status"), inv.str("outcome"),
			fmt.Sprintf("evidence %s/%s", cmpOr(inv.str("evidence", "succeeded"), "0"), cmpOr(inv.str("evidence", "total"), "0")), inv.str("title")))
	}
	section("Investigations", lines)
	lines = nil
	for _, s := range o.list("signals") {
		lines = append(lines, joinNonEmpty(" · ", s.str("severity"), s.str("status"), s.str("namespace"), s.str("service"), s.str("title")))
	}
	section("Signals", lines)
	lines = nil
	for _, d := range o.list("decisions") {
		lines = append(lines, joinNonEmpty(" · ", when(d.str("message_at")), d.str("type"), d.str("review_status"), d.str("text")))
	}
	section("Decisions", lines)
	lines = nil
	for _, k := range o.list("knowledge") {
		lines = append(lines, joinNonEmpty(" · ", k.str("id"), k.str("type"), k.str("relation"), k.str("title")))
	}
	section("Knowledge", lines)
	printFreshness(o)
}

func printCauses(o object) {
	for _, g := range []struct{ key, title string }{
		{"confirmed", "Confirmed causes"}, {"suspected", "Suspected causes (not established)"}, {"ruled_out", "Ruled out"},
	} {
		lines := []string{}
		for _, c := range o.list("causes", g.key) {
			line := c.str("title")
			if ids := c.str("evidence_ids"); ids != "" {
				line += " [" + ids + "]"
			}
			lines = append(lines, joinNonEmpty(" · ", line, c.str("confidence"), strings.ReplaceAll(c.str("basis"), "_", " ")))
		}
		section(g.title, lines)
	}
}

func printFreshness(o object) {
	lines := []string{}
	if t := o.str("freshness", "last_assessed_at"); t != "" {
		line := "Last assessed " + when(t)
		if o.flag("freshness", "events_after_assessment") {
			line += "; new events arrived since then"
		}
		lines = append(lines, line)
	}
	for _, om := range o.list("omitted") {
		if scope := om.str("required_scope"); scope != "" {
			lines = append(lines, fmt.Sprintf("%s left out: needs the %s scope", om.str("section"), scope))
		}
	}
	if o.flag("truncation", "truncated") {
		if o.str("view") == "summary" {
			lines = append(lines, "Short form; `incident context` has the rest")
		} else {
			lines = append(lines, "Shortened to fit the size limit; raise --max-bytes for more")
		}
	}
	section("Note", lines)
}

func joinNonEmpty(sep string, parts ...string) string {
	kept := parts[:0:0]
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}
