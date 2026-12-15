package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	incID = "11111111-1111-4111-8111-111111111111"
	invID = "22222222-2222-4222-8222-222222222222"
	docID = "33333333-3333-4333-8333-333333333333"
	// apiKey must never appear in any output.
	apiKey = "if_pat_test-key-5d1e7a9c3b"
)

func keyEnv(t *testing.T, api *mockAPI) *cliEnv {
	return newEnv(t).with("INCIDENTFLOW_API_TOKEN="+apiKey, "INCIDENTFLOW_API_URL="+api.URL)
}

// incidentsAPI serves n incidents with paging, like the current platform.
func incidentsAPI(t *testing.T, n int) *mockAPI {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		names := []string{}
		for k := range q {
			names = append(names, k)
		}
		w.Header().Set("X-IncidentFlow-Applied-Filters", strings.Join(names, ","))
		limit, offset := 50, 0
		if v := q.Get("limit"); v != "" {
			limit, _ = strconv.Atoi(v)
		}
		offset, _ = strconv.Atoi(q.Get("offset"))
		items := []string{}
		for i := offset; i < min(n, offset+limit); i++ {
			items = append(items, fmt.Sprintf(`{"id":"inc-%03d","title":"API \u001b[31mdown\u001b[0m %d","status":"active","severity":"sev1","opened_at":"2026-12-13T10:00:00Z","summary_current":"long"}`, i, i))
		}
		total := "null"
		if q.Get("include_total") == "true" {
			total = strconv.Itoa(n)
		}
		_, _ = fmt.Fprintf(w, `{"total":%s,"counts":null,"items":[%s]}`, total, strings.Join(items, ","))
	})
}

func query(t *testing.T, r request) url.Values {
	t.Helper()
	q, err := url.ParseQuery(r.Query)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func noSecrets(t *testing.T, r result) {
	t.Helper()
	if strings.Contains(r.stdout+r.stderr, apiKey) {
		t.Errorf("API key leaked: %q %q", r.stdout, r.stderr)
	}
}

func TestIncidentListFormats(t *testing.T) {
	api := incidentsAPI(t, 3)
	e := keyEnv(t, api)

	r := e.run(t, "incident", "list", "--status", "active", "-o", "json")
	doc := oneJSON(t, r.stdout).(map[string]any)
	if r.code != 0 || r.stderr != "" || len(doc["items"].([]any)) != 3 {
		t.Fatalf("%+v", r)
	}
	page := doc["pagination"].(map[string]any)
	if page["total"].(json.Number) != "3" || page["returned"].(json.Number) != "3" || page["has_more"] != false {
		t.Errorf("pagination: %v", page)
	}
	if got := api.requests(); len(got) != 1 || got[0].Auth != "Bearer "+apiKey || query(t, got[0]).Get("status") != "active" {
		t.Errorf("requests: %+v", got)
	}

	r = e.run(t, "inc", "list", "-o", "jsonl")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 3 {
		t.Fatalf("jsonl: %q", r.stdout)
	}
	for _, l := range lines {
		oneJSON(t, l)
	}

	r = e.run(t, "incident", "list")
	if r.code != 0 || strings.Contains(r.stdout, "\x1b") || !strings.HasPrefix(r.stdout, "ID ") || !strings.Contains(r.stdout, "inc-002") {
		t.Errorf("text: %q", r.stdout)
	}

	r = e.run(t, "incident", "list", "--fields", "severity,id", "-o", "json")
	if item := oneJSON(t, r.stdout).(map[string]any)["items"].([]any)[0].(map[string]any); len(item) != 2 || item["id"] != "inc-000" {
		t.Errorf("fields: %v", item)
	}
	r = e.run(t, "incident", "list", "--compact", "-o", "json")
	if strings.Count(r.stdout, "\n") != 1 || strings.Contains(r.stdout, "summary_current") || !strings.Contains(r.stdout, `"pagination"`) {
		t.Errorf("compact: %q", r.stdout)
	}
}

func TestQuietAndCount(t *testing.T) {
	api := incidentsAPI(t, 120)
	e := keyEnv(t, api)
	if r := e.run(t, "incident", "list", "-q", "--limit", "2"); r.stdout != "inc-000\ninc-001\n" || r.code != 0 {
		t.Errorf("quiet: %+v", r)
	}
	before := len(api.requests())
	if r := e.run(t, "incident", "list", "--count"); r.stdout != "120\n" || r.stderr != "" || r.code != 0 {
		t.Errorf("count: %+v", r)
	}
	if got := api.requests()[before:]; len(got) != 1 || query(t, got[0]).Get("limit") != "1" {
		t.Errorf("count loaded data: %+v", got)
	}
	before = len(api.requests())
	for _, args := range [][]string{
		{"--count", "-q"}, {"--count", "-o", "json"}, {"-q", "-o", "json"}, {"-q", "-o", "jsonl"}, {"--count", "--fields", "id"},
		{"-q", "--compact"}, {"--count", "--all"}, {"--count", "--limit", "5"}, {"--fields", "id", "--compact", "-o", "json"}, {"--compact"},
		{"--all", "--offset", "3"}, {"--range", "7d", "--since", "1h"}, {"--since", "1h", "--from", "2026-12-13T00:00:00Z"},
		{"--fields", "nope"}, {"--status", "actve"}, {"--from", "yesterday"}, {"--limit", "0"}, {"--since", "-1h"},
	} {
		r := e.run(t, append([]string{"incident", "list"}, args...)...)
		if r.code != 2 || r.stdout != "" || r.stderr == "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, r.code, r.stdout, r.stderr)
		}
	}
	if len(api.requests()) != before {
		t.Error("invalid arguments must not cause requests")
	}
	// Errors are not suppressed by --quiet.
	down := newAPI(t, reply(403, `{"code":"forbidden","message":"no","request_id":"r"}`))
	if r := keyEnv(t, down).run(t, "incident", "list", "-q"); r.code != 4 || r.stdout != "" || !strings.Contains(r.stderr, "forbidden") {
		t.Errorf("quiet error: %+v", r)
	}
}

