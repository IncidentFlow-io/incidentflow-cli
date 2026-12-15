package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/pmezard/go-difflib/difflib"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

var knowledgeCompact = []string{"id", "type", "title", "service", "score", "updated_at", "preview"}

func newKnowledgeCmd() *cobra.Command {
	cmd := group("knowledge", "Search and manage knowledge", "kb")
	cmd.Long = `Search and manage the private knowledge of the current workspace.

Every command reads and writes this workspace only. Nothing here can publish a
document outside it.

Documents are Markdown. A file may start with the fields of the document:

  ---
  title: EKS DNS troubleshooting
  type: runbook
  service: coredns
  tags: [dns, eks]
  ---`
	id := []string{"entry_id"}
	scopeFilters := []filter{
		{flag: "type", param: "types", usage: "Document types, comma-separated", values: append(documentTypes(), "deployment")},
		{flag: "service", param: "service", usage: "Service"},
		{flag: "cluster", param: "cluster", usage: "Cluster"},
		{flag: "namespace", param: "namespace", usage: "Kubernetes namespace"},
	}
	cmd.AddCommand(
		(&resource{
			use: "search <query>", short: "Search documents by meaning or words",
			long: `Search documents by meaning or words, best match first.

Returns short previews; use ` + "`knowledge get`" + ` with the ID column for the full
document. Rows are ranked by relevance plus a bonus for the document type and
freshness, so SCORE (the plain similarity) does not always decrease down the
list. A score is only comparable within one result list. If the search index is
down the command exits 10 instead of reporting that nothing was found.`,
			example: `  incidentflow knowledge search "CrashLoopBackOff" --limit 5
  incidentflow knowledge search OOMKilled --mode keyword --compact -o json`,
			op: "searchKnowledge", args: []string{"q"},
			filters: append([]filter{{flag: "mode", param: "mode", usage: "Search by meaning or by words"}}, scopeFilters...),
			compact: knowledgeCompact,
			list: &list{
				key: "items", noun: "documents", id: "id", limit: true, check: searchAvailable,
				columns: []column{col("ID", "id"), col("TYPE", "type"), {"SCORE", shortScore}, timeCol("UPDATED", "updated_at"), col("TITLE", "title")},
			},
		}).command(),
		(&resource{
			use: "get <knowledge-id>", short: "Show one document", op: "getKnowledge", args: id,
			long: `Show one document. --output markdown prints only its text.

The id is the document's UUID (the ID column of search and list), its document
id (the id it was saved with), or its exact title, case ignored. When a document
id or title names several documents the command exits 6 and lists their UUIDs;
use one of those.`,
			example: `  incidentflow knowledge get 3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c
  incidentflow knowledge get coredns-timeouts -o markdown > runbook.md
  incidentflow knowledge get "CoreDNS timeouts"`,
			compact: []string{"id", "type", "title", "service", "cluster", "namespace", "severity", "status", "tags",
				"updated_at", "review.state", "text"},
			text: printDocumentText,
			markdown: func(o object) error {
				_, err := fmt.Fprintln(output.Out(), strings.TrimRight(output.Clean(o.str("text")), "\n"))
				return err
			},
		}).command(),
		(&resource{
			use: "list", short: "List documents", op: "listKnowledge",
			filters: append(slices.Clone(scopeFilters),
				filter{flag: "tag", param: "tags", usage: "Tags, comma-separated"},
				filter{flag: "severity", param: "severity", usage: "Severity"},
				filter{flag: "status", param: "status", usage: "Status"},
				filter{flag: "provenance", param: "provenance", usage: "Origin"},
				filter{flag: "review", param: "review", usage: "Review state"},
				filter{flag: "usage", param: "usage", usage: "Use by investigations"},
				filter{flag: "updated", param: "updated", usage: "Updated within"},
				filter{flag: "search", param: "q", usage: "Words in the title or text"},
				filter{flag: "sort", param: "sort", usage: "Sort by"},
				filter{flag: "direction", param: "direction", usage: "Sort direction"},
				filter{flag: "include-archived", param: "include_archived", usage: "Include archived documents"},
			),
			compact: []string{"id", "type", "title", "service", "tags", "updated_at"},
			list: &list{
				key: "items", noun: "documents", id: "id", limit: true, paging: pagingOffset, total: true,
				columns: []column{col("ID", "id"), col("TYPE", "type"), timeCol("UPDATED", "updated_at"), col("SERVICE", "service"), col("TITLE", "title")},
			},
		}).command(),
		newCreateCmd(), newUpdateCmd(), newExportCmd(), newValidateCmd(), newDiffCmd(),
	)
	return cmd
}

