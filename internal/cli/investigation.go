package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var investigationID = []string{"investigation_id"}

func newInvestigationCmd() *cobra.Command {
	cmd := group("investigation", "Inspect and manage investigations", "inv")
	cmd.Long = `Inspect and manage investigations.

Start with ` + "`investigation summary <id>`" + `. Only recheck and continue change anything.`

	get := (&resource{
		use: "get <investigation-id>", short: "Show one investigation with its assessment",
		long: `Show one investigation with its assessment.

JSON output includes the first 20 evidence items and the last 20 events with
their data and can be large. Prefer ` + "`investigation summary`" + ` or --compact.`,
		op: "getInvestigation", args: investigationID,
		compact: []string{"id", "incident_id", "status", "title", "severity", "needs_attention", "impact_level", "confidence_level",
			"summary", "recommended_action", "stop_reason", "queued_at", "assessed_at", "resolved_at"},
		text: printInvestigation,
	}).command()

	summary := investigationSummary.command()

	timeline := (&resource{
		use: "timeline <investigation-id>", short: "List the latest events of an investigation",
		long: `List the latest events of an investigation, oldest first.

--before and --after take "page.first_cursor" and "page.last_cursor" of a
previous JSON result.`,
		op: "listInvestigationEvents", args: investigationID,
		filters: []filter{
			{flag: "window", param: "window", usage: "Which end to read (default latest)"},
			{flag: "before", param: "before", usage: "Events before this cursor"},
			{flag: "after", param: "after", usage: "Events after this cursor"},
		},
		params: func(_ *cobra.Command, q url.Values) error {
			if q.Has("before") && q.Has("after") {
				return errs.Usage("--before and --after cannot be combined")
			}
			if !q.Has("window") {
				q.Set("window", "latest")
			}
			return nil
		},
		compact: []string{"id", "type", "summary", "occurred_at"},
		list: &list{
			// Evidence has its own command; here it would repeat in every page.
			key: "items", noun: "events", id: "id", limit: true, drop: []string{"evidence"},
			columns: []column{timeCol("TIME", "occurred_at"), col("TYPE", "type"), col("SUMMARY", "summary")},
		},
	}).command()

	graph := (&resource{
		use: "graph <investigation-id>", short: "Show the event graph",
		long: `Show the event graph: what happened, what was checked and what followed.

--mermaid prints a diagram for Markdown documents.`,
		op: "getInvestigationGraph", args: investigationID,
		compact: []string{"investigation_id", "nodes.id", "nodes.type", "nodes.label", "nodes.summary",
			"edges.source", "edges.target", "edges.relation", "truncated", "warnings"},
		flags: func(cmd *cobra.Command) {
			cmd.Flags().Bool("mermaid", false, "Print a Mermaid flowchart")
		},
		params: func(cmd *cobra.Command, _ url.Values) error {
			mermaid, _ := cmd.Flags().GetBool("mermaid")
			if mermaid && output.IsJSON() {
				return errs.Usage("--mermaid prints a diagram and cannot be combined with --output %s", output.Format())
			}
			if mermaid && cmd.Flags().Changed("fields") {
				return errs.Usage("--mermaid and --fields cannot be combined")
			}
			return nil
		},
		textCmd: func(cmd *cobra.Command, o object) {
			if mermaid, _ := cmd.Flags().GetBool("mermaid"); mermaid {
				printMermaid(o)
				return
			}
			printGraph(o)
		},
	}).command()

	cmd.AddCommand(investigationList.command(), get, summary, newEvidenceCmd(), timeline, graph, newNodeCmd(),
		newWaitCmd(), newWatchCmd(), newPassCmd("recheck"), newPassCmd("continue"))
	return cmd
}

var investigationSummary = &resource{
	use: "summary <investigation-id>", short: "Show the state, causes and next action",
	long: `Show the state, causes, evidence counts and next action of an investigation.

Reads stored results only. A suspected cause is a hypothesis: it is never
listed as confirmed. "active_pass" names a pass that is still running
and is absent when there is none.`,
	op: "getInvestigationSummary", args: investigationID, compactParams: url.Values{},
	text: printInvestigationSummary,
}