func TestPagination(t *testing.T) {
	api := incidentsAPI(t, 450)
	e := keyEnv(t, api)
	for _, format := range []string{"json", "jsonl"} {
		before := len(api.requests())
		r := e.run(t, "incident", "list", "--all", "-o", format)
		n := strings.Count(r.stdout, `"id"`)
		if r.code != 0 || n != 450 || len(api.requests())-before != 3 {
			t.Errorf("%s: %d items, %d requests, %s", format, n, len(api.requests())-before, r.stderr)
		}
	}
	if r := e.run(t, "incident", "list", "--limit", "250", "-q"); strings.Count(r.stdout, "\n") != 250 {
		t.Errorf("limit over a page: %d", strings.Count(r.stdout, "\n"))
	}
	if r := e.run(t, "incident", "list", "--limit", "10"); !strings.Contains(r.stderr, "Showing 10 incidents of 450") {
		t.Errorf("page size must not look like the total: %q", r.stderr)
	}

	// A server that repeats the same page must not cause an endless loop.
	stuck := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]string, 200)
		for i := range items {
			items[i] = fmt.Sprintf(`{"id":"same-%d"}`, i)
		}
		_, _ = fmt.Fprintf(w, `{"total":null,"items":[%s]}`, strings.Join(items, ","))
	})
	if r := keyEnv(t, stuck).run(t, "incident", "list", "--all", "-q"); r.code != 0 || strings.Count(r.stdout, "\n") != 200 || len(stuck.requests()) != 2 {
		t.Errorf("stuck server: %d lines, %d requests", strings.Count(r.stdout, "\n"), len(stuck.requests()))
	}

	// A failure half way is an error, not a short result.
	broken := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("offset") != "" {
			reply(403, `{"code":"forbidden","message":"no"}`)(w, r)
			return
		}
		incidentsPage(w, 200, 999)
	})
	if r := keyEnv(t, broken).run(t, "incident", "list", "--all", "-o", "json"); r.code != 4 || r.stdout != "" {
		t.Errorf("partial result printed: exit %d, %d bytes", r.code, len(r.stdout))
	}
}

func incidentsPage(w http.ResponseWriter, n, total int) {
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf(`{"id":"x-%d"}`, i)
	}
	_, _ = fmt.Fprintf(w, `{"total":%d,"items":[%s]}`, total, strings.Join(items, ","))
}