func documentTypes() []string {
	var out []string
	for _, v := range openapi.MustFind("createKnowledge").Body().Property("type").Enum {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

func shortScore(o object) string {
	n, ok := o.at("score").(json.Number)
	if !ok {
		return ""
	}
	f, err := n.Float64()
	if err != nil {
		return n.String()
	}
	return fmt.Sprintf("%.2f", f)
}

// searchAvailable turns "the index is down" into an error: an empty list
// would read as "there is no such document".
func searchAvailable(doc []member) error {
	var status, message string
	for _, m := range doc {
		switch m.key {
		case "search_status":
			_ = json.Unmarshal(m.value, &status)
		case "search_message":
			_ = json.Unmarshal(m.value, &message)
		}
	}
	if status != "unavailable" {
		return nil
	}
	return errs.New(errs.IntegrationUnavailable, "knowledge_search_unavailable",
		"%s. Nothing was searched; try --mode keyword", strings.TrimSuffix(cmpOr(output.Line(message), "semantic search is unavailable"), "."))
}

func printDocumentText(o object) {
	output.Pairs(
		output.Pair{Label: "ID", Value: o.str("id")}, output.Pair{Label: "Title", Value: o.str("title")},
		output.Pair{Label: "Type", Value: o.str("type")}, output.Pair{Label: "Service", Value: o.str("service")},
		output.Pair{Label: "Cluster", Value: o.str("cluster")}, output.Pair{Label: "Namespace", Value: o.str("namespace")},
		output.Pair{Label: "Tags", Value: o.str("tags")}, output.Pair{Label: "Review", Value: o.str("review", "state")},
		output.Pair{Label: "Updated", Value: when(o.str("updated_at"))},
	)
	fmt.Fprintf(output.Out(), "\n%s\n", strings.TrimRight(output.Clean(o.str("text")), "\n"))
}

// ── documents as files ───────────────────────────────────────────────────────

// document is the editable part of a knowledge entry. Pointers tell "not
// given" from "empty", so an update keeps what the user did not mention.
type document struct {
	ID         *string  `yaml:"id,omitempty" json:"-"`
	Title      *string  `yaml:"title,omitempty" json:"title,omitempty"`
	Type       *string  `yaml:"type,omitempty" json:"type,omitempty"`
	DocumentID *string  `yaml:"document_id,omitempty" json:"document_id,omitempty"`
	Service    *string  `yaml:"service,omitempty" json:"service,omitempty"`
	Cluster    *string  `yaml:"cluster,omitempty" json:"cluster,omitempty"`
	Namespace  *string  `yaml:"namespace,omitempty" json:"namespace,omitempty"`
	Severity   *string  `yaml:"severity,omitempty" json:"severity,omitempty"`
	Status     *string  `yaml:"status,omitempty" json:"status,omitempty"`
	Tags       []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	StartedAt  *string  `yaml:"started_at,omitempty" json:"started_at,omitempty"`
	UpdatedAt  *string  `yaml:"updated_at,omitempty" json:"-"`
	Text       string   `yaml:"-" json:"text"`
}

// fields pairs the plain text fields with their flag names.
func (d *document) fields() []struct {
	name string
	ptr  **string
} {
	return []struct {
		name string
		ptr  **string
	}{
		{"title", &d.Title}, {"type", &d.Type}, {"document-id", &d.DocumentID}, {"service", &d.Service}, {"cluster", &d.Cluster},
		{"namespace", &d.Namespace}, {"severity", &d.Severity}, {"status", &d.Status},
	}
}

func textLimit(op, field string) int {
	if s := openapi.MustFind(op).Body().Property(field); s != nil && s.MaxLength != nil {
		return *s.MaxLength
	}
	return 0
}

// maxFileBytes is enough for the longest document in any script.
const maxFileBytes = 1 << 20

func readDocument(ctx context.Context, path string) (*document, error) {
	var raw []byte
	var err error
	if path == "-" {
		if output.Interactive() {
			output.Info("Reading the document from stdin; finish with Ctrl+D.")
		}
		type result struct {
			b   []byte
			err error
		}
		done := make(chan result, 1)
		go func() {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, maxFileBytes+1))
			done <- result{b, err}
		}()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-done:
			raw, err = r.b, r.err
		}
	} else {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			raw, err = io.ReadAll(io.LimitReader(f, maxFileBytes+1))
			_ = f.Close()
		}
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errs.Usage("file %s does not exist", path)
		}
		return nil, errs.Usage("cannot read %s: %v", path, err)
	}
	if len(raw) > maxFileBytes {
		return nil, errs.Usage("%s is larger than %d KiB", path, maxFileBytes>>10)
	}
	if !utf8.Valid(raw) {
		return nil, errs.Usage("%s is not UTF-8 text", path)
	}
	return parseDocument(raw)
}

