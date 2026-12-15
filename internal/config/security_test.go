package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolate points HOME at a temp dir and clears every INCIDENTFLOW_* variable.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range configKeys {
		t.Setenv("INCIDENTFLOW_"+strings.ToUpper(k), "")
	}
	return home
}

func TestEveryEnvironmentMapsToItsHost(t *testing.T) {
	cases := []struct {
		env     string
		apiURL  string
		appURL  string
		gateway string
	}{
		{EnvProd, "https://api.incidentflow.io", "https://app.incidentflow.io", "wss://gateway.incidentflow.io/agent-gateway/agents/ws"},
		{EnvDev, "https://dev-api.incidentflow.io", "https://app-dev.incidentflow.io", "wss://gateway-dev.incidentflow.io/agent-gateway/agents/ws"},
		// The agent accepts only wss://; the local gateway is plain ws://, so there is no default.
		{EnvLocal, "http://localhost:8000", "http://localhost:3001", ""},
	}
	if len(cases) != len(envMap) {
		t.Fatalf("envMap has %d environments, the table covers %d: add the new one here", len(envMap), len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			got, err := EnvURLs(tc.env)
			if err != nil {
				t.Fatal(err)
			}
			if got.APIURL != tc.apiURL || got.AppURL != tc.appURL || got.GatewayURL != tc.gateway {
				t.Errorf("got %+v", got)
			}
			if err := ValidateAPIURL(got.APIURL); err != nil {
				t.Errorf("built-in API URL rejected: %v", err)
			}
		})
	}
	for _, bad := range []string{"", "staging", "DEV", "production"} {
		if _, err := EnvURLs(bad); err == nil {
			t.Errorf("EnvURLs(%q) must fail", bad)
		}
	}
}

func TestSaveFileIs0600AndDirIs0700(t *testing.T) {
	home := isolate(t)
	dir := filepath.Join(home, ".incidentflow")
	path := filepath.Join(dir, "config.yaml")

	// An older version (or the user) left both world-readable.
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("env: dev\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{Env: EnvDev, APIURL: "https://dev-api.incidentflow.io"}
	cfg.SetCredentials("access-secret-123", "refresh-secret-456", "ws")
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}

	assertMode(t, dir, 0700)
	assertMode(t, path, 0600)

	entries, _ := os.ReadDir(dir)
	// config.yaml.lock is empty and stays: see tryLock.
	if len(entries) != 2 || entries[1].Name() != "config.yaml.lock" {
		t.Errorf("leftover temp files in %s: %v", dir, entries)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Token != "access-secret-123" || got.RefreshToken != "refresh-secret-456" ||
		got.TokenAPIURL != "https://dev-api.incidentflow.io" {
		t.Errorf("round trip lost data: %+v", got)
	}
}

func TestLoadTightensLoosePermissions(t *testing.T) {
	home := isolate(t)
	dir := filepath.Join(home, ".incidentflow")
	path := filepath.Join(dir, "config.yaml")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("env: dev\ntoken: x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil { // umask may have masked it
		t.Fatal(err)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dir, 0700)
	assertMode(t, path, 0600)
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s: mode %o, want %o", path, got, want)
	}
}

