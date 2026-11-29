package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Authenticate with IncidentFlow",
	Long: `Authenticate with IncidentFlow using browser-based device login.

Opens a browser to the IncidentFlow login page. If you are not yet signed in,
the existing Google SSO flow handles authentication. After signing in, approve
the CLI access request. Credentials are saved automatically.

For CI and scripts, pass a Personal API Key on stdin instead:

  incidentflow login --workspace myworkspace --token-stdin < "$TOKEN_FILE"

or skip login and set INCIDENTFLOW_TOKEN and INCIDENTFLOW_WORKSPACE.

Examples:
  incidentflow login              # production (default)
  incidentflow login --env dev    # dev environment
  incidentflow login --env local  # localhost`,
	RunE: func(cmd *cobra.Command, args []string) error {
		envName, _ := cmd.Flags().GetString("env")
		tokenFlag, _ := cmd.Flags().GetString("token")
		workspaceFlag, _ := cmd.Flags().GetString("workspace")

		envCfg, err := config.EnvURLs(envName)
		if err != nil {
			return err
		}

		cfg, _ := config.Load()
		if cfg == nil {
			cfg = &config.Config{}
		}
		cfg.Env = envName
		cfg.AppURL = envCfg.AppURL
		cfg.APIURL = envCfg.APIURL

		tokenStdin, _ := cmd.Flags().GetBool("token-stdin")
		if tokenStdin {
			if tokenFlag != "" {
				return fmt.Errorf("use either --token or --token-stdin, not both")
			}
			t, err := readTokenStdin()
			if err != nil {
				return err
			}
			tokenFlag = t
		}

		// Personal API key login for CI / scripts.
		if tokenFlag != "" {
			return loginWithToken(cfg, tokenFlag, workspaceFlag)
		}

		return loginWithDevice(cfg)
	},
}

// Overridden in tests.
var (
	openBrowserFunc      = openBrowser
	minPollInterval      = 3 * time.Second
	fallbackPollInterval = 5 * time.Second
)

// loginWithDevice runs the browser-based device login flow.
func loginWithDevice(cfg *config.Config) error {
	client := api.NewClient(cfg.APIURL, "", "")

	// 1. Start device session.
	ctx := context.Background()
	start, err := client.DeviceStart(ctx)
	if err != nil {
		return fmt.Errorf("could not start login session: %w", err)
	}
	// The device code is what the poll exchanges for tokens.
	output.RegisterSecret(start.DeviceCode)

	// 2. Show user code and open browser.
	output.Notice("device_login_started",
		fmt.Sprintf("\nConfirmation code: %s\n\nOpening browser: %s\n\nWaiting for authorization in the browser…\n",
			start.UserCode, start.VerificationURIComplete),
		output.Fields{
			"user_code":        start.UserCode,
			"verification_uri": start.VerificationURIComplete,
			"expires_in":       start.ExpiresIn,
		})
	_ = openBrowserFunc(start.VerificationURIComplete)

	// 3. Poll until approved, denied, expired, or local timeout.
	interval := time.Duration(start.Interval) * time.Second
	if interval < minPollInterval {
		interval = fallbackPollInterval
	}
	deadline := time.Now().Add(time.Duration(start.ExpiresIn) * time.Second)

	for time.Now().Before(deadline) {
		time.Sleep(interval)

		resp, err := client.DevicePoll(ctx, start.DeviceCode)
		if err != nil {
			switch {
			case api.IsCode(err, "device_code_expired"):
				return fmt.Errorf("login timed out. Run:\n  incidentflow login")
			case api.IsCode(err, "device_code_denied"):
				return fmt.Errorf("authorization was denied in the browser")
			case api.IsCode(err, "invalid_device_code"), api.IsCode(err, "device_code_invalid_state"):
				return fmt.Errorf("login session is no longer valid. Run:\n  incidentflow login")
			}
			// transient network or server error — keep polling
			continue
		}

		if resp.Status == "pending" {
			continue
		}

		result, err := resp.Approved()
		if err != nil {
			return fmt.Errorf("parsing login response: %w", err)
		}
		if result == nil {
			continue
		}

		// 4. Save credentials.
		cfg.SetCredentials(result.Tokens.AccessToken, result.Tokens.RefreshToken, result.Workspace)
		if err := config.Save(cfg); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}

		reportLogin(cfg, result.Email, "device")
		return nil
	}

	return fmt.Errorf("login timed out. Run:\n  incidentflow login")
}