// parseDocument splits optional YAML front matter from the Markdown text.
func parseDocument(raw []byte) (*document, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	d := &document{Text: string(raw)}
	rest, ok := bytes.CutPrefix(raw, []byte("---\n"))
	if !ok {
		return d, nil
	}
	head, body, ok := bytes.Cut(rest, []byte("\n---\n"))
	if !ok {
		if head, ok = bytes.CutSuffix(rest, []byte("\n---")); !ok {
			return d, nil // a horizontal rule, not front matter
		}
	}
	parsed := &document{}
	dec := yaml.NewDecoder(bytes.NewReader(head))
	dec.KnownFields(true)
	if err := dec.Decode(parsed); err != nil {
		var any map[string]any
		if yaml.Unmarshal(head, &any) != nil || len(any) == 0 {
			return d, nil
		}
		return nil, errs.Usage("unsupported front matter: %v. Supported fields: id, title, type, document_id, service, cluster, namespace, severity, status, tags, started_at, updated_at", err)
	}
	parsed.Text = strings.TrimLeft(string(body), "\n")
	return parsed, nil
}

func addDocumentFlags(cmd *cobra.Command, create bool) {
	f := cmd.Flags()
	f.SortFlags = false
	f.StringP("file", "f", "", "Markdown file, or - for stdin (required)")
	_ = cmd.MarkFlagRequired("file")
	f.String("title", "", "Title")
	if create {
		f.String("type", "", "Type: "+strings.Join(documentTypes(), ", ")+" (default knowledge)")
		_ = f.SetAnnotation("type", paramAnnotation, append([]string{"type"}, documentTypes()...))
		f.String("document-id", "", "Stable ID of your own; required for incident documents")
	}
	f.String("service", "", "Service")
	f.String("cluster", "", "Cluster")
	f.String("namespace", "", "Kubernetes namespace")
	f.String("severity", "", "Severity")
	f.String("status", "", "Status")
	f.StringSlice("tag", nil, "Tags, comma-separated")
}

// documentFromFlags reads --file; flags win over the file's front matter.
func documentFromFlags(cmd *cobra.Command) (*document, error) {
	f := cmd.Flags()
	path, _ := f.GetString("file")
	d, err := readDocument(cmd.Context(), path)
	if err != nil {
		return nil, err
	}
	for _, field := range d.fields() {
		if fl := f.Lookup(field.name); fl != nil && fl.Changed {
			v := fl.Value.String()
			*field.ptr = &v
		}
	}
	if f.Changed("tag") {
		d.Tags, _ = f.GetStringSlice("tag")
	}
	return d, nil
}