// New CLI with an old server: a filter that is not confirmed is an error.
func TestUnconfirmedFilterIsNeverShownAsFiltered(t *testing.T) {
	old := newAPI(t, reply(200, `{"items":[{"id":"a","severity":"sev3"}]}`))
	e := keyEnv(t, old)
	for _, args := range [][]string{{"--severity", "sev1"}, {"--since", "1h"}, {"--from", "2026-12-13T00:00:00Z"}, {"--search", "x"}, {"--sort", "severity"}} {
		r := e.run(t, append([]string{"incident", "list", "-o", "json"}, args...)...)
		if err := errorOf(t, r); r.code != 1 || err["kind"] != "UNSUPPORTED_BY_SERVER" || err["code"] != "unsupported_by_server" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if got := len(old.requests()); got != 5 {
		t.Errorf("%d requests for 5 commands", got)
	}
	if r := e.run(t, "incident", "list", "--status", "active", "--limit", "5", "-o", "json"); r.code != 0 {
		t.Errorf("baseline filters work everywhere: %+v", r)
	}
	if r := e.run(t, "incident", "list", "--count"); r.code != 1 || r.stdout != "" {
		t.Errorf("count without a server total: %+v", r)
	}
	r := e.run(t, "incident", "list", "-o", "json")
	if page := oneJSON(t, r.stdout).(map[string]any)["pagination"].(map[string]any); page["total"] != nil || page["has_more"] != false {
		t.Errorf("pagination: %v", page)
	}
	if r := e.run(t, "api", "listIncidents", "--param", "severity=sev1"); r.code != 1 || r.stdout != "" {
		t.Errorf("api command: %+v", r)
	}
}

func TestTimeFilters(t *testing.T) {
	api := incidentsAPI(t, 1)
	e := keyEnv(t, api)
	start := time.Now().UTC()
	if r := e.run(t, "incident", "list", "--since", "7d", "--to", "2030-01-01T00:00:00+02:00", "-o", "json"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	q := query(t, api.requests()[0])
	from, err := time.Parse(time.RFC3339, q.Get("from"))
	if err != nil || from.Sub(start.Add(-7*24*time.Hour)).Abs() > time.Minute || q.Get("to") != "2030-01-01T00:00:00+02:00" {
		t.Errorf("query: %v", q)
	}
}

func TestErrorsFollowTheContract(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		header string
		exit   int
		kind   string
		code   string
		calls  int
	}{
		{400, `{"code":"invalid_request","message":"bad","request_id":"r1"}`, "", 2, "INVALID_ARGUMENT", "invalid_request", 1},
		{401, `{"code":"invalid_token","message":"bad","request_id":"r1"}`, "", 3, "UNAUTHENTICATED", "invalid_token", 1},
		{403, `{"code":"forbidden","message":"needs incidents:read","request_id":"r1"}`, "", 4, "PERMISSION_DENIED", "forbidden", 1},
		{404, `{"code":"not_found","message":"no","request_id":"r1"}`, "", 5, "NOT_FOUND", "not_found", 1},
		{409, `{"code":"conflict","message":"no","request_id":"r1"}`, "", 6, "CONFLICT", "conflict", 1},
		{422, `{"code":"validation_error","message":"no","details":{"errors":[]}}`, "", 2, "INVALID_ARGUMENT", "validation_error", 1},
		{429, `{"code":"rate_limited","message":"slow"}`, "60", 7, "RATE_LIMITED", "rate_limited", 1},
		{500, `{"code":"internal_error","message":"oops"}`, "", 1, "UPSTREAM_ERROR", "internal_error", 1},
		{502, `<html>bad gateway</html>`, "", 1, "UPSTREAM_ERROR", "", 3},
		{503, `{"code":"qdrant_unavailable","message":"down"}`, "", 10, "INTEGRATION_UNAVAILABLE", "qdrant_unavailable", 3},
		{504, `{"code":"timeout","message":"late"}`, "", 9, "TIMEOUT", "timeout", 3},
		{402, `{"code":"billing_remediation_required","message":"pay"}`, "", 11, "PLAN_LIMIT_EXCEEDED", "billing_remediation_required", 1},
		{200, `{"items": [`, "", 1, "UPSTREAM_ERROR", "invalid_response", 1},
		{200, `{"unexpected":true}`, "", 1, "UPSTREAM_ERROR", "invalid_response", 1},
	} {
		api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
			if c.header != "" {
				w.Header().Set("Retry-After", c.header)
			}
			reply(c.status, c.body)(w, r)
		})
		r := keyEnv(t, api).run(t, "incident", "list", "-o", "json")
		err := errorOf(t, r)
		code, _ := err["code"].(string)
		if r.code != c.exit || err["kind"] != c.kind || code != c.code || len(api.requests()) != c.calls {
			t.Errorf("%d %s: exit %d, %v, %d requests", c.status, c.body, r.code, err, len(api.requests()))
		}
		noSecrets(t, r)
	}
	// A validation error names the parameters.
	invalid := newAPI(t, reply(422, `{"code":"validation_error","message":"Validation failed","details":{"errors":[{"location":["query","limit"],"type":"int"}]}}`))
	if r := keyEnv(t, invalid).run(t, "incident", "list"); r.code != 2 || !strings.Contains(r.stderr, "Validation failed (limit)") {
		t.Errorf("%+v", r)
	}
	short := newAPI(t, reply(200, `{"view":"summary","incident":{"id":"`+incID+`"},"truncation":{"truncated":true}}`))
	if r := keyEnv(t, short).run(t, "incident", "summary", incID); r.code != 0 || strings.Contains(r.stdout, "--max-bytes") || !strings.Contains(r.stdout, "incident context") {
		t.Errorf("summary has no --max-bytes: %+v", r)
	}
	// Both JSON switches: still one error, in the log format.
	api := newAPI(t, reply(404, `{"code":"not_found","message":"no"}`))
	r := keyEnv(t, api).run(t, "incident", "get", incID, "-o", "json", "--log-format", "json")
	if r.code != 5 || r.stdout != "" || oneJSON(t, r.stderr).(map[string]any)["error_code"] != "not_found" {
		t.Errorf("%+v", r)
	}
}

