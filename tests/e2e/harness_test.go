// Package e2e runs the real binary as a subprocess against a local mock API.
package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "incidentflow-e2e")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "incidentflow")
	build := exec.Command("go", "build", "-o", binary,
		"-ldflags", "-X github.com/incidentflow/incidentflow-cli/internal/cli.Version=v9.9.9-test",
		"github.com/incidentflow/incidentflow-cli/cmd/incidentflow")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", out)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	stdout, stderr string
	code           int
}

type cliEnv struct {
	home string
	vars []string
}

func newEnv(t *testing.T) *cliEnv {
	t.Helper()
	return &cliEnv{home: t.TempDir()}
}

func (e *cliEnv) with(vars ...string) *cliEnv {
	return &cliEnv{home: e.home, vars: append(append([]string(nil), e.vars...), vars...)}
}

func (e *cliEnv) command(args ...string) *exec.Cmd {
	cmd := exec.Command(binary, args...)
	cmd.Env = append([]string{"HOME=" + e.home, "PATH=" + os.Getenv("PATH")}, e.vars...)
	return cmd
}

func (e *cliEnv) run(t *testing.T, args ...string) result {
	t.Helper()
	return e.runStdin(t, "", args...)
}

func (e *cliEnv) runStdin(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	cmd := e.command(args...)
	cmd.Stdin = strings.NewReader(stdin)
	return begin(t, cmd)()
}

// begin starts cmd and returns a function that waits for its result.
func begin(t *testing.T, cmd *exec.Cmd) func() result {
	t.Helper()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		t.Errorf("starting the CLI: %v", err)
		return func() result { return result{code: -1} }
	}
	return func() result {
		var exit *exec.ExitError
		if err := cmd.Wait(); err != nil && !errors.As(err, &exit) {
			t.Errorf("running the CLI: %v", err)
		}
		return result{out.String(), errb.String(), cmd.ProcessState.ExitCode()}
	}
}

// saveProfile writes a logged-in profile file, as `login` would.
func (e *cliEnv) saveProfile(t *testing.T, name, apiURL, access, refresh string) string {
	t.Helper()
	dir := filepath.Join(e.home, ".incidentflow")
	path := filepath.Join(dir, "config.yaml")
	if name != "default" {
		dir = filepath.Join(dir, "profiles")
		path = filepath.Join(dir, name+".yaml")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("env: local\napi_url: %s\napp_url: %s\nworkspace: ws\ntoken: %s\nrefresh_token: %q\ntoken_api_url: %s\n",
		apiURL, apiURL, access, refresh, apiURL)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

type request struct {
	Method, Path, Query, Auth, Body string
}

// mockAPI records requests; h answers them.
type mockAPI struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []request
}

func newAPI(t *testing.T, h http.HandlerFunc) *mockAPI {
	t.Helper()
	m := &mockAPI{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		m.mu.Lock()
		m.reqs = append(m.reqs, request{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), string(body)})
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "req-test")
		h(w, r)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *mockAPI) requests() []request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]request(nil), m.reqs...)
}

func (m *mockAPI) count(path string) int {
	n := 0
	for _, r := range m.requests() {
		if r.Path == path {
			n++
		}
	}
	return n
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// oneJSON asserts that s is exactly one JSON document without ANSI codes.
func oneJSON(t *testing.T, s string) any {
	t.Helper()
	if strings.Contains(s, "\x1b") {
		t.Errorf("ANSI escape in %q", s)
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %q (%v)", s, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatalf("more than one JSON document: %q", s)
	}
	return v
}

func errorOf(t *testing.T, r result) map[string]any {
	t.Helper()
	if r.stdout != "" {
		t.Errorf("stdout must be empty on error, got %q", r.stdout)
	}
	body, _ := oneJSON(t, r.stderr).(map[string]any)
	e, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error object in %q", r.stderr)
	}
	return e
}

// sessionAPI is a server with single-use refresh tokens, like the platform.
type sessionAPI struct {
	*mockAPI
	mu              sync.Mutex
	access, refresh string
	generation      int
	refreshDelay    time.Duration
}

func newSessionAPI(t *testing.T) *sessionAPI {
	s := &sessionAPI{access: "access-token-0", refresh: "refresh-token-0"}
	s.mockAPI = newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			var in struct {
				RefreshToken string `json:"refresh_token"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			s.mu.Lock()
			if in.RefreshToken != s.refresh {
				s.mu.Unlock()
				reply(401, `{"code":"invalid_token","message":"Refresh token already used","request_id":"r"}`)(w, r)
				return
			}
			s.generation++
			s.access = fmt.Sprintf("access-token-%d", s.generation)
			s.refresh = fmt.Sprintf("refresh-token-%d", s.generation)
			body := fmt.Sprintf(`{"tokens":{"access_token":%q,"refresh_token":%q}}`, s.access, s.refresh)
			delay := s.refreshDelay
			s.mu.Unlock()
			time.Sleep(delay)
			_, _ = io.WriteString(w, body)
			return
		}
		s.mu.Lock()
		ok := r.Header.Get("Authorization") == "Bearer "+s.access
		s.mu.Unlock()
		if !ok {
			reply(401, `{"code":"token_expired","message":"Access token expired","request_id":"r"}`)(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"user":{"id":"u","email":"me@example.test","name":"Me"}}`)
	})
	return s
}

// expire makes the server reject the current access token.
func (s *sessionAPI) expire() {
	s.mu.Lock()
	s.access = "expired-on-server"
	s.mu.Unlock()
}