// problems checks a document against the limits of the published schema.
func (d *document) problems(op string) []string {
	out := []string{}
	body := openapi.MustFind(op).Body()
	if d.Title == nil || strings.TrimSpace(*d.Title) == "" {
		out = append(out, "title is required: use --title or front matter")
	}
	if strings.TrimSpace(d.Text) == "" {
		out = append(out, "text is empty")
	} else if n, limit := utf8.RuneCountInString(d.Text), textLimit(op, "text"); limit > 0 && n > limit {
		out = append(out, fmt.Sprintf("text has %d characters, the limit is %d", n, limit))
	}
	for _, field := range d.fields() {
		if *field.ptr == nil {
			continue
		}
		name := strings.ReplaceAll(field.name, "-", "_")
		if limit := textLimit(op, name); limit > 0 && utf8.RuneCountInString(**field.ptr) > limit {
			out = append(out, fmt.Sprintf("%s is longer than %d characters", name, limit))
		}
	}
	if d.Type != nil && body.Property("type") != nil {
		if !slices.Contains(documentTypes(), *d.Type) {
			out = append(out, fmt.Sprintf("unknown type %q: allowed values: %s", *d.Type, strings.Join(documentTypes(), ", ")))
		}
		if *d.Type == "incident" && (d.DocumentID == nil || *d.DocumentID == "") {
			out = append(out, "an incident document needs document_id")
		}
	}
	if tags := body.Property("tags"); tags != nil && tags.MaxItems != nil && len(d.Tags) > *tags.MaxItems {
		out = append(out, fmt.Sprintf("%d tags, the limit is %d", len(d.Tags), *tags.MaxItems))
	}
	if d.StartedAt != nil {
		if _, err := time.Parse(time.RFC3339, *d.StartedAt); err != nil {
			out = append(out, "started_at must be RFC 3339, e.g. 2026-12-13T12:00:00Z")
		}
	}
	return out
}

func invalidDocument(problems []string) error {
	return errs.New(errs.InvalidArgument, "invalid_document", "invalid document:\n  - %s", strings.Join(problems, "\n  - "))
}

func newCreateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "create", Short: "Create a document", Args: exactArgs(),
		Long: `Create a document in the private knowledge of the current workspace.

Never overwrites: if the document exists already, the command exits 6.`,
		Example: `  incidentflow knowledge create --title "EKS DNS troubleshooting" --type runbook --file runbook.md
  cat runbook.md | incidentflow knowledge create --title "Kubernetes troubleshooting" --file -`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := documentFromFlags(cmd)
			if err != nil {
				return err
			}
			if d.Type == nil {
				kind := "knowledge"
				d.Type = &kind
			}
			if p := d.problems("createKnowledge"); len(p) > 0 {
				return invalidDocument(p)
			}
			if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
				return printDryRun(d, "The document is valid. Nothing was sent.")
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			op := openapi.MustFind("createKnowledge")
			resp, err := client.Send(cmd.Context(), op.Method, op.Path, d)
			return printWrite(resp, err)
		},
	}
	addDocumentFlags(cmd, true)
	cmd.Flags().Bool("dry-run", false, "Check the document without saving it; -o json prints the request")
	annotate(cmd, operationAnnotation, "createKnowledge")
	annotate(cmd, effectAnnotation, effectWrite)
	annotate(cmd, sideEffects, "stores a new document in the workspace's private knowledge")
	return cmd
}

func printDryRun(v any, note string) error {
	if output.IsJSON() {
		return output.JSON(map[string]any{"dry_run": true, "request": v})
	}
	output.Info(note)
	return nil
}

func printWrite(resp *api.Response, err error) error {
	if err != nil {
		return err
	}
	if output.IsJSON() {
		return output.Document(resp.Body, false)
	}
	o, err := parseObject(resp.Body)
	if err != nil {
		return err
	}
	output.Done("knowledge_saved", "Document "+cmpOr(o.str("operation"), "saved"), output.Fields{"entry_id": o.str("entry_id")})
	fmt.Fprintln(output.Out(), output.Line(o.str("entry_id")))
	return nil
}

func getEntry(ctx context.Context, client *api.Client, id string) (object, error) {
	path, _, err := openapi.MustFind("getKnowledge").Request(url.Values{"entry_id": {id}})
	if err != nil {
		return nil, err
	}
	resp, err := client.Get(ctx, path, nil)
	if err != nil {
		return nil, err
	}
	return parseObject(resp.Body)
}

