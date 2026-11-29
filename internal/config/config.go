package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

const (
	DefaultChartRef  = "oci://ghcr.io/incidentflow-io/charts/incidentflow-k8s-agent"
	DefaultNamespace = "incidentflow-agent"
	DefaultRelease   = "incidentflow-k8s-agent"
)

// Env names
const (
	EnvProd  = "prod"
	EnvDev   = "dev"
	EnvLocal = "local"
)

type EnvConfig struct {
	AppURL string
	APIURL string
	// GatewayURL is the agent WebSocket gateway as seen from inside the
	// cluster. It must be wss://: the agent refuses plaintext WebSockets.
	GatewayURL string
	// AgentAPIURL is the platform API as seen from inside the cluster. Empty
	// means APIURL. Local clusters (kind, Docker Desktop) cannot reach the
	// host's localhost, so the local environment uses host.docker.internal.
	AgentAPIURL string
}

// Hostnames match the Istio VirtualServices in
// infrastructure/helm/istio-config/values.yaml.
var envMap = map[string]EnvConfig{
	EnvProd: {
		AppURL:     "https://app.incidentflow.io",
		APIURL:     "https://api.incidentflow.io",
		GatewayURL: "wss://gateway.incidentflow.io/agent-gateway/agents/ws",
	},
	EnvDev: {
		AppURL:     "https://app-dev.incidentflow.io",
		APIURL:     "https://dev-api.incidentflow.io",
		GatewayURL: "wss://gateway-dev.incidentflow.io/agent-gateway/agents/ws",
	},
	// Local has no default gateway: the agent accepts only wss://, and the
	// local agent-gateway serves plain ws://. Pass --gateway-url with a
	// TLS endpoint, or install against --env dev.
	EnvLocal: {
		AppURL:      "http://localhost:3001",
		APIURL:      "http://localhost:8000",
		AgentAPIURL: "http://host.docker.internal:8000",
	},
}

// staleAPIURLs are API URLs that earlier CLI versions wrote to config.yaml.
// They never resolved in DNS; Load rewrites them to the current URL.
var staleAPIURLs = map[string]string{
	"https://platform-api.incidentflow.io":     EnvProd,
	"https://dev.platform-api.incidentflow.io": EnvDev,
}

// GatewayURL returns the agent gateway URL for an environment ("" if none).
func GatewayURL(env string) string {
	return envMap[env].GatewayURL
}

// AgentAPIURL returns the platform API URL an in-cluster agent should use for
// an environment, or apiURL when the environment has no separate value.
func AgentAPIURL(env, apiURL string) string {
	if u := envMap[env].AgentAPIURL; u != "" {
		return u
	}
	return apiURL
}

// EnvURLs returns the AppURL and APIURL for the given env name.
// Returns an error if the env name is not recognized.
func EnvURLs(env string) (EnvConfig, error) {
	e, ok := envMap[env]
	if !ok {
		return EnvConfig{}, fmt.Errorf("unknown environment %q — valid values: prod, dev, local", env)
	}
	return e, nil
}

type Config struct {
	Env       string `mapstructure:"env"       yaml:"env"`
	AppURL    string `mapstructure:"app_url"   yaml:"app_url"`
	APIURL    string `mapstructure:"api_url"   yaml:"api_url"`
	Workspace string `mapstructure:"workspace" yaml:"workspace"`
	Token     string `mapstructure:"token"     yaml:"token"`
	// RefreshToken is set only for browser (device) logins. Personal API keys
	// passed with --token or INCIDENTFLOW_TOKEN have no refresh token.
	RefreshToken string `mapstructure:"refresh_token" yaml:"refresh_token"`
	// TokenAPIURL is the API URL the stored tokens were issued by. Tokens are
	// only ever sent there: if api_url later changes (config edit,
	// INCIDENTFLOW_API_URL) the CLI refuses to use them until a fresh login.
	TokenAPIURL string `mapstructure:"token_api_url" yaml:"token_api_url"`

	// tokenFromEnv is true when the access token came from INCIDENTFLOW_TOKEN:
	// the caller then supplies the token and the API URL together.
	tokenFromEnv bool
}

// configKeys are the keys read from the config file and from INCIDENTFLOW_* env vars.
var configKeys = []string{"env", "app_url", "api_url", "workspace", "token", "refresh_token", "token_api_url"}

// DefaultAPIURL returns the production API URL (used as fallback by other packages).
func DefaultAPIURL() string {
	return envMap[EnvProd].APIURL
}

func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".incidentflow"), nil
}

// Path is the config file holding the credentials (~/.incidentflow/config.yaml).
// The CLI does not use the macOS Keychain; the file is kept 0600 in a 0700 dir.
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