func TestUsageErrorsAreJSONToo(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{
		{"incident", "list", "--nope", "-o", "json"}, {"-o", "json", "nope"}, {"incident", "nope", "-ojson"},
		{"incident", "get", "--output=json"}, {"incident", "get", "a", "b", "-o", "json"}, {"investigation", "watch", invID, "-o", "json"},
	} {
		r := e.run(t, args...)
		if err := errorOf(t, r); r.code != 2 || err["kind"] != "INVALID_ARGUMENT" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := e.run(t, "incident", "list", "-o", "json"); r.code != 3 || errorOf(t, r)["code"] != "not_logged_in" {
		t.Errorf("%+v", r)
	}
}

// The nine original operations and the new ones: one request each, the right
// path, and the server's document as it is.
func TestEveryReadCommandMakesOneRequest(t *testing.T) {
	inc, inv := "/api/v1/incidents/"+incID, "/api/v1/investigations/"+invID
	list := `{"items":[{"id":"x","evidence_id":"E01"}],"total":1,"extra":{"z":1,"a":2}}`
	doc := `{"id":"x","nested":{"z":1,"a":[1,2]},"text":"t"}`
	for _, c := range []struct {
		args string
		path string
		body string
	}{
		{"incident get " + incID, inc, doc},
		{"incident summary " + incID, inc + "/context", doc},
		{"incident context " + incID, inc + "/context", doc},
		{"incident timeline " + incID, inc + "/timeline", `{"incident_id":"i","events":[{"event_id":"x"}]}`},
		{"incident classifications " + incID, inc + "/classifications", list},
		{"incident review " + incID, inc + "/eval-review", doc},
		{"incident memory " + incID, inc + "/memory", doc},
		{"incident slack threads " + incID, inc + "/slack-threads", list},
		{"incident slack decisions " + incID, inc + "/slack-decisions", list},
		{"incident slack evidence " + incID, inc + "/slack-decisions/evidence", list},
		{"investigation list", "/api/v1/investigations", list},
		{"investigation get " + invID, inv, doc},
		{"investigation summary " + invID, inv + "/summary", doc},
		{"investigation evidence " + invID, inv + "/evidence", list},
		{"investigation evidence " + invID + " E01", inv + "/evidence/E01", doc},
		{"investigation timeline " + invID, inv + "/events", list},
		{"investigation graph " + invID, inv + "/graph", doc},
		{"knowledge search dns", "/api/v1/knowledge/search", list},
		{"knowledge list", "/api/v1/knowledge", list},
		{"knowledge get " + docID, "/api/v1/knowledge/" + docID, doc},
		{"integration list", "/api/v1/integrations/status", list},
	} {
		api := newAPI(t, reply(200, c.body))
		e := keyEnv(t, api)
		r := e.run(t, append(strings.Fields(c.args), "-o", "json")...)
		if r.code != 0 || r.stderr != "" {
			t.Errorf("%s: %+v", c.args, r)
			continue
		}
		got := oneJSON(t, r.stdout).(map[string]any)
		delete(got, "pagination")
		want := oneJSON(t, c.body)
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		if string(a) != string(b) {
			t.Errorf("%s changed the document: %s", c.args, a)
		}
		if reqs := api.requests(); len(reqs) != 1 || reqs[0].Method != "GET" || reqs[0].Path != c.path {
			t.Errorf("%s: %+v", c.args, reqs)
		}
		if r := e.run(t, strings.Fields(c.args)...); r.code != 0 || strings.Contains(r.stdout, "\x1b") {
			t.Errorf("%s as text: %+v", c.args, r)
		}
	}
}

func TestContextRequestsACompactDocumentFromTheServer(t *testing.T) {
	api := newAPI(t, reply(200, `{"schema_version":1,"incident":{"id":"x"},"omitted":[{"section":"knowledge","reason":"missing_scope","required_scope":"knowledge:read"}],"truncation":{"truncated":true}}`))
	e := keyEnv(t, api)
	r := e.run(t, "incident", "context", incID, "--compact", "-o", "json")
	if r.code != 0 || strings.Count(r.stdout, "\n") != 1 || !strings.Contains(r.stdout, "omitted") {
		t.Errorf("%+v", r)
	}
	e.run(t, "incident", "context", incID, "--max-bytes", "4096")
	e.run(t, "incident", "summary", incID)
	reqs := api.requests()
	if query(t, reqs[0]).Get("max_bytes") != "8192" || query(t, reqs[1]).Get("max_bytes") != "4096" || query(t, reqs[2]).Get("view") != "summary" {
		t.Errorf("%+v", reqs)
	}
	if r := e.run(t, "incident", "context", incID); !strings.Contains(r.stdout, "knowledge left out: needs the knowledge:read scope") {
		t.Errorf("%q", r.stdout)
	}
}

func TestIDsCannotChangeTheRequestPath(t *testing.T) {
	api := newAPI(t, reply(200, `{"id":"x"}`))
	e := keyEnv(t, api)
	e.run(t, "incident", "get", "../../auth/me?x=1#f")
	if got := api.requests()[0]; !strings.HasPrefix(got.Path, "/api/v1/incidents/..") || got.Query != "" {
		t.Errorf("%+v", got)
	}
	if r := e.run(t, "incident", "get", ".."); r.code != 2 || len(api.requests()) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestAPICommandIsReadOnlyAndPublishedOnly(t *testing.T) {
	api := incidentsAPI(t, 2)
	e := keyEnv(t, api)
	if r := e.run(t, "api", "listIncidents", "--param", "limit=1"); r.code != 0 || len(oneJSON(t, r.stdout).(map[string]any)["items"].([]any)) != 1 {
		t.Errorf("%+v", r)
	}
	n := len(api.requests())
	for _, args := range [][]string{
		{"recheckInvestigation", "--param", "investigation_id=" + invID}, {"createKnowledge"}, {"/api/v1/auth/me"}, {"https://evil.example/"},
		{"listIncidents", "--param", "workspace=other"}, {"listIncidents", "--param", "limit=9999"}, {"getIncident"}, {"listIncidents", "--param", "limit"},
	} {
		if r := e.run(t, append([]string{"api"}, args...)...); r.code != 2 || r.stdout != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if len(api.requests()) != n {
		t.Error("a refused call reached the server")
	}
}

func TestOfflineCommandsNeedNoConfigAndMakeNoRequest(t *testing.T) {
	api := newAPI(t, reply(500, ""))
	e := newEnv(t).with("INCIDENTFLOW_API_URL="+api.URL, "KUBECONFIG=/nonexistent")
	for _, args := range []string{"version -o json", "schema -o json", "schema incident list --compact -o json", "schema knowledge -o json", "api -o json", "profile list -o json", "profile current -o json"} {
		r := e.run(t, strings.Fields(args)...)
		if r.code != 0 || r.stderr != "" {
			t.Errorf("%s: %+v", args, r)
			continue
		}
		oneJSON(t, r.stdout)
	}
	if r := e.run(t, "schema", "incident", "list", "--compact", "-o", "json"); len(r.stdout) > 2500 {
		t.Errorf("compact schema is %d bytes", len(r.stdout))
	}
	if r := e.run(t, "schema", "nope", "-o", "json"); r.code != 5 {
		t.Errorf("%+v", r)
	}
	if len(api.requests()) != 0 {
		t.Errorf("requests: %+v", api.requests())
	}
	if _, err := os.Stat(filepath.Join(e.home, ".incidentflow")); err == nil {
		t.Error("reading must not create configuration")
	}
}

// ── investigations ───────────────────────────────────────────────────────────

func TestWaitReturnsOneDocumentWhenAssessed(t *testing.T) {
	n := 0
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		switch n {
		case 1:
			_, _ = io.WriteString(w, `{"investigation":{"id":"i","status":"investigating"},"active_pass":null}`)
		case 2: // assessed, but another pass is still running
			_, _ = io.WriteString(w, `{"investigation":{"id":"i","status":"monitoring","assessed_at":"2026-12-13T10:00:00Z"},"active_pass":"recheck"}`)
		default:
			_, _ = io.WriteString(w, `{"investigation":{"id":"i","status":"monitoring","assessed_at":"2026-12-13T10:00:00Z"}}`)
		}
	})
	e := keyEnv(t, api)
	r := e.run(t, "investigation", "wait", invID, "--interval", "1s", "-o", "json")
	if r.code != 0 || r.stderr != "" || n != 3 {
		t.Fatalf("%d polls: %+v", n, r)
	}
	oneJSON(t, r.stdout)

	failed := newAPI(t, reply(200, `{"investigation":{"id":"i","status":"failed"}}`))
	if r := keyEnv(t, failed).run(t, "investigation", "wait", invID, "-o", "json"); r.code != 1 || !strings.Contains(r.stderr, "investigation_failed") {
		t.Errorf("%+v", r)
	}
	busy := newAPI(t, reply(200, `{"investigation":{"id":"i","status":"investigating"}}`))
	r = keyEnv(t, busy).run(t, "investigation", "wait", invID, "--timeout", "1500ms", "--interval", "1s", "-o", "json")
	if errorOf(t, r)["code"] != "wait_timeout" || r.code != 9 {
		t.Errorf("%+v", r)
	}
}

func TestWatchPrintsEachEventOnce(t *testing.T) {
	n := 0
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		event := func(id string) string {
			return `{"id":"` + id + `","type":"t","summary":"s","occurred_at":"2026-12-13T10:00:00Z"}`
		}
		if n == 1 {
			_, _ = io.WriteString(w, `{"status":"investigating","items":[`+event("a")+`],"page":{"last_cursor":"c1"}}`)
			return
		}
		if r.URL.Query().Get("after") != "c1" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"status":"resolved","items":[`+event("a")+`,`+event("b")+`],"page":{"last_cursor":"c2"}}`)
	})
	r := keyEnv(t, api).run(t, "investigation", "watch", invID, "--interval", "1s", "-o", "jsonl")
	if r.code != 0 || strings.Count(r.stdout, "\n") != 2 || strings.Count(r.stdout, `"id":"a"`) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestPassesNeedConfirmationAndAreNeverRetried(t *testing.T) {
	api := newAPI(t, reply(503, `{"code":"unavailable","message":"down"}`))
	e := keyEnv(t, api)
	for _, mode := range []string{"recheck", "continue"} {
		if r := e.run(t, "investigation", mode, invID, "-o", "json"); r.code != 2 || errorOf(t, r)["code"] != "confirmation_required" {
			t.Errorf("%+v", r)
		}
	}
	if len(api.requests()) != 0 {
		t.Fatal("sent without confirmation")
	}
	if r := e.run(t, "investigation", "recheck", invID, "--yes"); r.code == 0 || len(api.requests()) != 1 {
		t.Errorf("%d requests, %+v", len(api.requests()), r)
	}
	busy := newAPI(t, reply(200, `{"accepted":false,"investigation_id":"i","mode":"continue","reason":"pass_already_running"}`))
	r := keyEnv(t, busy).run(t, "investigation", "continue", invID, "--yes", "--reason", "look at DNS", "-o", "json")
	if r.code != 6 || !strings.Contains(r.stderr, "pass_already_running") || !strings.Contains(busy.requests()[0].Body, "look at DNS") {
		t.Errorf("%+v", r)
	}
	oneJSON(t, r.stdout)
}

func TestGraphMermaidAndNode(t *testing.T) {
	api := newAPI(t, reply(200, `{"investigation_id":"i","truncated":false,"warnings":[],"nodes":[`+
		`{"id":"a","type":"signal","label":"Pod \"x\"] --> evil","summary":"","data":{"k":1}},{"id":"b","type":"evidence","label":"B","summary":"","data":{}}],`+
		`"edges":[{"id":"e","source":"a","target":"b","relation":"led_to","relation_kind":"k"}]}`))
	e := keyEnv(t, api)
	r := e.run(t, "investigation", "graph", invID, "--mermaid")
	want := "flowchart TD\n  n0[\"signal: Pod #34;x#34;#93; --#62; evil\"]\n  n1[\"evidence: B\"]\n  n0 -->|\"led_to\"| n1\n"
	if r.code != 0 || r.stdout != want {
		t.Errorf("%q", r.stdout)
	}
	if r := e.run(t, "investigation", "graph", invID, "--mermaid", "-o", "json"); r.code != 2 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "investigation", "node", invID, "b", "-o", "json"); len(oneJSON(t, r.stdout).(map[string]any)["edges"].([]any)) != 1 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "investigation", "node", invID, "zz", "-o", "json"); r.code != 5 {
		t.Errorf("%+v", r)
	}
}

// ── knowledge ────────────────────────────────────────────────────────────────

const storedEntry = `{"id":"` + docID + `","type":"runbook","title":"DNS","text":"old\n","service":"coredns","tags":["dns"],` +
	`"updated_at":"2026-12-01T10:00:00.123456Z","document_id":"dns","metadata":{"started_at":"2026-11-01T00:00:00Z"}}`

func knowledgeAPI(t *testing.T) *mockAPI {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			_, _ = io.WriteString(w, storedEntry)
		default:
			_, _ = io.WriteString(w, `{"stored":true,"operation":"updated","entry_id":"`+docID+`"}`)
		}
	})
}

func TestKnowledgeUpdateKeepsOtherFieldsAndTheRevision(t *testing.T) {
	api := knowledgeAPI(t)
	e := keyEnv(t, api)
	file := filepath.Join(e.home, "dns.md")
	if r := e.run(t, "knowledge", "export", docID, "--file", file); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if r := e.run(t, "knowledge", "export", docID, "--file", file); r.code != 6 {
		t.Errorf("overwrote a file: %+v", r)
	}
	if r := e.run(t, "knowledge", "diff", docID, "--file", file, "-o", "json"); oneJSON(t, r.stdout).(map[string]any)["changed"] != false {
		t.Errorf("a fresh export differs: %+v", r)
	}
	b, _ := os.ReadFile(file)
	_ = os.WriteFile(file, []byte(strings.Replace(string(b), "old", "new", 1)), 0o600)
	if r := e.run(t, "knowledge", "diff", docID, "--file", file); !strings.Contains(r.stdout, "-old\n+new\n") {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "knowledge", "update", docID, "--file", file, "--title", "DNS 2", "-o", "json"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	last := api.requests()[len(api.requests())-1]
	var body map[string]any
	_ = json.Unmarshal([]byte(last.Body), &body)
	if last.Method != "PUT" || body["title"] != "DNS 2" || body["service"] != "coredns" || body["text"] != "new\n" ||
		body["expected_updated_at"] != "2026-12-01T10:00:00.123456Z" || body["started_at"] != "2026-11-01T00:00:00Z" || body["type"] != nil {
		t.Errorf("%s", last.Body)
	}
}

// A document id is resolved by the server on GET; the PUT must address the entry UUID.
func TestKnowledgeUpdateByDocumentIDWritesTheEntryID(t *testing.T) {
	api := knowledgeAPI(t)
	e := keyEnv(t, api)
	file := filepath.Join(e.home, "dns.md")
	_ = os.WriteFile(file, []byte("---\ntitle: DNS\n---\nnew\n"), 0o600)
	if r := e.run(t, "knowledge", "update", "dns", "--file", file, "-o", "json"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	reqs := api.requests()
	get, put := reqs[len(reqs)-2], reqs[len(reqs)-1]
	if get.Method != "GET" || !strings.HasSuffix(get.Path, "/knowledge/dns") {
		t.Errorf("get: %+v", get)
	}
	if put.Method != "PUT" || !strings.HasSuffix(put.Path, "/knowledge/"+docID) {
		t.Errorf("put: %+v", put)
	}
}

func TestKnowledgeCreate(t *testing.T) {
	api := knowledgeAPI(t)
	e := keyEnv(t, api)
	if r := e.runStdin(t, "# Body\n", "knowledge", "create", "--title", "T", "--file", "-"); r.code != 0 || strings.TrimSpace(r.stdout) != docID {
		t.Errorf("%+v", r)
	}
	if got := api.requests(); len(got) != 1 || got[0].Method != "POST" || !strings.Contains(got[0].Body, `"type":"knowledge"`) {
		t.Errorf("%+v", got)
	}
	for name, in := range map[string]string{"empty": "", "binary": "\xff\xfe\x00", "too long": strings.Repeat("x", 200_001), "huge": strings.Repeat("x", 2<<20)} {
		if r := e.runStdin(t, in, "kb", "create", "--title", "T", "--file", "-", "-o", "json"); r.code != 2 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := e.runStdin(t, "x", "kb", "create", "--title", "T", "--type", "public", "--file", "-"); r.code != 2 {
		t.Errorf("%+v", r)
	}
	if r := e.runStdin(t, "x", "kb", "create", "--title", "T", "--file", "-", "--dry-run", "-o", "json"); r.code != 0 || oneJSON(t, r.stdout).(map[string]any)["dry_run"] != true {
		t.Errorf("%+v", r)
	}
	if len(api.requests()) != 1 {
		t.Error("an invalid document or a dry run was sent")
	}
	conflict := newAPI(t, reply(409, `{"code":"knowledge_document_exists","message":"exists"}`))
	if r := keyEnv(t, conflict).runStdin(t, "x", "kb", "create", "--title", "T", "--file", "-"); r.code != 6 {
		t.Errorf("%+v", r)
	}
}

func TestKnowledgeMarkdownAndUnavailableSearch(t *testing.T) {
	e := keyEnv(t, knowledgeAPI(t))
	if r := e.run(t, "knowledge", "get", docID, "-o", "markdown"); r.stdout != "old\n" || r.stderr != "" {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "incident", "get", incID, "-o", "markdown"); r.code != 2 {
		t.Errorf("%+v", r)
	}
	down := newAPI(t, reply(200, `{"items":[],"total":0,"search_status":"unavailable","search_message":"Search is down"}`))
	if r := keyEnv(t, down).run(t, "knowledge", "search", "x", "-o", "json"); r.code != 10 || r.stdout != "" {
		t.Errorf("an outage looks like no results: %+v", r)
	}
}

func TestHugeResponseStaysValidJSON(t *testing.T) {
	api := newAPI(t, reply(200, `{"id":"x","text":"`+strings.Repeat("a", 8<<20)+`"}`))
	r := keyEnv(t, api).run(t, "knowledge", "get", docID, "-o", "json")
	if r.code != 0 {
		t.Fatalf("exit %d", r.code)
	}
	oneJSON(t, r.stdout)
}

// slackAPI serves n Slack records. A legacy server ignores paging, cuts the
// list at 100 and does not say so.
func slackAPI(t *testing.T, n int, legacy bool) *mockAPI {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		limit, offset := 100, 0
		if v := r.URL.Query().Get("limit"); v != "" && !legacy {
			limit, _ = strconv.Atoi(v)
		}
		if v := r.URL.Query().Get("offset"); v != "" && !legacy {
			offset, _ = strconv.Atoi(v)
		}
		items := []string{}
		for i := offset; i < min(n, offset+limit); i++ {
			items = append(items, fmt.Sprintf(`{"id":"id-%d","evidence_id":"id-%d"}`, i, i))
		}
		body := `{"items":[` + strings.Join(items, ",") + `]`
		if !legacy {
			body += fmt.Sprintf(`,"total":%d,"limit":%d,"offset":%d,"has_more":%v`, n, limit, offset, offset+len(items) < n)
		}
		reply(200, body+"}")(w, r)
	})
}

func TestSlackListsAreNeverCutSilently(t *testing.T) {
	for _, kind := range []string{"threads", "decisions", "evidence"} {
		for _, n := range []int{0, 100, 101, 200, 201} {
			e := keyEnv(t, slackAPI(t, n, false))
			cmd := []string{"incident", "slack", kind, incID}
			all := e.run(t, append(cmd, "--all", "-q")...)
			if ids := strings.Fields(all.stdout); all.code != 0 || len(ids) != n {
				t.Errorf("%s --all: %d of %d, exit %d", kind, len(ids), n, all.code)
			}
			if r := e.run(t, append(cmd, "--count")...); strings.TrimSpace(r.stdout) != strconv.Itoa(n) {
				t.Errorf("%s --count: %q, want %d", kind, r.stdout, n)
			}
			r := e.run(t, append(cmd, "--compact", "-o", "json")...)
			page := oneJSON(t, r.stdout).(map[string]any)["pagination"].(map[string]any)
			if page["has_more"] != (n > 100) || fmt.Sprint(page["total"]) != strconv.Itoa(n) {
				t.Errorf("%s, %d items: %v", kind, n, page)
			}
		}

		old := keyEnv(t, slackAPI(t, 150, true))
		cmd := []string{"incident", "slack", kind, incID}
		r := old.run(t, append(cmd, "-o", "json")...)
		page := oneJSON(t, r.stdout).(map[string]any)["pagination"].(map[string]any)
		if r.code != 0 || page["has_more"] != nil {
			t.Errorf("older server: completeness is unknown, got %v", page)
		}
		for _, flag := range []string{"--all", "--offset=100"} {
			r := old.run(t, append(cmd, flag, "-o", "json")...)
			if e := errorOf(t, r); e["code"] != "unsupported_by_server" {
				t.Errorf("older server, %s: exit %d %v", flag, r.code, e)
			}
		}
	}
}

// Every failing process is told the same Retry-After. They must not all come
// back at the same moment.
func TestRetryAfterIsSpreadOut(t *testing.T) {
	var mu sync.Mutex
	failed, back := map[string]bool{}, []time.Time{}
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := r.URL.Path
		if !failed[key] {
			failed[key] = true
			w.Header().Set("Retry-After", "1")
			reply(429, `{"code":"rate_limited","message":"Rate limit exceeded"}`)(w, r)
			return
		}
		back = append(back, time.Now())
		reply(200, `{"id":"x"}`)(w, r)
	})
	start := time.Now()
	e := keyEnv(t, api)
	allOK(t, parallel(t, 12, func(i int) result {
		return e.run(t, "incident", "get", fmt.Sprintf("%08d-1111-1111-1111-111111111111", i), "-o", "json")
	}))
	slices.SortFunc(back, time.Time.Compare)
	if first := back[0].Sub(start); first < time.Second {
		t.Errorf("retried after %s, before Retry-After", first)
	}
	if spread := back[len(back)-1].Sub(back[0]); spread < 150*time.Millisecond {
		t.Errorf("12 retries within %s", spread)
	}
}

func TestRetryWaitEndsWithTheCommand(t *testing.T) {
	waiting := func() *mockAPI {
		return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "8")
			reply(503, `{"code":"service_unavailable","message":"busy"}`)(w, r)
		})
	}
	// A wait that cannot end before the deadline is not started: the caller
	// gets the server's error, not a timeout.
	api, start := waiting(), time.Now()
	r := keyEnv(t, api).run(t, "incident", "get", incID, "--timeout", "3s", "-o", "json")
	if e := errorOf(t, r); e["code"] != "service_unavailable" || len(api.requests()) != 1 || time.Since(start) > 2*time.Second {
		t.Errorf("deadline: exit %d %v after %s, %d requests", r.code, e, time.Since(start), len(api.requests()))
	}

	// Ctrl+C ends the wait at once.
	api, start = waiting(), time.Now()
	cmd := keyEnv(t, api).command("incident", "get", incID, "-o", "json")
	wait := begin(t, cmd)
	for len(api.requests()) == 0 && time.Since(start) < 5*time.Second {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	_ = cmd.Process.Signal(os.Interrupt)
	r = wait()
	if e := errorOf(t, r); r.code != 130 || e["retryable"] != false || time.Since(start) > 4*time.Second {
		t.Errorf("interrupt: exit %d %v after %s", r.code, e, time.Since(start))
	}
}