// storedDocument is the editable part of a fetched entry.
func storedDocument(o object) *document {
	ptr := func(path ...string) *string {
		if s := o.str(path...); s != "" {
			return &s
		}
		return nil
	}
	d := &document{ID: ptr("id"), Title: ptr("title"), Type: ptr("type"), DocumentID: ptr("document_id"), Service: ptr("service"),
		Cluster: ptr("cluster"), Namespace: ptr("namespace"), Severity: ptr("severity"), Status: ptr("status"),
		StartedAt: ptr("metadata", "started_at"), UpdatedAt: ptr("updated_at"), Text: o.str("text")}
	tags, _ := o.at("tags").([]any)
	for _, t := range tags {
		d.Tags = append(d.Tags, text(t))
	}
	return d
}

// merge applies the fields given by the user on top of the stored document.
func (d *document) merge(stored *document) (*document, error) {
	if d.ID != nil && stored.ID != nil && *d.ID != *stored.ID {
		return nil, errs.New(errs.Conflict, "wrong_document", "the file belongs to document %s, not %s", *d.ID, *stored.ID)
	}
	if d.Type != nil && stored.Type != nil && *d.Type != *stored.Type {
		return nil, errs.Usage("the type of a document cannot be changed (%s)", *stored.Type)
	}
	m := *stored
	theirs := m.fields()
	for i, f := range d.fields() {
		if *f.ptr != nil {
			*theirs[i].ptr = *f.ptr
		}
	}
	if d.Tags != nil {
		m.Tags = d.Tags
	}
	if d.StartedAt != nil {
		m.StartedAt = d.StartedAt
	}
	m.Text = d.Text
	return &m, nil
}

func newUpdateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "update <knowledge-id>", Short: "Replace the text of a document", Args: exactArgs("knowledge_id"),
		Long: `Replace the text of a document, and the fields given as flags or front matter.
Other fields keep their values.

If somebody else changed the document in the meantime, nothing is saved and the
command exits 6. For a file made with ` + "`knowledge export`" + ` that means any change
since the export.`,
		Example: `  incidentflow knowledge export <knowledge-id> --file runbook.md
  incidentflow knowledge diff <knowledge-id> --file runbook.md
  incidentflow knowledge update <knowledge-id> --file runbook.md`,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := documentFromFlags(cmd)
			if err != nil {
				return err
			}
			if strings.TrimSpace(d.Text) == "" {
				return invalidDocument([]string{"text is empty"})
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			entry, err := getEntry(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			stored := storedDocument(entry)
			merged, err := d.merge(stored)
			if err != nil {
				return err
			}
			if p := merged.problems("updateKnowledge"); len(p) > 0 {
				return invalidDocument(p)
			}
			expected := stored.UpdatedAt
			if d.UpdatedAt != nil {
				expected = d.UpdatedAt // the revision the file was exported from
			}
			if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
				diff, err := documentDiff(stored, merged)
				if err != nil {
					return err
				}
				return printDiff(args[0], diff)
			}
			merged.Type, merged.DocumentID = nil, nil // not editable
			b, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			var body map[string]any
			if err := json.Unmarshal(b, &body); err != nil {
				return err
			}
			body["expected_updated_at"] = expected
			// The argument may be a document id or title; writes need the entry UUID.
			entryID := cmpOr(entry.str("id"), args[0])
			path, _, err := openapi.MustFind("updateKnowledge").Request(url.Values{"entry_id": {entryID}})
			if err != nil {
				return err
			}
			resp, err := client.Send(cmd.Context(), http.MethodPut, path, body)
			return printWrite(resp, err)
		},
	}
	addDocumentFlags(cmd, false)
	cmd.Flags().Bool("dry-run", false, "Print what would change without saving")
	annotate(cmd, operationAnnotation, "updateKnowledge,getKnowledge")
	annotate(cmd, effectAnnotation, effectWrite)
	annotate(cmd, sideEffects, "replaces the text of a document in the workspace's private knowledge")
	return cmd
}

// render writes a document as a file that create and update accept.
func (d *document) render() ([]byte, error) {
	head, err := yaml.Marshal(d)
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "---\n%s---\n\n%s\n", head, strings.TrimRight(d.Text, "\n")), nil
}

func newExportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "export <knowledge-id>", Short: "Write a document as a Markdown file", Args: exactArgs("knowledge_id"),
		Long: `Write a document as Markdown with its fields as front matter, to stdout or
--file. The result can be edited and passed to ` + "`knowledge update`" + `.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			path, _ := cmd.Flags().GetString("file")
			force, _ := cmd.Flags().GetBool("force")
			if path != "" && !force {
				if _, err := os.Lstat(path); err == nil {
					return errs.New(errs.Conflict, "file_exists", "%s already exists; use --force to overwrite it", path)
				}
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			entry, err := getEntry(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			b, err := storedDocument(entry).render()
			if err != nil {
				return err
			}
			if path == "" {
				_, err = io.WriteString(output.Out(), output.Clean(string(b)))
				return err
			}
			flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
			if force {
				flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
			}
			f, err := os.OpenFile(path, flags, 0o600)
			if err != nil {
				return fmt.Errorf("writing %s: %w", path, err)
			}
			_, err = f.Write(b)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return fmt.Errorf("writing %s: %w", path, err)
			}
			output.Done("knowledge_exported", "Saved to "+path, output.Fields{"file": path})
			return nil
		},
	}
	cmd.Flags().StringP("file", "f", "", "Write to this file instead of stdout")
	cmd.Flags().Bool("force", false, "Overwrite an existing file")
	annotate(cmd, operationAnnotation, "getKnowledge")
	annotate(cmd, effectAnnotation, effectRead)
	annotate(cmd, formatsAnnotation, output.FormatText+","+output.FormatMarkdown)
	annotate(cmd, outputAnnotation, "markdown")
	return cmd
}

func newValidateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "validate", Short: "Check a document file without sending it", Args: exactArgs(),
		Long: `Check a document file against the limits of the API. Works offline.

Exits 2 when the document is invalid; with --output json the report is printed
in that case too.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := documentFromFlags(cmd)
			if err != nil {
				return err
			}
			problems := d.problems("createKnowledge")
			if output.IsJSON() {
				if err := output.JSON(map[string]any{"valid": len(problems) == 0, "errors": problems}); err != nil {
					return err
				}
			}
			if len(problems) > 0 {
				return invalidDocument(problems)
			}
			output.Done("knowledge_valid", "The document is valid", nil)
			return nil
		},
	}
	addDocumentFlags(cmd, true)
	annotate(cmd, effectAnnotation, effectLocal)
	annotate(cmd, outputAnnotation, "valid,errors")
	return cmd
}

func newDiffCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "diff <knowledge-id>", Short: "Compare a file with the stored document", Args: exactArgs("knowledge_id"),
		Long: `Show what ` + "`knowledge update`" + ` with the same arguments would change.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := documentFromFlags(cmd)
			if err != nil {
				return err
			}
			_, client, err := authClient()
			if err != nil {
				return err
			}
			entry, err := getEntry(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			stored := storedDocument(entry)
			merged, err := d.merge(stored)
			if err != nil {
				return err
			}
			diff, err := documentDiff(stored, merged)
			if err != nil {
				return err
			}
			return printDiff(args[0], diff)
		},
	}
	addDocumentFlags(cmd, false)
	annotate(cmd, operationAnnotation, "getKnowledge")
	annotate(cmd, effectAnnotation, effectRead)
	annotate(cmd, outputAnnotation, "id,changed,diff")
	return cmd
}

func documentDiff(stored, merged *document) (string, error) {
	a, err := stored.render()
	if err != nil {
		return "", err
	}
	b, err := merged.render()
	if err != nil {
		return "", err
	}
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(string(a)), B: difflib.SplitLines(string(b)),
		FromFile: "stored", ToFile: "file", Context: 3,
	})
}

func printDiff(id, diff string) error {
	if output.IsJSON() {
		return output.JSON(map[string]any{"id": id, "changed": diff != "", "diff": diff})
	}
	if diff == "" {
		output.Info("No changes.")
		return nil
	}
	_, err := io.WriteString(output.Out(), output.Clean(diff))
	return err
}