// loginWithToken logs in with a Personal API Key (if_pat_...) — for CI and
// scripts. Personal API keys have no refresh token.
func loginWithToken(cfg *config.Config, token, workspace string) error {
	if workspace == "" {
		if !output.Interactive() {
			return fmt.Errorf("--workspace is required when logging in with a token non-interactively")
		}
		workspace = prompt("Workspace slug: ")
	}

	output.RegisterSecret(token)
	client := api.NewClient(cfg.APIURL, token, workspace)
	whoami, err := client.WhoAmI(context.Background())
	if err != nil {
		return fmt.Errorf("login failed: %w\n\nMake sure your token is correct.", err)
	}

	cfg.SetCredentials(token, "", workspace)
	if err := config.Save(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	reportLogin(cfg, whoami.Email, "token")
	return nil
}

func reportLogin(cfg *config.Config, email, method string) {
	msg := fmt.Sprintf("Logged in as %s", email)
	if cfg.Workspace != "" {
		msg += fmt.Sprintf("\n✓ Workspace: %s", cfg.Workspace)
	}
	msg += fmt.Sprintf("\n✓ Environment: %s (%s)", cfg.Env, cfg.APIURL)
	output.Done("login_succeeded", msg, output.Fields{
		"email": email, "workspace": cfg.Workspace, "environment": cfg.Env,
		"api_url": cfg.APIURL, "method": method,
	})
	if output.IsJSON() {
		_ = output.JSON(map[string]string{
			"email": email, "workspace": cfg.Workspace, "environment": cfg.Env,
			"api_url": cfg.APIURL, "method": method,
		})
	}
}

// readTokenStdin reads a token from stdin, so it never appears in shell
// history or in the process list.
func readTokenStdin() (string, error) {
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 64*1024))
	if err != nil {
		return "", fmt.Errorf("reading token from stdin: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", fmt.Errorf("no token on stdin")
	}
	return token, nil
}

var logoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Revoke the CLI session and remove local credentials",
	Long: `Revoke the CLI session on the server and remove local credentials.

For browser logins the server session is revoked (DELETE
/api/v1/auth/sessions/current), which also invalidates the refresh token.
Local credentials are removed even if the server cannot be reached.
A Personal API key is only removed locally; revoke it in the web app.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load()
		if err != nil {
			return err
		}

		res := logoutResult{LoggedOut: true}
		if cfg.Token != "" && cfg.RefreshToken != "" {
			res.RevokeAttempted = true
			if err := revokeSession(cfg); err != nil {
				output.Warn(fmt.Sprintf("Could not revoke the session on the server: %s\n"+
					"The refresh token may stay valid on the server until it expires.", err))
			} else {
				res.SessionRevoked = true
				output.Done("session_revoked", "Session revoked", nil)
			}
		} else if cfg.Token != "" {
			output.Info("A Personal API key was removed locally. Revoke it in the web app if it is no longer needed.")
		}

		cfg.ClearCredentials()
		if err := config.Save(cfg); err != nil {
			return err
		}
		output.Done("logout_succeeded", "Logged out", nil)
		if output.IsJSON() {
			return output.JSON(res)
		}
		return nil
	},
}

type logoutResult struct {
	LoggedOut       bool `json:"logged_out"`
	RevokeAttempted bool `json:"revoke_attempted"`
	SessionRevoked  bool `json:"session_revoked"`
}

// revokeSession revokes the server session. Access tokens are short-lived,
// so an expired one is refreshed first: otherwise most logouts would get 401
// and leave the session (and its refresh token) alive.
func revokeSession(cfg *config.Config) error {
	if err := cfg.CheckTokenBinding(); err != nil {
		return err // never send the token to a host it was not issued for
	}
	client := api.NewClient(cfg.APIURL, cfg.Token, cfg.Workspace).
		WithRefresh(cfg.RefreshToken, func(api.TokenPair) error { return nil })
	return client.RevokeSession(context.Background())
}

var whoamiCmd = &cobra.Command{
	Use:   "whoami",
	Short: "Show current authenticated user",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if !cfg.IsAuthenticated() {
			return fmt.Errorf("not logged in. Run:\n  incidentflow login")
		}

		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return err
		}
		whoami, err := client.WhoAmI(context.Background())
		if err != nil {
			return err
		}

		if output.IsJSON() {
			return output.JSON(map[string]string{
				"email":       whoami.Email,
				"name":        whoami.Name,
				"workspace":   cfg.Workspace,
				"environment": cfg.Env,
				"app_url":     cfg.AppURL,
				"api_url":     cfg.APIURL,
			})
		}

		w := output.Out()
		fmt.Fprintf(w, "Email:       %s\n", whoami.Email)
		fmt.Fprintf(w, "Workspace:   %s\n", cfg.Workspace)
		fmt.Fprintf(w, "Environment: %s\n", cfg.Env)
		fmt.Fprintf(w, "App URL:     %s\n", cfg.AppURL)
		fmt.Fprintf(w, "API URL:     %s\n", cfg.APIURL)
		return nil
	},
}

func init() {
	loginCmd.Flags().String("env", config.EnvProd, "Environment (prod, dev, local)")
	loginCmd.Flags().String("workspace", "", "Workspace slug (with --token-stdin)")
	loginCmd.Flags().Bool("token-stdin", false, "Read a Personal API Key from stdin (CI/scripts)")
	// --token leaks into shell history and the process list; kept hidden for
	// backward compatibility only. Prefer --token-stdin or INCIDENTFLOW_TOKEN.
	loginCmd.Flags().String("token", "", "")
	_ = loginCmd.Flags().MarkHidden("token")
}

func openBrowser(url string) error {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
		args = []string{url}
	case "linux":
		cmd = "xdg-open"
		args = []string{url}
	case "windows":
		cmd = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", url}
	default:
		return fmt.Errorf("unsupported platform")
	}

	return exec.Command(cmd, args...).Start()
}

func prompt(label string) string {
	fmt.Fprint(output.Err(), label)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	return strings.TrimSpace(line)
}