func TestTokenBinding(t *testing.T) {
	const dev = "https://dev-api.incidentflow.io"
	cases := []struct {
		name    string
		cfg     Config
		fromEnv bool
		wantErr string
	}{
		{"same host", Config{Env: EnvDev, APIURL: dev, Token: "t", TokenAPIURL: dev}, false, ""},
		{"trailing slash and default port", Config{Env: EnvDev, APIURL: "https://dev-api.incidentflow.io:443/", Token: "t", TokenAPIURL: dev}, false, ""},
		{"api_url changed to prod", Config{Env: EnvDev, APIURL: "https://api.incidentflow.io", Token: "t", TokenAPIURL: dev}, false, "different API host"},
		{"api_url changed to attacker", Config{Env: EnvDev, APIURL: "https://evil.example", Token: "t", TokenAPIURL: dev}, false, "different API host"},
		{"subdomain is another host", Config{Env: EnvDev, APIURL: "https://x.dev-api.incidentflow.io", Token: "t", TokenAPIURL: dev}, false, "different API host"},
		{"other port", Config{Env: EnvLocal, APIURL: "http://localhost:9000", Token: "t", TokenAPIURL: "http://localhost:8000"}, false, "different API host"},
		{"legacy config bound by env", Config{Env: EnvDev, APIURL: dev, Token: "t"}, false, ""},
		{"legacy config, api_url changed", Config{Env: EnvDev, APIURL: "https://evil.example", Token: "t"}, false, "different API host"},
		{"legacy config, unknown env", Config{Env: "staging", APIURL: dev, Token: "t"}, false, "different API host"},
		{"clear-text http to a remote host", Config{Env: EnvDev, APIURL: "http://dev-api.incidentflow.io", Token: "t", TokenAPIURL: "http://dev-api.incidentflow.io"}, false, "https"},
		{"http to loopback is fine", Config{Env: EnvLocal, APIURL: "http://127.0.0.1:8000", Token: "t", TokenAPIURL: "http://127.0.0.1:8000"}, false, ""},
		{"INCIDENTFLOW_TOKEN is not bound", Config{Env: EnvDev, APIURL: "https://api.incidentflow.io", Token: "t", TokenAPIURL: dev}, true, ""},
		{"no token", Config{Env: EnvDev, APIURL: "https://api.incidentflow.io", TokenAPIURL: dev}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.tokenFromEnv = tc.fromEnv
			err := cfg.CheckTokenBinding()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
			if tc.wantErr == "different API host" && !errors.Is(err, ErrTokenHostMismatch) {
				t.Errorf("error does not wrap ErrTokenHostMismatch: %v", err)
			}
		})
	}
}

// INCIDENTFLOW_API_URL must not silently redirect a stored DEV token.
func TestEnvAPIURLOverrideDoesNotInheritStoredToken(t *testing.T) {
	isolate(t)
	cfg := &Config{Env: EnvDev, APIURL: "https://dev-api.incidentflow.io"}
	cfg.SetCredentials("dev-access-token", "dev-refresh-token", "ws")
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}

	t.Setenv("INCIDENTFLOW_API_URL", "https://api.incidentflow.io")
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.APIURL != "https://api.incidentflow.io" {
		t.Fatalf("env override not applied: %s", got.APIURL)
	}
	if err := got.CheckTokenBinding(); !errors.Is(err, ErrTokenHostMismatch) {
		t.Fatalf("stored DEV token must not be usable against prod, got %v", err)
	}
}

func TestClearCredentialsDropsBinding(t *testing.T) {
	cfg := &Config{Env: EnvDev, APIURL: "https://dev-api.incidentflow.io"}
	cfg.SetCredentials("a-token-value", "r-token-value", "ws")
	cfg.ClearCredentials()
	if cfg.Token != "" || cfg.RefreshToken != "" || cfg.Workspace != "" || cfg.TokenAPIURL != "" {
		t.Errorf("credentials left behind: %+v", cfg)
	}
}

// The environment name selects the agent gateway: with a custom API it must
// not stay "prod", or a new agent would send its credentials there.
func TestEnvironmentFollowsTheAPIURLOverride(t *testing.T) {
	for url, want := range map[string]string{
		"https://api.incidentflow.io":        EnvProd,
		"https://dev-api.incidentflow.io":    EnvDev,
		"http://127.0.0.1:8020":              EnvLocal,
		"http://localhost:9999":              EnvLocal,
		"https://incidentflow.staging.corp":  EnvCustom,
		"https://api.incidentflow.io.evil.x": EnvCustom,
	} {
		t.Run(url, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("INCIDENTFLOW_API_URL", url)
			t.Setenv("INCIDENTFLOW_TOKEN", "token-from-env")
			cfg, err := Load()
			if err != nil || cfg.Env != want {
				t.Errorf("env %q, want %q (%v)", cfg.Env, want, err)
			}
			if want == EnvCustom && GatewayURL(cfg.Env) != "" {
				t.Error("a custom API has no default gateway")
			}
		})
	}
}
