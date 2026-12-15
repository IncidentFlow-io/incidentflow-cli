package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// A resource is a read-only command over one published operation. The server
// decides everything about the data; a resource only says how to ask for it
// and how to print it.
type resource struct {
	use     string
	aliases []string
	short   string
	long    string
	example string
	op      string
	// args are path parameters, in the order of the command's arguments.
	args    []string
	filters []filter
	// compact is the reduced set of fields of --compact: of one item for
	// lists, of the document otherwise. Empty means --compact is not offered
	// unless compactParams is set.
	compact []string
	// compactParams are sent to the server with --compact.
	compactParams url.Values
	// list is set for collections.
	list *list
	// text prints one document; nil prints its top-level values.
	text func(doc object)
	// textCmd is text for commands whose flags change it.
	textCmd func(cmd *cobra.Command, doc object)
	// markdown prints one document with --output markdown.
	markdown func(doc object) error
	// flags adds flags that are not plain parameters; params reads them.
	flags  func(cmd *cobra.Command)
	params func(cmd *cobra.Command, q url.Values) error
}

// filter maps a flag to a query parameter of the operation.
type filter struct {
	flag, param, usage string
	// values documents a free-form parameter's known values. They are
	// checked here because the server answers an unknown one with an empty
	// list, which looks like "nothing found".
	values []string
}

type paging int

const (
	pagingNone paging = iota
	pagingOffset
)

type list struct {
	key     string
	noun    string
	columns []column
	paging  paging
	// total: the server can count matches, so --count is offered.
	total bool
	// counted lists always report a total. A server that does not is older: it
	// ignores limit and offset and cuts the list without saying so.
	counted bool
	// confirm lists filters an older server ignores silently. They are used
	// only when the response says they were applied.
	confirm []string
	id      string
	empty   string
	limit   bool
	// drop names parts of the response that have their own command.
	drop []string
	// check rejects an answer the server marked as unusable.
	check func(doc []member) error
}

type column struct {
	title string
	value func(object) string
}

// appliedFilters is the response header that lists recognized filters.
const appliedFilters = "X-IncidentFlow-Applied-Filters"

// includeTotal is sent by the CLI itself, not by a flag.
const includeTotal = "include_total"

// maxAll bounds --all: a runaway export is a mistake, not a use case.
const maxAll = 100_000

func (r *resource) command() *cobra.Command {
	op := openapi.MustFind(r.op)
	cmd := &cobra.Command{
		Use: r.use, Aliases: r.aliases, Short: r.short, Long: r.long, Example: r.example,
		Args: exactArgs(r.args...),
		RunE: r.run,
	}
	for _, name := range r.args {
		if op.Param(name) == nil {
			panic(r.op + " has no parameter " + name)
		}
	}
	annotate(cmd, operationAnnotation, r.op)
	annotate(cmd, effectAnnotation, effectRead)
	formats := []string{output.FormatText, output.FormatJSON}
	f := cmd.Flags()
	f.SortFlags = false
	for _, fl := range r.filters {
		fl.add(cmd, op)
	}
	if r.flags != nil {
		r.flags(cmd)
	}
	if r.list != nil {
		formats = append(formats, output.FormatJSONL)
		annotate(cmd, itemsAnnotation, r.list.key)
		r.list.addFlags(cmd, op)
	}
	f.String("fields", "", "Keep only these fields, comma-separated; nested as a.b")
	if len(r.compact) > 0 || r.compactParams != nil {
		f.Bool("compact", false, "Short JSON for scripts and AI agents")
		annotate(cmd, compactAnnotation, strings.Join(r.compact, ","))
	}
	if r.markdown != nil {
		formats = append(formats, output.FormatMarkdown)
	}
	annotate(cmd, formatsAnnotation, strings.Join(formats, ","))
	return cmd
}

func (l *list) addFlags(cmd *cobra.Command, op *openapi.Operation) {
	f := cmd.Flags()
	if p := op.Param("limit"); p != nil && l.limit {
		_, maximum := p.Bounds()
		f.Int("limit", 0, limitUsage(l, int(*maximum)))
	}
	if l.paging == pagingOffset {
		f.Int("offset", 0, fmt.Sprintf("Number of %s to skip", l.noun))
	}
	if l.paging != pagingNone {
		f.Bool("all", false, "Fetch every page")
	}
	if l.total {
		f.Bool("count", false, "Print only the number of matches")
	}
	if l.id != "" {
		f.BoolP("quiet", "q", false, "Print only full IDs, one per line")
	}
}