var investigationList = &resource{
	use: "list", short: "List investigations in the current workspace",
	example: `  incidentflow investigation list --needs-attention
  incidentflow investigation list --incident <incident-id> --compact -o json`,
	op: "listInvestigations",
	filters: []filter{
		{flag: "view", param: "view", usage: "Predefined selection"},
		{flag: "status", param: "status", usage: "Status", values: []string{"queued", "triaging", "investigating", "monitoring", "resolved", "failed"}},
		{flag: "needs-attention", param: "needs_attention", usage: "Only investigations that need a person (=false: only others)"},
		{flag: "incident", param: "incident_id", usage: "Investigations of this incident ID"},
		{flag: "outcome", param: "outcome", usage: "Outcome"},
		{flag: "severity", param: "severity", usage: "Severity"},
		{flag: "trigger", param: "trigger", usage: "What started it"},
		{flag: "service", param: "service", usage: "Service"},
		{flag: "cluster", param: "cluster", usage: "Cluster"},
		{flag: "namespace", param: "namespace", usage: "Kubernetes namespace"},
		{flag: "search", param: "q", usage: "Text to search for"},
		{flag: "range", param: "range", usage: "Started within"},
		{flag: "sort", param: "sort", usage: "Sort by"},
		{flag: "direction", param: "direction", usage: "Sort direction"},
	},
	compact: []string{"id", "incident_id", "title", "status", "outcome", "severity", "service", "needs_attention",
		"summary", "evidence_count", "queued_at", "assessed_at"},
	list: &list{
		key: "items", noun: "investigations", id: "id", limit: true, paging: pagingOffset, total: true,
		confirm: []string{"incident_id"},
		columns: []column{col("ID", "id"), col("STATUS", "status"), col("SEVERITY", "severity"), timeCol("STARTED", "queued_at"),
			{"ATTENTION", func(o object) string {
				if o.flag("needs_attention") {
					return "yes"
				}
				return ""
			}}, col("TITLE", "title")},
	},
}

// newEvidenceCmd lists evidence, or shows one item when it is named.
func newEvidenceCmd() *cobra.Command {
	items := &resource{
		use: "evidence <investigation-id> [evidence-id]", short: "List evidence, or show one item with its data",
		example: `  incidentflow investigation evidence <investigation-id>
  incidentflow investigation evidence <investigation-id> E03 -o json`,
		op: "listInvestigationEvidence", args: investigationID,
		compact: []string{"evidence_id", "tool", "kind", "status", "summary", "collected_at"},
		list: &list{
			key: "items", noun: "evidence items", id: "evidence_id", limit: true, paging: pagingOffset, total: true,
			columns: []column{col("ID", "evidence_id"), col("STATUS", "status"), timeCol("COLLECTED", "collected_at"),
				col("TOOL", "tool"), col("SUMMARY", "summary")},
		},
	}
	one := &resource{
		op: "getInvestigationEvidence", args: []string{"investigation_id", "evidence_ref"}, compact: items.compact,
		text: func(o object) {
			output.Pairs(output.Pair{Label: "Evidence", Value: o.str("evidence_id")}, output.Pair{Label: "Tool", Value: o.str("tool")},
				output.Pair{Label: "Status", Value: o.str("status")}, output.Pair{Label: "Collected", Value: when(o.str("collected_at"))},
				output.Pair{Label: "Summary", Value: o.str("summary")})
			if data := o.at("data"); data != nil {
				b, _ := json.MarshalIndent(data, "", "  ")
				paragraph("Data", string(b))
			}
		},
	}
	cmd := items.command()
	annotate(cmd, operationAnnotation, items.op+","+one.op)
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) == 2 {
			return nil
		}
		return exactArgs(items.args...)(cmd, args)
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) < 2 {
			return items.run(cmd, args)
		}
		for _, name := range []string{"limit", "offset", "all", "count", "quiet"} {
			if cmd.Flags().Changed(name) {
				return errs.Usage("--%s applies to the list, not to one evidence item", name)
			}
		}
		if output.Format() == output.FormatJSONL {
			return errs.Usage("one evidence item supports --output text and json")
		}
		return one.run(cmd, args)
	}
	return cmd
}

func newNodeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "node <investigation-id> <node-id>", Short: "Show one graph node with its data and connections",
		Args: exactArgs("investigation_id", "node_id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, client, err := authClient()
			if err != nil {
				return err
			}
			raw, err := getInvestigationPart(cmd.Context(), client, "getInvestigationGraph", args[0], nil)
			if err != nil {
				return err
			}
			var g struct {
				Nodes []json.RawMessage `json:"nodes"`
				Edges []json.RawMessage `json:"edges"`
			}
			if err := json.Unmarshal(raw, &g); err != nil {
				return invalidList("nodes")
			}
			for _, n := range g.Nodes {
				if itemID(n, "id") != args[1] {
					continue
				}
				edges := []json.RawMessage{}
				for _, e := range g.Edges {
					if itemID(e, "source") == args[1] || itemID(e, "target") == args[1] {
						edges = append(edges, e)
					}
				}
				doc, err := marshal(map[string]any{"node": n, "edges": edges})
				if err != nil {
					return err
				}
				if output.IsJSON() {
					return output.Document(doc, false)
				}
				o, err := parseObject(doc)
				if err != nil {
					return err
				}
				output.Pairs(output.Pair{Label: "Node", Value: o.str("node", "id")}, output.Pair{Label: "Type", Value: o.str("node", "type")},
					output.Pair{Label: "Label", Value: o.str("node", "label")}, output.Pair{Label: "Summary", Value: o.str("node", "summary")})
				lines := []string{}
				for _, e := range o.list("edges") {
					lines = append(lines, e.str("source")+" → "+e.str("target")+" ("+e.str("relation")+")")
				}
				section("Connections", lines)
				if data := o.obj("node", "data"); len(data) > 0 {
					b, _ := json.MarshalIndent(data, "", "  ")
					paragraph("Data", string(b))
				}
				return nil
			}
			return errs.New(errs.NotFound, "node_not_found", "no node %q in this investigation. List them with:\n  incidentflow investigation graph %s", args[1], args[0])
		},
	}
	annotate(cmd, operationAnnotation, "getInvestigationGraph")
	annotate(cmd, effectAnnotation, effectRead)
	annotate(cmd, outputAnnotation, "node,edges")
	return cmd
}

