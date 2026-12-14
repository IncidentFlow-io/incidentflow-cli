package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const meKey = `{"auth_type":"api_key","user":{"id":"u","email":"ci@example.test","name":"CI"},"workspace":{"id":"w1","slug":"acme","name":"Acme"},"role":"member","scopes":["incidents:read"]}`

// platformAPI is a healthy platform for status, doctor and clusters.
func platformAPI(t *testing.T) *mockAPI {
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me":
			_, _ = io.WriteString(w, meKey)
		case "/api/v1/integrations/status":
			_, _ = io.WriteString(w, `{"items":[{"name":"slack","connected":true,"status":"connected","detail":null,"last_checked_at":null},{"name":"grafana","connected":false,"status":"error","detail":"401 from Grafana","last_checked_at":"2026-12-13T10:00:00Z"}]}`)
		case "/api/v1/agents/clusters":
			_, _ = io.WriteString(w, `{"clusters":[{"cluster_id":"c1","name":"prod-eks","status":"active","agent_status":"online","connected":true,"last_heartbeat_at":"2026-12-13T10:00:00Z"},{"cluster_id":"c2","name":"old","agent_status":"offline"}]}`)
		default:
			reply(404, `{"code":"not_found","message":"no"}`)(w, r)
		}
	})
}

func TestLoginWithKeyFromStdin(t *testing.T) {
	api := platformAPI(t)
	e := newEnv(t)
	if r := e.run(t, "profile", "add", "ci", "--api-url", api.URL); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	r := e.runStdin(t, apiKey+"\n", "login", "--profile", "ci", "--token-stdin", "-o", "json")
	if r.code != 0 || oneJSON(t, r.stdout).(map[string]any)["workspace"] != "acme" {
		t.Fatalf("%+v", r)
	}
	noSecrets(t, r)
	if fi, err := os.Stat(filepath.Join(e.home, ".incidentflow", "profiles", "ci.yaml")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
	if r := e.run(t, "whoami", "--profile", "ci", "-o", "json"); r.code != 0 || !strings.Contains(r.stdout, "incidents:read") {
		t.Errorf("%+v", r)
	}
	// The default profile stays untouched and logged out.
	if r := e.run(t, "whoami", "-o", "json"); r.code != 3 {
		t.Errorf("%+v", r)
	}
	if r := e.runStdin(t, apiKey, "login", "--profile", "ci", "--token-stdin", "--workspace", "other", "-o", "json"); r.code != 2 || errorOf(t, r)["code"] != "workspace_mismatch" {
		t.Errorf("%+v", r)
	}
	if r := e.runStdin(t, "", "login", "--profile", "nope", "--token-stdin", "-o", "json"); r.code != 2 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "login", "--profile", "ci", "--non-interactive", "-o", "json"); r.code != 3 || errorOf(t, r)["code"] != "interaction_required" {
		t.Errorf("%+v", r)
	}
}

func TestProfileCommands(t *testing.T) {
	e := newEnv(t)
	e.saveProfile(t, "default", "http://localhost:1", "default-access-token", "default-refresh-token")
	for _, args := range []string{"profile add dev --env dev", "profile add acme --api-url https://if.acme.example", "profile use dev"} {
		if r := e.run(t, strings.Fields(args)...); r.code != 0 {
			t.Fatalf("%s: %+v", args, r)
		}
	}
	e.saveProfile(t, "dev", "http://localhost:2", "dev-access-token", "dev-refresh-token")
	if r := e.run(t, "profile", "current"); strings.TrimSpace(r.stdout) != "dev" {
		t.Errorf("%+v", r)
	}
	if r := e.with("INCIDENTFLOW_PROFILE=acme").run(t, "profile", "current"); strings.TrimSpace(r.stdout) != "acme" {
		t.Errorf("%+v", r)
	}
	if r := e.with("INCIDENTFLOW_PROFILE=acme").run(t, "--profile", "default", "profile", "current"); strings.TrimSpace(r.stdout) != "default" {
		t.Errorf("%+v", r)
	}
	for args, code := range map[string]int{
		"profile add dev --env dev": 6, "profile add x --api-url http://plain.example": 2, "profile add ../x --env dev": 2,
		"profile use nope": 5, "profile remove nope --yes": 5, "profile remove default --yes": 2, "profile remove dev": 2, "incident list --profile nope": 5,
	} {
		if r := e.run(t, append(strings.Fields(args), "-o", "json")...); r.code != code || r.stdout != "" {
			t.Errorf("%s: %+v", args, r)
		}
	}
	all := ""
	for _, args := range []string{"profile list", "profile list -o json", "profile show default", "profile show default -o json"} {
		r := e.run(t, strings.Fields(args)...)
		if r.code != 0 {
			t.Errorf("%s: %+v", args, r)
		}
		all += r.stdout + r.stderr
	}
	if strings.Contains(all, "access-token") || strings.Contains(all, "refresh-token") {
		t.Error("a stored token was printed")
	}
	if r := e.run(t, "profile", "remove", "dev", "--yes"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "profile", "current"); strings.TrimSpace(r.stdout) != "default" {
		t.Errorf("%+v", r)
	}
}

