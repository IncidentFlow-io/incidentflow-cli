package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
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

// envOfURL names the environment an API URL belongs to. The name selects the
// agent gateway, so it must follow INCIDENTFLOW_API_URL: otherwise an agent of
// one environment would present its credentials to the gateway of another.
func envOfURL(apiURL string) string {
	for name, e := range envMap {
		if SameOrigin(e.APIURL, apiURL) {
			return name
		}
	}
	if u, err := url.Parse(apiURL); err == nil {
		if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || ip.IsLoopback() {
			return EnvLocal
		}
	}
	return EnvCustom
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

	// tokenFromEnv is true when the access token came from INCIDENTFLOW_TOKEN
	// or INCIDENTFLOW_API_TOKEN: the caller then supplies the token and its
	// target together (see resolveAPIToken for the second one).
	tokenFromEnv bool
	// tokenErr is why INCIDENTFLOW_API_TOKEN may not be used.
	tokenErr error
	// fileEnv is the environment saved in the file, before INCIDENTFLOW_ENV.
	fileEnv string
	profile string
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

// Load reads the active profile (see ActiveProfile) and applies INCIDENTFLOW_*
// environment variables on top of it.
func Load() (*Config, error) {
	name, explicit, err := ActiveProfile()
	if err != nil {
		return nil, err
	}
	return loadProfile(name, explicit)
}

func loadProfile(name string, explicit bool) (*Config, error) {
	path, err := ProfilePath(name)
	if err != nil {
		return nil, err
	}
	if !ProfileExists(name) {
		return nil, errProfileNotFound(name)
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
	cfg.profile = name
	if cfg.tokenFromEnv = os.Getenv("INCIDENTFLOW_TOKEN") != ""; cfg.tokenFromEnv && os.Getenv("INCIDENTFLOW_REFRESH_TOKEN") == "" {
		// The saved refresh token belongs to another identity: never fall
		// back to it when the key from the environment is rejected.
		cfg.RefreshToken = ""
	}

	// INCIDENTFLOW_ENV selects the environment's URLs too. On its own it used
	// to change only the name, so a DEV token could be sent to production.
	saved, err := ReadProfile(name)
	if err != nil {
		return nil, err
	}
	cfg.fileEnv = saved.Env
	if envName := os.Getenv("INCIDENTFLOW_ENV"); envName != "" {
		e, err := EnvURLs(envName)
		if err != nil {
			return nil, errs.Wrap(errs.InvalidArgument, "invalid_argument", err)
		}
		if os.Getenv("INCIDENTFLOW_API_URL") == "" {
			cfg.APIURL = e.APIURL
		}
		if os.Getenv("INCIDENTFLOW_APP_URL") == "" {
			cfg.AppURL = e.AppURL
		}
	}

	cfg.backfill()
	if os.Getenv("INCIDENTFLOW_API_URL") != "" && os.Getenv("INCIDENTFLOW_ENV") == "" {
		cfg.Env = envOfURL(cfg.APIURL)
		if os.Getenv("INCIDENTFLOW_APP_URL") == "" && !SameOrigin(saved.APIURL, cfg.APIURL) {
			if cfg.AppURL = envMap[cfg.Env].AppURL; cfg.AppURL == "" {
				cfg.AppURL = cfg.APIURL
			}
		}
	}
	cfg.resolveAPIToken(explicit)
	output.RegisterSecret(cfg.Token)
	output.RegisterSecret(cfg.RefreshToken)
	return &cfg, nil
}

// backfill repairs values written by earlier CLI versions and fills defaults.
func (c *Config) backfill() {
	if env, ok := staleAPIURLs[c.APIURL]; ok {
		c.APIURL = envMap[env].APIURL
	}
	if env, ok := staleAPIURLs[c.TokenAPIURL]; ok {
		c.TokenAPIURL = envMap[env].APIURL
	}
	if c.APIURL == "" {
		c.APIURL = envMap[EnvProd].APIURL
	}
	if c.AppURL == "" {
		c.AppURL = envMap[EnvProd].AppURL
	}
	if c.Env == "" {
		c.Env = EnvProd
	}
}

// resolveAPIToken decides whether INCIDENTFLOW_API_TOKEN, the variable the
// Public API docs use with curl, applies to this command.
//
//   - INCIDENTFLOW_TOKEN always wins.
//   - Credentials saved in the profile win when they belong to the target host:
//     an exported API key never silently replaces a login.
//   - Otherwise the key is used when the caller named the target (--profile,
//     INCIDENTFLOW_PROFILE, INCIDENTFLOW_ENV, INCIDENTFLOW_API_URL) or when the
//     target is production, the documented default.
//   - Otherwise the key is not sent anywhere: the saved profile points at
//     another environment and nothing says the key belongs there.
func (c *Config) resolveAPIToken(explicitProfile bool) {
	key := strings.TrimSpace(os.Getenv(apiTokenEnvVar))
	if key == "" || c.tokenFromEnv {
		return
	}
	output.RegisterSecret(key)
	if c.Token != "" && c.CheckTokenBinding() == nil {
		return
	}
	explicit := explicitProfile || os.Getenv("INCIDENTFLOW_API_URL") != "" || os.Getenv("INCIDENTFLOW_ENV") != ""
	if !explicit && !SameOrigin(c.APIURL, envMap[EnvProd].APIURL) {
		c.tokenErr = errs.New(errs.InvalidArgument, "ambiguous_environment",
			"%s is set, but profile %q points at %s and nothing says the key belongs there. "+
				"Name the target, for example:\n  incidentflow --profile %s ...\n  INCIDENTFLOW_ENV=prod incidentflow ...",
			apiTokenEnvVar, c.Profile(), c.APIURL, c.Profile())
		return
	}
	c.Token, c.RefreshToken, c.tokenFromEnv = key, "", true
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

// Save writes the profile under its lock.
func Save(cfg *Config) error {
	release, err := lockProfile(context.Background(), cfg.Profile())
	if err != nil {
		return err
	}
	defer release()
	return cfg.save()
}

func (c *Config) save() error {
	path, err := ProfilePath(c.Profile())
	if err != nil {
		return err
	}
	data, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	return writeFileAtomic(path, data)
}

// secureDir creates ~/.incidentflow (and profiles/) readable by the owner only.
func secureDir(dir string) error {
	root, err := Dir()
	if err != nil {
		return err
	}
	for _, d := range []string{root, dir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return err
		}
		// MkdirAll leaves an existing directory's mode alone.
		if err := os.Chmod(d, 0700); err != nil {
			return err
		}
	}
	return nil
}

// writeFileAtomic writes a 0600 temp file and renames it over path, so tokens
// are never readable by others, a crash never leaves a partial file and
// concurrent readers see either the old or the new content.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := secureDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*.tmp")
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
	c.tokenErr = nil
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
	// The server binds every token to a workspace; a key from the environment
	// does not need INCIDENTFLOW_WORKSPACE as well.
	return c.Token != "" && (c.Workspace != "" || c.tokenFromEnv)
}

// RequireAuth returns why the profile cannot authenticate, or nil.
func (c *Config) RequireAuth() error {
	if c.tokenErr != nil {
		return c.tokenErr
	}
	if !c.IsAuthenticated() {
		hint := "incidentflow login"
		if c.Profile() != DefaultProfile {
			hint += " --profile " + c.Profile()
		}
		return errs.New(errs.Unauthenticated, "not_logged_in",
			"not logged in. Run:\n  %s\nor set INCIDENTFLOW_API_TOKEN to a personal API key", hint)
	}
	return c.CheckTokenBinding()
}

// AuthMethod says where the token comes from: "session", "api_key", "env" or "".
func (c *Config) AuthMethod() string {
	switch {
	case c.Token == "":
		return ""
	case c.tokenFromEnv:
		return "env"
	case c.RefreshToken != "":
		return "session"
	default:
		return "api_key"
	}
}

// ErrTokenHostMismatch means the stored credentials belong to another API host.
var ErrTokenHostMismatch = errors.New("stored credentials were issued for a different API host")

// CheckTokenBinding reports whether the stored token may be sent to APIURL.
// It fails when APIURL is not https (except loopback), or when the token was
// issued by another host. A token from INCIDENTFLOW_TOKEN is not bound: the
// caller supplies the token and INCIDENTFLOW_API_URL together.
func (c *Config) CheckTokenBinding() error {
	if err := ValidateAPIURL(c.APIURL); err != nil {
		return errs.Wrap(errs.InvalidArgument, "invalid_api_url", err)
	}
	if c.tokenErr != nil {
		return c.tokenErr
	}
	if c.Token == "" || c.tokenFromEnv {
		return nil
	}
	bound := c.boundURL()
	if bound == "" || !SameOrigin(bound, c.APIURL) {
		issued := bound
		if issued == "" {
			issued = "an unknown host"
		}
		return errs.Wrap(errs.Unauthenticated, "credentials_host_mismatch",
			fmt.Errorf("%w: issued for %s, but the API URL is now %s. Run:\n  incidentflow login --env <env>",
				ErrTokenHostMismatch, issued, c.APIURL))
	}
	return nil
}

// boundURL is the API the stored tokens were issued by.
func (c *Config) boundURL() string {
	if c.TokenAPIURL != "" {
		return c.TokenAPIURL
	}
	// Configs written before token binding: the token came from the login for
	// the environment saved in the file, whatever INCIDENTFLOW_ENV says now.
	env := c.fileEnv
	if env == "" {
		env = c.Env
	}
	return envMap[env].APIURL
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
