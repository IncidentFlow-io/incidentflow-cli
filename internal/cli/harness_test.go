package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
)

// Fake secrets. They are long and unique so a leak is easy to find.
const (
	fakeAccess       = "if-test-access-token-7f3a9c1e5b"
	fakeRefresh      = "if-test-refresh-token-2d8e4f6a0c"
	fakeRegistration = "if-test-registration-token-9b1d3f5e7a"
	fakeDeviceCode   = "if-test-device-code-4c6e8a0b2d"
)

var allSecrets = []string{fakeAccess, fakeRefresh, fakeRegistration, fakeDeviceCode}

// env isolates a test: temp HOME, no INCIDENTFLOW_* or KUBECONFIG from the
// developer's machine, fresh output state.
func env(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"ENV", "APP_URL", "API_URL", "WORKSPACE", "TOKEN", "REFRESH_TOKEN", "TOKEN_API_URL", "LOG_FORMAT", "API_TOKEN", "PROFILE"} {
		t.Setenv("INCIDENTFLOW_"+k, "")
	}
	t.Setenv("KUBECONFIG", filepath.Join(home, "no-kubeconfig"))
	t.Setenv("NO_COLOR", "1")
	output.ResetSecrets()
	t.Cleanup(func() {
		output.SetWriters(os.Stdout, os.Stderr)
		output.ResetSecrets()
		api.Transport = nil
		confirmInput = nil
	})
	return home
}

type result struct {
	stdout, stderr string
	err            error
}

func (r result) all() string { return r.stdout + "\n" + r.stderr }

// run executes the CLI like main() does, capturing stdout and stderr.
func run(t *testing.T, args ...string) result {
	t.Helper()
	resetFlags(rootCmd)
	var out, errb bytes.Buffer
	output.SetWriters(&out, &errb)
	rootCmd.SetOut(&errb)
	rootCmd.SetErr(&errb)
	err := execute(context.Background(), args)
	output.SetJSON(false)
	return result{stdout: out.String(), stderr: errb.String(), err: err}
}

// resetFlags undoes the previous run: cobra keeps flag values between Execute calls.
func resetFlags(cmd *cobra.Command) {
	reset := func(f *pflag.Flag) {
		_ = f.Value.Set(f.DefValue)
		f.Changed = false
	}
	cmd.Flags().VisitAll(reset)
	cmd.PersistentFlags().VisitAll(reset)
	cmd.SetContext(nil) //nolint:staticcheck // cobra keeps the context of the previous run
	for _, c := range cmd.Commands() {
		resetFlags(c)
	}
}

// withStdin replaces os.Stdin for the duration of the test.
func withStdin(t *testing.T, content string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(content)
	_, _ = f.Seek(0, 0)
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; _ = f.Close() })
}

// writeConfig stores a logged-in config, as a successful login would.
func writeConfig(t *testing.T, envName, apiURL, token, refresh string) {
	t.Helper()
	cfg := &config.Config{Env: envName, APIURL: apiURL, AppURL: "http://localhost:3001"}
	cfg.SetCredentials(token, refresh, "ws")
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	output.ResetSecrets() // the command under test must register them itself
}

func readConfigFile(t *testing.T, home string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".incidentflow", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func assertNoSecrets(t *testing.T, where, text string) {
	t.Helper()
	for _, s := range allSecrets {
		if strings.Contains(text, s) {
			t.Errorf("%s leaks secret %q:\n%s", where, s, text)
		}
	}
}

// ── fake platform API ─────────────────────────────────────────────────────────

type apiCall struct {
	Method, Host, Path, Auth, Body string
}

// transport answers every request in-process and records where it went.
type transport struct {
	mu      sync.Mutex
	calls   []apiCall
	handler func(apiCall) (int, string)
}

func (tr *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	c := apiCall{req.Method, req.URL.Host, req.URL.Path, req.Header.Get("Authorization"), string(body)}
	tr.mu.Lock()
	tr.calls = append(tr.calls, c)
	tr.mu.Unlock()
	status, resp := tr.handler(c)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(resp)),
		Request:    req,
	}, nil
}

func (tr *transport) snapshot() []apiCall {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]apiCall(nil), tr.calls...)
}

func fastPolling(t *testing.T) {
	oldMin, oldFallback, oldOpen := minPollInterval, fallbackPollInterval, openBrowserFunc
	minPollInterval, fallbackPollInterval = time.Millisecond, time.Millisecond
	openBrowserFunc = func(string) error { return nil }
	t.Cleanup(func() { minPollInterval, fallbackPollInterval, openBrowserFunc = oldMin, oldFallback, oldOpen })
}