func limitUsage(l *list, maximum int) string {
	s := "Maximum number of " + l.noun
	if l.paging == pagingNone {
		s += fmt.Sprintf(", up to %d", maximum)
	}
	return s
}

func (fl filter) add(cmd *cobra.Command, op *openapi.Operation) {
	p := op.Param(fl.param)
	if p == nil {
		panic(op.ID + " has no parameter " + fl.param)
	}
	usage := fl.usage
	if c := fl.choices(p); len(c) > 0 {
		usage += ": " + strings.Join(c, ", ")
	}
	switch p.Type() {
	case "array":
		cmd.Flags().StringSlice(fl.flag, nil, usage)
	case "boolean":
		cmd.Flags().Bool(fl.flag, false, usage)
	case "integer":
		cmd.Flags().Int(fl.flag, 0, usage)
	default:
		cmd.Flags().String(fl.flag, "", usage)
	}
	_ = cmd.Flags().SetAnnotation(fl.flag, paramAnnotation, append([]string{fl.param}, fl.values...))
}

func (fl filter) choices(p *openapi.Param) []string {
	if len(fl.values) > 0 {
		return fl.values
	}
	return p.Choices()
}

func (fl filter) read(cmd *cobra.Command, op *openapi.Operation, q url.Values) error {
	f := cmd.Flags().Lookup(fl.flag)
	if !f.Changed {
		return nil
	}
	var values []string
	if f.Value.Type() == "stringSlice" {
		values, _ = cmd.Flags().GetStringSlice(fl.flag)
	} else {
		values = []string{strings.TrimSpace(f.Value.String())}
	}
	for _, v := range values {
		if v == "" {
			return errs.Usage("--%s must not be empty", fl.flag)
		}
		if len(fl.values) > 0 && !slices.Contains(fl.values, v) {
			return errs.Usage("invalid --%s %q: allowed values: %s", fl.flag, v, strings.Join(fl.values, ", "))
		}
		if err := op.Param(fl.param).Check(v); err != nil {
			return errs.Usage("--%s: %v", fl.flag, err)
		}
	}
	q[fl.param] = values
	return nil
}

// view is how the result of a command is reduced.
type view struct {
	fields  []string
	compact bool
	count   bool
	quiet   bool
	all     bool
}

func (r *resource) view(cmd *cobra.Command, op *openapi.Operation) (view, error) {
	var v view
	f := cmd.Flags()
	v.compact, _ = f.GetBool("compact")
	v.count, _ = f.GetBool("count")
	v.quiet, _ = f.GetBool("quiet")
	v.all, _ = f.GetBool("all")
	if fl := f.Lookup("fields"); fl.Changed {
		for _, name := range strings.Split(fl.Value.String(), ",") {
			if name = strings.TrimSpace(name); name != "" && !slices.Contains(v.fields, name) {
				v.fields = append(v.fields, name)
			}
		}
		if len(v.fields) == 0 {
			return v, errs.Usage("--fields needs at least one field")
		}
		schema := op.Response()
		if r.list != nil {
			schema = op.Item(r.list.key)
		}
		for _, name := range v.fields {
			if err := schema.CheckField(name); err != nil {
				return v, err
			}
		}
	}

	// Each of these defines the whole output on its own.
	var chosen []string
	for _, c := range []struct {
		on   bool
		name string
	}{
		{v.count, "--count"}, {v.quiet, "--quiet"}, {len(v.fields) > 0, "--fields"}, {v.compact, "--compact"},
	} {
		if c.on {
			chosen = append(chosen, c.name)
		}
	}
	if len(chosen) > 1 {
		return v, errs.Usage("%s cannot be combined", strings.Join(chosen, " and "))
	}
	if (v.count || v.quiet) && output.IsJSON() {
		return v, errs.Usage("%s prints plain text and cannot be combined with --output %s", chosen[0], output.Format())
	}
	if v.compact && !output.IsJSON() {
		return v, errs.Usage("--compact is a JSON representation: add --output json")
	}
	if v.count && (v.all || f.Changed("limit") || f.Changed("offset")) {
		return v, errs.Usage("--count counts every match and cannot be combined with --all, --limit or --offset")
	}
	if v.all && f.Changed("offset") {
		return v, errs.Usage("--all starts from the beginning and cannot be combined with --offset")
	}
	if v.compact && r.compactParams == nil {
		v.fields = r.compact
	}
	return v, nil
}