func Load() (*Config, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}

	// A fresh viper instance per call: the global one keeps values from
	// earlier Set calls, which would outrank the file and the environment.
	v := viper.New()
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	v.SetEnvPrefix("INCIDENTFLOW")
	// Bind explicitly: AutomaticEnv alone is ignored by Unmarshal for keys
	// that are absent from the config file (e.g. in CI with no config file).
	for _, key := range configKeys {
		if err := v.BindEnv(key); err != nil {
			return nil, err
		}
	}

	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !errors.As(err, &notFound) && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	} else {
		tightenPermissions(path)
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, err
	}
	cfg.tokenFromEnv = os.Getenv("INCIDENTFLOW_TOKEN") != ""
	output.RegisterSecret(cfg.Token)
	output.RegisterSecret(cfg.RefreshToken)

	// Migrate API URLs written by earlier CLI versions.
	if env, ok := staleAPIURLs[cfg.APIURL]; ok {
		cfg.APIURL = envMap[env].APIURL
	}
	if env, ok := staleAPIURLs[cfg.TokenAPIURL]; ok {
		cfg.TokenAPIURL = envMap[env].APIURL
	}

	// Back-fill defaults for configs written before env support
	if cfg.APIURL == "" {
		cfg.APIURL = envMap[EnvProd].APIURL
	}
	if cfg.AppURL == "" {
		cfg.AppURL = envMap[EnvProd].AppURL
	}
	if cfg.Env == "" {
		cfg.Env = EnvProd
	}

	return &cfg, nil
}

// tightenPermissions repairs a config file or directory that an older CLI
// version, or the user, left readable by others.
func tightenPermissions(path string) {
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0077 != 0 {
		_ = os.Chmod(path, 0600)
	}
	dir := filepath.Dir(path)
	if fi, err := os.Stat(dir); err == nil && fi.Mode().Perm()&0077 != 0 {
		_ = os.Chmod(dir, 0700)
	}
}

func Save(cfg *Config) error {
	path, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)

	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// MkdirAll leaves an existing directory's mode alone.
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}

	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("writing config: %w", err)
	}

	// Write a 0600 temp file and rename it over the config, so the tokens
	// are never readable by others and a crash never leaves a partial file.
	f, err := os.CreateTemp(dir, ".config-*.yaml")
	if err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing config: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	return nil
}

// SetCredentials stores a token pair and binds it to the API URL it was
// issued by.
func (c *Config) SetCredentials(token, refreshToken, workspace string) {
	c.Token = token
	c.RefreshToken = refreshToken
	c.Workspace = workspace
	c.TokenAPIURL = c.APIURL
	c.tokenFromEnv = false
	output.RegisterSecret(token)
	output.RegisterSecret(refreshToken)
}

// ClearCredentials removes the tokens and workspace but keeps the environment.
func (c *Config) ClearCredentials() {
	c.Token = ""
	c.RefreshToken = ""
	c.Workspace = ""
	c.TokenAPIURL = ""
}

func (c *Config) IsAuthenticated() bool {
	return c.Token != "" && c.Workspace != ""
}

// ErrTokenHostMismatch means the stored credentials belong to another API host.
var ErrTokenHostMismatch = errors.New("stored credentials were issued for a different API host")

// CheckTokenBinding reports whether the stored token may be sent to APIURL.
// It fails when APIURL is not https (except loopback), or when the token was
// issued by another host. A token from INCIDENTFLOW_TOKEN is not bound: the
// caller supplies the token and INCIDENTFLOW_API_URL together.
func (c *Config) CheckTokenBinding() error {
	if err := ValidateAPIURL(c.APIURL); err != nil {
		return err
	}
	if c.Token == "" || c.tokenFromEnv {
		return nil
	}
	bound := c.TokenAPIURL
	if bound == "" {
		// Configs written before token binding: the token came from the
		// login for this environment.
		bound = envMap[c.Env].APIURL
	}
	if bound == "" || !SameOrigin(bound, c.APIURL) {
		issued := bound
		if issued == "" {
			issued = "an unknown host"
		}
		return fmt.Errorf("%w: issued for %s, but the API URL is now %s. Run:\n  incidentflow login --env <env>",
			ErrTokenHostMismatch, issued, c.APIURL)
	}
	return nil
}

// ValidateAPIURL rejects API URLs that would send tokens in clear text.
func ValidateAPIURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid API URL %q", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if IsLoopback(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("refusing to send credentials to %q: the API URL must use https", raw)
}

// IsLoopback reports whether host is localhost or a loopback IP.
func IsLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// SameOrigin reports whether two URLs share scheme, host and port.
func SameOrigin(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(hostPort(ua), hostPort(ub))
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https", "wss":
			port = "443"
		case "http", "ws":
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}