// A file written by CLI 0.1.x keeps working, and reading does not rewrite it.
func TestOldConfigFileStillWorks(t *testing.T) {
	api := newSessionAPI(t)
	e := newEnv(t)
	dir := filepath.Join(e.home, ".incidentflow")
	_ = os.MkdirAll(dir, 0o700)
	old := "env: local\napp_url: http://localhost:3001\napi_url: " + api.URL + "\nworkspace: ws\ntoken: " + api.access + "\nrefresh_token: " + api.refresh + "\ntoken_api_url: " + api.URL + "\n"
	_ = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(old), 0o600)
	r := e.run(t, "whoami", "-o", "json")
	if r.code != 0 || oneJSON(t, r.stdout).(map[string]any)["email"] != "me@example.test" {
		t.Errorf("%+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "config.yaml")); string(b) != old {
		t.Errorf("file changed: %s", b)
	}
}

func TestLogoutIgnoresEnvironmentOverrides(t *testing.T) {
	api := newSessionAPI(t)
	other := newAPI(t, reply(200, `{}`))
	e := newEnv(t)
	path := e.saveProfile(t, "default", api.URL, api.access, api.refresh)
	r := e.with("INCIDENTFLOW_API_TOKEN="+apiKey, "INCIDENTFLOW_API_URL="+other.URL).run(t, "logout")
	if r.code != 0 || len(other.requests()) != 0 || !strings.Contains(r.stderr, "INCIDENTFLOW_API_TOKEN is still set") {
		t.Errorf("%+v, %d requests to the wrong host", r, len(other.requests()))
	}
	noSecrets(t, r)
	if b, _ := os.ReadFile(path); strings.Contains(string(b), other.URL) || strings.Contains(string(b), "access-token") || strings.Contains(string(b), apiKey) {
		t.Errorf("%s", b)
	}
}

func TestStatus(t *testing.T) {
	api := platformAPI(t)
	r := keyEnv(t, api).run(t, "status", "-o", "json")
	doc := oneJSON(t, r.stdout).(map[string]any)
	if r.code != 0 || doc["authenticated"] != true || doc["identity"].(map[string]any)["workspace"] != "acme" || len(api.requests()) != 1 {
		t.Errorf("%+v", r)
	}
	// Failure: the document still says what was tried.
	r = newEnv(t).with("INCIDENTFLOW_API_TOKEN="+apiKey, "INCIDENTFLOW_API_URL=http://127.0.0.1:1").run(t, "status", "-o", "json")
	if doc := oneJSON(t, r.stdout).(map[string]any); r.code != 8 || doc["api_reachable"] != false || doc["authenticated"] != false {
		t.Errorf("%+v", r)
	}
	noSecrets(t, r)
}

func TestDoctor(t *testing.T) {
	statuses := func(r result) map[string]string {
		out := map[string]string{}
		for _, c := range oneJSON(t, r.stdout).(map[string]any)["checks"].([]any) {
			m := c.(map[string]any)
			out[m["name"].(string)] = m["status"].(string)
		}
		return out
	}
	// A broken integration is optional: degraded, but exit 0.
	r := keyEnv(t, platformAPI(t)).run(t, "doctor", "-o", "json")
	if got := statuses(r); r.code != 0 || oneJSON(t, r.stdout).(map[string]any)["status"] != "degraded" || got["authentication"] != "ok" {
		t.Errorf("%+v", r)
	}
	// Nobody is logged in: later checks are skipped, not failed.
	r = newEnv(t).run(t, "doctor", "-o", "json")
	if got := statuses(r); r.code != 12 || got["credentials"] != "failed" || got["api"] != "skipped" || got["integrations"] != "skipped" {
		t.Errorf("%+v", r)
	}
	// A server without /me is old, not broken.
	old := newAPI(t, reply(404, `{"code":"not_found","message":"no"}`))
	r = keyEnv(t, old).run(t, "doctor", "-o", "json")
	if got := statuses(r); r.code != 0 || got["api"] != "ok" || got["api_version"] != "warning" {
		t.Errorf("%+v", r)
	}
	if r := newEnv(t).run(t, "doctor", "--local", "-o", "json"); r.code != 12 || len(statuses(r)) != 2 {
		t.Errorf("%+v", r)
	}
}

func TestIntegrationStatus(t *testing.T) {
	e := keyEnv(t, platformAPI(t))
	if r := e.run(t, "integration", "status", "grafana", "-o", "json"); oneJSON(t, r.stdout).(map[string]any)["detail"] != "401 from Grafana" {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "integration", "status", "nope", "-o", "json"); r.code == 0 || r.stdout != "" {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "integration", "list"); r.code != 0 || strings.Contains(r.stderr, "there may be more") {
		t.Errorf("a complete list is not announced as partial: %+v", r)
	}
	if r := e.run(t, "integration", "list", "-o", "jsonl"); strings.Count(r.stdout, "\n") != 2 {
		t.Errorf("%+v", r)
	}
}