func (r *resource) run(cmd *cobra.Command, args []string) error {
	op := openapi.MustFind(r.op)
	params := url.Values{}
	for i, name := range r.args {
		params.Set(name, args[i])
	}
	for _, fl := range r.filters {
		if err := fl.read(cmd, op, params); err != nil {
			return err
		}
	}
	v, err := r.view(cmd, op)
	if err != nil {
		return err
	}
	if v.compact {
		for k, values := range r.compactParams {
			params[k] = values
		}
	}
	if r.params != nil {
		if err := r.params(cmd, params); err != nil {
			return err
		}
	}

	if r.list != nil {
		return r.runList(cmd, op, params, v)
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
	return r.printDocument(cmd, resp.Body, v)
}

func (r *resource) printDocument(cmd *cobra.Command, raw []byte, v view) error {
	var err error
	if len(v.fields) > 0 {
		if raw, err = output.Project(raw, v.fields); err != nil {
			return err
		}
	}
	if output.IsJSON() {
		return output.Document(raw, v.compact)
	}
	doc, err := parseObject(raw)
	if err != nil {
		return err
	}
	if len(v.fields) == 0 {
		switch {
		case output.Format() == output.FormatMarkdown:
			return r.markdown(doc)
		case r.textCmd != nil:
			r.textCmd(cmd, doc)
			return nil
		case r.text != nil:
			r.text(doc)
			return nil
		}
	}
	printFields(doc, v.fields)
	return nil
}

// page is one decoded answer of a collection endpoint.
type page struct {
	doc   []member
	items []json.RawMessage
	total *int
	// more is set by lists that say so themselves.
	more *bool
}

func (r *resource) fetch(ctx context.Context, client *api.Client, op *openapi.Operation, params url.Values) (*page, error) {
	path, query, err := op.Request(params)
	if err != nil {
		return nil, err
	}
	resp, err := client.Get(ctx, path, query)
	if err != nil {
		return nil, err
	}
	if err := r.list.checkApplied(query, resp.Header.Get(appliedFilters)); err != nil {
		return nil, err
	}
	p := &page{}
	if p.doc, err = members(resp.Body); err != nil {
		return nil, invalidList(r.list.key)
	}
	found := false
	for _, m := range p.doc {
		switch m.key {
		case r.list.key:
			found = json.Unmarshal(m.value, &p.items) == nil && p.items != nil
		case "total":
			_ = json.Unmarshal(m.value, &p.total)
		case "page":
			var cur struct {
				Before bool `json:"has_more_before"`
				After  bool `json:"has_more_after"`
			}
			if json.Unmarshal(m.value, &cur) == nil {
				more := cur.Before || cur.After
				p.more = &more
			}
		}
	}
	if !found {
		return nil, invalidList(r.list.key)
	}
	if r.list.check != nil {
		if err := r.list.check(p.doc); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func invalidList(key string) error {
	return errs.New(errs.Upstream, "invalid_response", "the server's answer has no %q list", key)
}

// checkApplied refuses a result that a server produced without one of the
// requested filters: it would look filtered and be wrong.
func (l *list) checkApplied(query url.Values, header string) error {
	applied := strings.Split(header, ",")
	for i := range applied {
		applied[i] = strings.TrimSpace(applied[i])
	}
	var missing []string
	for name := range query {
		if slices.Contains(l.confirm, name) && !slices.Contains(applied, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return errs.New(errs.Unsupported, "unsupported_by_server",
		"this IncidentFlow server does not support filtering by %s, so the result would be unfiltered. "+
			"Nothing was printed; run the command without it or update the server", strings.Join(missing, ", "))
}

func (r *resource) runList(cmd *cobra.Command, op *openapi.Operation, params url.Values, v view) error {
	l := r.list
	f := cmd.Flags()
	limit, offset := 0, 0
	if f.Changed("limit") {
		if limit, _ = f.GetInt("limit"); limit < 1 {
			return errs.Usage("--limit must be at least 1")
		}
	}
	if f.Changed("offset") {
		if offset, _ = f.GetInt("offset"); offset < 0 {
			return errs.Usage("--offset must not be negative")
		}
		params.Set("offset", strconv.Itoa(offset))
	}
	maxPage := 0
	if p := op.Param("limit"); p != nil {
		_, maximum := p.Bounds()
		maxPage = int(*maximum)
	}
	canTotal := op.Param(includeTotal) != nil
	if canTotal {
		params.Set(includeTotal, "true")
	}

	_, _, err := op.Request(params) // reject bad arguments before login checks
	if err != nil {
		return err
	}
	_, client, err := authClient()
	if err != nil {
		return err
	}
	ctx := cmd.Context()

	if v.count {
		params.Set("limit", "1")
		p, err := r.fetch(ctx, client, op, params)
		if err != nil {
			return err
		}
		if p.total == nil {
			return errs.New(errs.Unsupported, "unsupported_by_server", "this IncidentFlow server does not report the number of matches")
		}
		_, err = fmt.Fprintln(output.Out(), *p.total)
		return err
	}

	// How many items to collect, and over how many requests: one, unless the
	// user asked for --all or for more than one server page.
	want := limit
	if v.all && want == 0 {
		want = maxAll
	}
	if limit > maxPage && l.paging == pagingNone {
		return errs.Usage("--limit: maximum is %d", maxPage)
	}
	pageSize := min(want, maxPage)
	if pageSize > 0 {
		params.Set("limit", strconv.Itoa(pageSize))
	}

	w := r.writer(v)
	seen := map[string]bool{}
	info := pageInfo{Offset: offset}
	for {
		p, err := r.fetch(ctx, client, op, params)
		if err != nil {
			return err
		}
		if l.counted && p.total == nil {
			if v.all || offset > 0 {
				return errs.New(errs.Unsupported, "unsupported_by_server",
					"this IncidentFlow server cannot page through %s and does not say whether the list is complete; "+
						"run the command without --all and --offset or update the server", l.noun)
			}
		}
		if info.Limit == 0 {
			w.doc = p.doc
		}
		info.Limit, info.Total = pageLimit(params, op), p.total
		received := len(p.items)
		fresh := l.unseen(p.items, seen)
		if want > 0 && info.Returned+len(fresh) > want {
			fresh = fresh[:want-info.Returned]
		}
		if err := w.add(fresh); err != nil {
			return err
		}
		info.Returned += len(fresh)
		info.setMore(offset+received, received, p)
		if l.counted && p.total == nil {
			info.HasMore = nil
		}

		// Stop at the end, when enough is collected, and when a page brought
		// nothing new: a server that repeats a page must not loop forever.
		if want == 0 || info.Returned >= want || len(fresh) == 0 || info.HasMore == nil && received < pageSize ||
			info.HasMore != nil && !*info.HasMore {
			break
		}
		if l.paging == pagingNone {
			break
		}
		offset += received
		params.Set("offset", strconv.Itoa(offset))
	}
	if v.all && limit == 0 && info.Returned >= maxAll {
		output.Error(fmt.Sprintf("stopped after %d %s; narrow the filters to export the rest", maxAll, l.noun))
	}
	return w.close(info)
}

func pageLimit(params url.Values, op *openapi.Operation) int {
	if n, err := strconv.Atoi(params.Get("limit")); err == nil {
		return n
	}
	if p := op.Param("limit"); p != nil {
		if d, ok := p.Schema.Resolved().Default.(float64); ok {
			return int(d)
		}
	}
	return 0
}

// unseen drops items that an earlier page already had: new records shift
// offset pages while they are being read.
func (l *list) unseen(items []json.RawMessage, seen map[string]bool) []json.RawMessage {
	if l.id == "" {
		return items
	}
	fresh := items[:0:0]
	for _, raw := range items {
		id := itemID(raw, l.id)
		if id != "" && seen[id] {
			continue
		}
		seen[id] = true
		fresh = append(fresh, raw)
	}
	return fresh
}

func itemID(raw json.RawMessage, key string) string {
	var obj map[string]json.RawMessage
	var id string
	if json.Unmarshal(raw, &obj) != nil || json.Unmarshal(obj[key], &id) != nil {
		return ""
	}
	return id
}

// pageInfo says which part of the collection was printed. Returned is never
// presented as the total: Total is null unless the server counted.
type pageInfo struct {
	Limit    int   `json:"limit"`
	Offset   int   `json:"offset"`
	Returned int   `json:"returned"`
	Total    *int  `json:"total"`
	HasMore  *bool `json:"has_more"`
}

func (i *pageInfo) setMore(end, received int, pg *page) {
	more := false
	switch {
	case pg.more != nil:
		more = *pg.more
	case pg.total != nil:
		more = end < *pg.total
	case received < i.Limit:
	default:
		i.HasMore = nil // a full page without a total: unknown
		return
	}
	i.HasMore = &more
}

// listWriter prints items as they arrive where the format allows it.
type listWriter struct {
	r     *resource
	view  view
	doc   []member
	items []json.RawMessage
}

func (r *resource) writer(v view) *listWriter { return &listWriter{r: r, view: v} }

func (w *listWriter) add(items []json.RawMessage) error {
	for _, raw := range items {
		if w.view.quiet {
			fmt.Fprintln(output.Out(), output.Line(itemID(raw, w.r.list.id)))
			continue
		}
		if len(w.view.fields) > 0 {
			var err error
			if raw, err = output.Project(raw, w.view.fields); err != nil {
				return err
			}
		}
		if output.Format() == output.FormatJSONL {
			if err := output.Document(raw, true); err != nil {
				return err
			}
			continue
		}
		w.items = append(w.items, raw)
	}
	return nil
}

func (w *listWriter) close(info pageInfo) error {
	l := w.r.list
	switch {
	case w.view.quiet, output.Format() == output.FormatJSONL:
		return nil
	case output.IsJSON():
		return output.Document(w.envelope(info), w.view.compact)
	}
	if len(w.items) == 0 {
		output.Info(cmpOr(l.empty, "No "+l.noun+" found."))
		return nil
	}
	header, rows := []string{}, [][]string{}
	columns := l.columns
	if len(w.view.fields) > 0 {
		columns = nil
		for _, name := range w.view.fields {
			columns = append(columns, column{strings.ToUpper(name), func(o object) string { return o.str(strings.Split(name, ".")...) }})
		}
	}
	for _, c := range columns {
		header = append(header, c.title)
	}
	for _, raw := range w.items {
		o, err := parseObject(raw)
		if err != nil {
			return err
		}
		row := make([]string, len(columns))
		for i, c := range columns {
			row[i] = c.value(o)
		}
		rows = append(rows, row)
	}
	if err := output.Table(header, rows); err != nil {
		return err
	}
	if note := info.note(l); note != "" {
		output.Info("\n" + note)
	}
	return nil
}

// smallestServerCap is the lowest limit the API applies to lists that take no
// limit parameter. A shorter list is complete.
const smallestServerCap = 100

func (i pageInfo) note(l *list) string {
	if l.paging == pagingNone && !l.limit && i.Returned < smallestServerCap {
		return ""
	}
	if i.HasMore != nil && !*i.HasMore && i.Offset == 0 {
		return ""
	}
	s := fmt.Sprintf("Showing %d %s", i.Returned, l.noun)
	if i.Offset > 0 {
		s = fmt.Sprintf("Showing %s %d–%d", l.noun, i.Offset+1, i.Offset+i.Returned)
	}
	if i.Total != nil {
		s += fmt.Sprintf(" of %d", *i.Total)
	} else if i.HasMore == nil {
		s += "; there may be more"
	}
	if i.HasMore == nil || *i.HasMore {
		switch l.paging {
		case pagingOffset:
			s += fmt.Sprintf(". Next page: --offset %d, everything: --all", i.Offset+i.Returned)
		default:
			if l.limit {
				s += ". Raise --limit to see more"
			}
		}
	}
	return s
}

// envelope is the server's document with the collected items and what part of
// the collection they are.
func (w *listWriter) envelope(info pageInfo) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	put := func(key string, value []byte) {
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		k, _ := json.Marshal(key)
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(value)
	}
	for _, m := range w.doc {
		if m.key == w.r.list.key {
			put(m.key, joinArray(w.items))
		} else if !w.view.compact && !slices.Contains(w.r.list.drop, m.key) {
			put(m.key, m.value)
		}
	}
	if w.r.list.paging != pagingNone || w.r.list.limit {
		p, _ := json.Marshal(info)
		put("pagination", p)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func joinArray(items []json.RawMessage) []byte {
	parts := make([][]byte, len(items))
	for i := range items {
		parts[i] = items[i]
	}
	return slices.Concat([]byte("["), bytes.Join(parts, []byte(",")), []byte("]"))
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// argName is the name shown in the usage line, which can differ from the API
// parameter in names.
func argName(cmd *cobra.Command, i int, names []string) string {
	if words := strings.Fields(cmd.Use); i+1 < len(words) {
		return strings.Trim(words[i+1], "<>[]")
	}
	return strings.ReplaceAll(names[i], "_", "-")
}

// exactArgs names the missing argument instead of counting them.
func exactArgs(names ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < len(names) {
			return errs.Usage("missing <%s>. Usage:\n  %s", argName(cmd, len(args), names), cmd.UseLine())
		}
		if len(args) > len(names) {
			return errs.Usage("unexpected argument %q. Usage:\n  %s", args[len(names)], cmd.UseLine())
		}
		return nil
	}
}
