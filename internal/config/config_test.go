package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestEnvURLsMatchDeployedHosts(t *testing.T) {
	for env, want := range map[string]EnvConfig{
		EnvProd: {APIURL: "https://api.incidentflow.io", GatewayURL: "wss://gateway.incidentflow.io/agent-gateway/agents/ws"},
		EnvDev:  {APIURL: "https://dev-api.incidentflow.io", GatewayURL: "wss://gateway-dev.incidentflow.io/agent-gateway/agents/ws"},
	} {
		got, err := EnvURLs(env)
		if err != nil {
			t.Fatal(err)
		}
		if got.APIURL != want.APIURL || got.GatewayURL != want.GatewayURL {
			t.Errorf("%s: got %+v, want %+v", env, got, want)
		}
	}
	// The agent accepts only wss://, and the local gateway is plain ws://.
	if got := GatewayURL(EnvLocal); got != "" {
		t.Errorf("local must have no default gateway, got %q", got)
	}
	if got := AgentAPIURL(EnvLocal, "http://localhost:8000"); got != "http://host.docker.internal:8000" {
		t.Errorf("local agent API URL = %q", got)
	}
	if got := AgentAPIURL(EnvProd, "https://api.incidentflow.io"); got != "https://api.incidentflow.io" {
		t.Errorf("prod agent API URL = %q", got)
	}
}

func TestLoadMigratesStaleAPIURL(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	viper.Reset()
	t.Cleanup(viper.Reset)

	dir := filepath.Join(home, ".incidentflow")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "env: dev\napi_url: https://dev.platform-api.incidentflow.io\nworkspace: ws\ntoken: t\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfgYAML), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIURL != "https://dev-api.incidentflow.io" {
		t.Errorf("APIURL = %q, want the dev-api host", cfg.APIURL)
	}
}