func TestClusterReads(t *testing.T) {
	api := platformAPI(t)
	e := newEnv(t)
	e.saveProfile(t, "default", api.URL, "session-access", "session-refresh")
	e = e.with("KUBECONFIG=/nonexistent", "PATH=/nonexistent") // neither kubectl nor helm is needed
	if r := e.run(t, "cluster", "list", "-o", "json"); r.code != 0 || len(oneJSON(t, r.stdout).(map[string]any)["items"].([]any)) != 2 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "cluster", "get", "prod-eks", "-o", "json"); r.code != 0 || oneJSON(t, r.stdout).(map[string]any)["cluster_id"] != "c1" {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "cluster", "get", "nope", "-o", "json"); r.code != 5 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "cluster", "wait", "prod-eks", "-o", "json"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "cluster", "wait", "old", "--timeout", "1200ms", "--interval", "1s", "-o", "json"); r.code != 9 || errorOf(t, r)["code"] != "wait_timeout" {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "cluster", "upgrade", "prod-eks", "-o", "json"); r.code != 2 || errorOf(t, r)["code"] != "confirmation_required" {
		t.Errorf("%+v", r)
	}
}

func TestLogs(t *testing.T) {
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = io.WriteString(w, `[{"id":"s1","name":"Loki","provider":"loki","status":"active","max_lines":200,"max_lookback_seconds":3600}]`)
			return
		}
		_, _ = io.WriteString(w, `{"entries":[{"timestamp":"2026-12-13T10:00:00Z","line":"\u001b[31mtimeout\u001b[0m\nnext","labels":{},"source_id":"s1","provider":"loki"}],"next_cursor":null,"truncated":true,"applied_limits":{},"warnings":[]}`)
	})
	e := newEnv(t)
	e.saveProfile(t, "default", api.URL, "session-access", "session-refresh")
	if r := e.run(t, "logs", "sources", "-o", "json"); len(oneJSON(t, r.stdout).(map[string]any)["items"].([]any)) != 1 {
		t.Errorf("%+v", r)
	}
	r := e.run(t, "logs", "query", "s1", "--namespace", "pay", "--contains", "a,b", "--since", "10m")
	if r.code != 0 || strings.Contains(r.stdout, "\x1b") || strings.Count(r.stdout, "\n") != 1 || !strings.Contains(r.stderr, "more lines match") {
		t.Errorf("%+v", r)
	}
	var body struct {
		Scope   map[string]string
		Filters struct{ Contains []string }
	}
	_ = json.Unmarshal([]byte(api.requests()[1].Body), &body)
	if body.Scope["namespace"] != "pay" || len(body.Filters.Contains) != 1 || body.Filters.Contains[0] != "a,b" {
		t.Errorf("%s", api.requests()[1].Body)
	}
	if r := e.run(t, "logs", "query", "s1", "--limit", "501", "-o", "json"); r.code != 2 {
		t.Errorf("%+v", r)
	}
}

// The server only says "invalid token"; the key itself is fine.
func TestKeysAreToldToUseBrowserLogin(t *testing.T) {
	api := newAPI(t, reply(401, `{"code":"invalid_token","message":"Invalid access token"}`))
	e := keyEnv(t, api)
	for _, args := range [][]string{{"cluster", "list"}, {"logs", "sources"}} {
		r := e.run(t, append(args, "-o", "json")...)
		err := errorOf(t, r)
		if r.code != 3 || err["code"] != "browser_login_required" || !strings.Contains(err["message"].(string), "incidentflow login") {
			t.Errorf("%v: %+v", args, r)
		}
		noSecrets(t, r)
	}
	if r := e.run(t, "incident", "list", "-o", "json"); errorOf(t, r)["code"] != "invalid_token" {
		t.Errorf("%+v", r)
	}
}

func TestInvalidConfigurationIsReported(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.home, ".incidentflow")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("env: [broken"), 0o600)
	if r := e.run(t, "incident", "list", "-o", "json"); r.code == 0 || errorOf(t, r)["message"] == "" {
		t.Errorf("%+v", r)
	}
	if r := e.run(t, "version", "-o", "json"); r.code != 0 {
		t.Errorf("%+v", r)
	}
}

// New CLI without /me on the server: session logins still work.
func TestOldServerWithoutIdentityEndpoint(t *testing.T) {
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/me" {
			reply(404, `{"detail":"Not Found"}`)(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"user":{"id":"u","email":"me@example.test","name":"Me"}}`)
	})
	e := newEnv(t)
	e.saveProfile(t, "default", api.URL, "session-access", "session-refresh")
	if r := e.run(t, "whoami", "-o", "json"); r.code != 0 || oneJSON(t, r.stdout).(map[string]any)["email"] != "me@example.test" {
		t.Errorf("%+v", r)
	}
}