func getInvestigationPart(ctx context.Context, client *api.Client, opID, id string, query url.Values) ([]byte, error) {
	params := url.Values{"investigation_id": {id}}
	for k, v := range query {
		params[k] = v
	}
	path, q, err := openapi.MustFind(opID).Request(params)
	if err != nil {
		return nil, err
	}
	resp, err := client.Get(ctx, path, q)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// ── wait and watch ───────────────────────────────────────────────────────────

const defaultWait = 10 * time.Minute

// poller spaces requests: the interval grows while nothing changes, is
// jittered so parallel waits spread out, and honours Retry-After.
type poller struct {
	base, current time.Duration
}

const maxPollInterval = 30 * time.Second

func addIntervalFlag(cmd *cobra.Command) {
	cmd.Flags().Duration("interval", 5*time.Second, "First delay between requests; grows up to 30s")
}

func newPoller(cmd *cobra.Command) (*poller, error) {
	d, _ := cmd.Flags().GetDuration("interval")
	if d < minPoll {
		return nil, errs.Usage("--interval must be at least %s", minPoll)
	}
	return &poller{base: d, current: d}, nil
}

// minPoll is the shortest --interval; tests lower it.
var minPoll = time.Second

func (p *poller) reset() { p.current = p.base }

// wait sleeps before the next request. cause is the failure of the previous
// one, if any.
func (p *poller) wait(ctx context.Context, cause error) error {
	d := p.current + rand.N(p.current/5+1)
	p.current = min(p.current*3/2, max(maxPollInterval, p.base))
	var apiErr *api.APIError
	if errors.As(cause, &apiErr) && apiErr.RetryAfter > d {
		d = apiErr.RetryAfter
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// keepPolling reports whether a failed poll may be repeated.
func keepPolling(ctx context.Context, err error) bool {
	return ctx.Err() == nil && errs.Retryable(err)
}

func newWaitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "wait <investigation-id>", Short: "Wait until an investigation has an answer",
		Long: `Wait until an investigation has an answer, then print its summary.

The answer is ready when the investigation is assessed and no pass is running,
or when it is resolved. "monitoring" is not a final state, but it has an
assessment. Exits 1 if the investigation failed and 9 when --timeout (default
10m) passes first.`,
		Example: "  incidentflow investigation wait <investigation-id> --timeout 120s -o json",
		Args:    exactArgs("investigation_id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := newPoller(cmd)
			if err != nil {
				return err
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if _, ok := ctx.Deadline(); !ok {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, defaultWait)
				defer cancel()
			}
			last := ""
			for {
				raw, err := getInvestigationPart(ctx, client, investigationSummary.op, args[0], nil)
				if err != nil && !keepPolling(ctx, err) {
					return waitError(ctx, err, last)
				}
				if err == nil {
					o, perr := parseObject(raw)
					if perr != nil {
						return perr
					}
					status := o.str("investigation", "status")
					if state := joinNonEmpty(", ", status, o.str("active_pass")); state != last {
						if last != "" {
							p.reset()
						}
						last = state
						output.Step("Investigation is " + output.Line(state))
					}
					assessed := o.str("investigation", "assessed_at") != "" && o.str("active_pass") == ""
					if assessed || status == "resolved" || status == "failed" {
						if err := investigationSummary.printDocument(nil, raw, view{}); err != nil {
							return err
						}
						if status == "failed" {
							return errs.New(errs.General, "investigation_failed", "the investigation failed")
						}
						return nil
					}
				}
				if werr := p.wait(ctx, err); werr != nil {
					return waitError(ctx, werr, last)
				}
			}
		},
	}
	addIntervalFlag(cmd)
	annotate(cmd, operationAnnotation, investigationSummary.op)
	annotate(cmd, effectAnnotation, effectRead)
	return cmd
}

func waitError(ctx context.Context, err error, last string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errs.New(errs.Timeout, "wait_timeout", "no answer in time; the investigation is %s", cmpOr(output.Line(last), "in an unknown state"))
	}
	return err
}

func newWatchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "watch <investigation-id>", Short: "Print events of an investigation as they arrive",
		Long: `Print events of an investigation as they arrive, as text or JSON lines.

Starts with the latest events and ends when the investigation is resolved or
failed, at --timeout, or with Ctrl+C.`,
		Args: exactArgs("investigation_id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := newPoller(cmd)
			if err != nil {
				return err
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			return watchEvents(cmd.Context(), client, p, args[0])
		},
	}
	addIntervalFlag(cmd)
	annotate(cmd, operationAnnotation, "listInvestigationEvents")
	annotate(cmd, itemsAnnotation, "items")
	annotate(cmd, effectAnnotation, effectRead)
	annotate(cmd, formatsAnnotation, output.FormatText+","+output.FormatJSONL)
	return cmd
}

func watchEvents(ctx context.Context, client *api.Client, p *poller, id string) error {
	query := url.Values{"window": {"latest"}, "limit": {"50"}}
	seen := map[string]bool{}
	for {
		raw, err := getInvestigationPart(ctx, client, "listInvestigationEvents", id, query)
		if err != nil && !keepPolling(ctx, err) {
			return err
		}
		if err == nil {
			var body struct {
				Status string            `json:"status"`
				Items  []json.RawMessage `json:"items"`
				Page   struct {
					HasMoreAfter bool    `json:"has_more_after"`
					LastCursor   *string `json:"last_cursor"`
				} `json:"page"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				return invalidList("items")
			}
			fresh := 0
			for _, item := range body.Items {
				eventID := itemID(item, "id")
				if seen[eventID] {
					continue
				}
				seen[eventID] = true
				fresh++
				if output.IsJSON() {
					if err := output.Document(item, true); err != nil {
						return err
					}
					continue
				}
				o, err := parseObject(item)
				if err != nil {
					return err
				}
				fmt.Fprintf(output.Out(), "%s  %s\n", when(o.str("occurred_at")), output.Line(joinNonEmpty(": ", o.str("type"), o.str("summary"))))
			}
			if body.Page.LastCursor != nil {
				query = url.Values{"after": {*body.Page.LastCursor}, "limit": {"200"}}
			}
			if body.Page.HasMoreAfter && fresh > 0 {
				continue
			}
			if body.Status == "resolved" || body.Status == "failed" {
				output.Info("Investigation is " + body.Status + ".")
				return nil
			}
			if fresh > 0 {
				p.reset()
			}
		}
		if err := p.wait(ctx, err); err != nil {
			return err
		}
	}
}

// ── recheck and continue ─────────────────────────────────────────────────────

func newPassCmd(mode string) *cobra.Command {
	short, long, op := "Check again whether the problem is still there", `Check again whether the problem is still there.

Starts a background pass that reads the current state of the affected
resources and updates the investigation.`, "recheckInvestigation"
	effect := "starts a background pass that reads live cluster state and updates the investigation"
	if mode == "continue" {
		short, long, op = "Collect more evidence and reassess", `Collect more evidence and reassess.

Starts a background pass that collects additional evidence, may call the AI
model of the workspace, and updates the assessment.`, "continueInvestigation"
		effect = "starts a background pass that collects evidence, may use the AI model and updates the assessment"
	}
	cmd := &cobra.Command{
		Use: mode + " <investigation-id>", Short: short,
		Long: long + `

The request is recorded with your account. It is sent once and never retried.
If a pass is already running, nothing is started and the command exits 6.
Use ` + "`investigation wait`" + ` for the result.`,
		Example: fmt.Sprintf("  incidentflow investigation %s <investigation-id> --yes && incidentflow investigation wait <investigation-id>", mode),
		Args:    exactArgs("investigation_id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			operation := openapi.MustFind(op)
			path, _, err := operation.Request(url.Values{"investigation_id": args})
			if err != nil {
				return err
			}
			var body any
			if mode == "continue" {
				if reason, _ := cmd.Flags().GetString("reason"); reason != "" {
					body = map[string]string{"reason": reason}
				} else {
					body = struct{}{}
				}
			}
			cfg, client, err := authClient()
			if err != nil {
				return err
			}
			if err := confirm(cmd, fmt.Sprintf("Start a %s pass of investigation %s (%s)?", mode, args[0], cfg.APIURL)); err != nil {
				return err
			}
			resp, err := client.Send(cmd.Context(), operation.Method, path, body)
			if err != nil {
				return err
			}
			o, err := parseObject(resp.Body)
			if err != nil {
				return err
			}
			if output.IsJSON() {
				if err := output.Document(resp.Body, false); err != nil {
					return err
				}
			}
			if !o.flag("accepted") {
				return errs.New(errs.Conflict, cmpOr(o.str("reason"), "not_accepted"), "nothing was started: %s",
					strings.ReplaceAll(cmpOr(o.str("reason"), "the server did not accept the request"), "_", " "))
			}
			output.Done("investigation_pass_started", fmt.Sprintf("Pass started. Wait for the result with:\n  incidentflow investigation wait %s", args[0]),
				output.Fields{"investigation_id": args[0], "mode": mode, "job_id": o.str("job_id")})
			return nil
		},
	}
	if mode == "continue" {
		cmd.Flags().String("reason", "", "What to look for, saved with the request (up to 1000 characters)")
	}
	addYesFlag(cmd)
	annotate(cmd, operationAnnotation, op)
	annotate(cmd, effectAnnotation, effectWrite)
	annotate(cmd, sideEffects, effect)
	return cmd
}

// ── text ─────────────────────────────────────────────────────────────────────

func printInvestigation(o object) {
	output.Pairs(
		output.Pair{Label: "ID", Value: o.str("id")}, output.Pair{Label: "Incident", Value: o.str("incident_id")},
		output.Pair{Label: "Title", Value: o.str("title")},
		output.Pair{Label: "Status", Value: o.str("status")}, output.Pair{Label: "Severity", Value: o.str("severity")},
		output.Pair{Label: "Needs attention", Value: o.str("needs_attention")},
		output.Pair{Label: "Started", Value: when(o.str("queued_at"))}, output.Pair{Label: "Assessed", Value: when(o.str("assessed_at"))},
		output.Pair{Label: "Resolved", Value: when(o.str("resolved_at"))}, output.Pair{Label: "Stop reason", Value: o.str("stop_reason")},
	)
	paragraph("Summary", o.str("summary"))
	paragraph("Next action", o.str("recommended_action"))
	lines := []string{}
	for _, e := range o.list("evidence") {
		lines = append(lines, joinNonEmpty(" · ", e.str("evidence_id"), e.str("status"), e.str("tool"), e.str("summary")))
	}
	section("Evidence", lines)
}

func printInvestigationSummary(o object) {
	inv := o.obj("investigation")
	output.Pairs(
		output.Pair{Label: "Investigation", Value: inv.str("id")}, output.Pair{Label: "Incident", Value: o.str("incident_id")},
		output.Pair{Label: "Title", Value: inv.str("title")},
		output.Pair{Label: "State", Value: joinNonEmpty(", ", inv.str("status"), inv.str("outcome"))},
		output.Pair{Label: "Running pass", Value: o.str("active_pass")},
		output.Pair{Label: "Impact", Value: inv.str("impact")}, output.Pair{Label: "Confidence", Value: inv.str("confidence")},
		output.Pair{Label: "Needs attention", Value: inv.str("needs_attention")},
		output.Pair{Label: "Evidence", Value: fmt.Sprintf("%s collected, %s succeeded, %s failed", cmpOr(inv.str("evidence", "total"), "0"),
			cmpOr(inv.str("evidence", "succeeded"), "0"), cmpOr(inv.str("evidence", "failed"), "0"))},
		output.Pair{Label: "Services", Value: o.str("affected", "services")}, output.Pair{Label: "Workloads", Value: o.str("affected", "workloads")},
	)
	paragraph("Summary", inv.str("summary"))
	printCauses(o)
	paragraph("Next action", inv.str("recommended_action"))
	printFreshness(o)
}

func printGraph(o object) {
	labels := map[string]string{}
	rows := [][]string{}
	for _, n := range o.list("nodes") {
		labels[n.str("id")] = n.str("label")
		rows = append(rows, []string{n.str("id"), n.str("type"), cmpOr(n.str("label"), n.str("summary"))})
	}
	if len(rows) == 0 {
		output.Info("The graph is empty.")
		return
	}
	_ = output.Table([]string{"NODE", "TYPE", "LABEL"}, rows)
	lines := []string{}
	for _, e := range o.list("edges") {
		lines = append(lines, cmpOr(labels[e.str("source")], e.str("source"))+" → "+cmpOr(labels[e.str("target")], e.str("target"))+" ("+e.str("relation")+")")
	}
	section("Connections", lines)
	if o.flag("truncated") {
		section("Note", []string{"The graph is larger than the server returns at once"})
	}
}

// mermaidEscaper uses Mermaid's numeric entities, so text from alerts and
// logs can neither close a label nor add nodes, links or HTML.
var mermaidEscaper = strings.NewReplacer("#", "#35;", `"`, "#34;", "<", "#60;", ">", "#62;", "`", "#96;", "&", "#38;",
	"[", "#91;", "]", "#93;", "{", "#123;", "}", "#125;", "|", "#124;", "\\", "#92;", ";", "#59;", "%", "#37;")

func mermaidText(s string) string {
	return mermaidEscaper.Replace(output.Truncate(output.Line(s), 80))
}

func printMermaid(o object) {
	w := output.Out()
	fmt.Fprintln(w, "flowchart TD")
	ids := map[string]string{}
	for i, n := range o.list("nodes") {
		id := fmt.Sprintf("n%d", i)
		ids[n.str("id")] = id
		fmt.Fprintf(w, "  %s[\"%s\"]\n", id, mermaidText(joinNonEmpty(": ", n.str("type"), cmpOr(n.str("label"), n.str("summary")))))
	}
	for _, e := range o.list("edges") {
		from, to := ids[e.str("source")], ids[e.str("target")]
		if from == "" || to == "" {
			continue
		}
		if rel := mermaidText(e.str("relation")); rel != "" {
			fmt.Fprintf(w, "  %s -->|\"%s\"| %s\n", from, rel, to)
		} else {
			fmt.Fprintf(w, "  %s --> %s\n", from, to)
		}
	}
}
