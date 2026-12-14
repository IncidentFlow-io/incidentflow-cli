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
	"github.com/incidentflow/incidentflow-cli/internal/errs"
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

  incidentflow login --token-stdin < "$TOKEN_FILE"

or skip login and set INCIDENTFLOW_API_TOKEN.

With --profile, the login is saved in that profile, which is created when it
does not exist.

Examples:
  incidentflow login              # production (default)
  incidentflow login --env dev    # dev environment
  incidentflow login --env local  # localhost
  incidentflow login --profile dev --env dev`,
	RunE: func(cmd *cobra.Command, args []string) error {
		tokenFlag, _ := cmd.Flags().GetString("token")
		workspaceFlag, _ := cmd.Flags().GetString("workspace")

		cfg, err := loginTarget(cmd)
		if err != nil {
			return err
		}

		tokenStdin, _ := cmd.Flags().GetBool("token-stdin")
		if tokenStdin {
			if tokenFlag != "" {
				return errs.Usage("use either --token or --token-stdin, not both")
			}
			t, err := readTokenStdin()
			if err != nil {
				return err
			}
			tokenFlag = t
		}

		// Personal API key login for CI / scripts.
		if tokenFlag != "" {
			return loginWithToken(cmd.Context(), cfg, tokenFlag, workspaceFlag)
		}

		if output.NonInteractive() {
			return errs.New(errs.Unauthenticated, "interaction_required",
				"browser login needs a person. In scripts use --token-stdin or set INCIDENTFLOW_API_TOKEN")
		}
		return loginWithDevice(cmd.Context(), cfg)
	},
}

// loginTarget is the profile to log in to, without its current credentials.
// The default profile keeps its original behaviour: production unless --env
// says otherwise. A named profile keeps the target it was created with.
func loginTarget(cmd *cobra.Command) (*config.Config, error) {
	name, _, err := config.ActiveProfile()
	if err != nil {
		return nil, err
	}
	env, _ := cmd.Flags().GetString("env")
	if name != config.DefaultProfile && config.ProfileExists(name) && !cmd.Flags().Changed("env") {
		return config.ReadProfile(name)
	}
	if !config.ProfileExists(name) && !cmd.Flags().Changed("env") {
		return nil, errs.Usage("profile %q does not exist. Name its environment to create it:\n  incidentflow login --profile %s --env <prod|dev|local>", name, name)
	}
	urls, err := config.EnvURLs(env)
	if err != nil {
		return nil, errs.Wrap(errs.InvalidArgument, "invalid_argument", err)
	}
	return config.NewProfile(name, urls, env), nil
}

// Overridden in tests.
var (
	openBrowserFunc      = openBrowser
	minPollInterval      = 3 * time.Second
	fallbackPollInterval = 5 * time.Second
)

// loginWithDevice runs the browser-based device login flow.
func loginWithDevice(ctx context.Context, cfg *config.Config) error {
	client := api.NewClient(cfg.APIURL, "", "")

	// 1. Start device session.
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
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}

		resp, err := client.DevicePoll(ctx, start.DeviceCode)
		if err != nil {
			switch {
			case api.IsCode(err, "device_code_expired"):
				return errs.New(errs.Timeout, "device_code_expired", "login timed out. Run:\n  incidentflow login")
			case api.IsCode(err, "device_code_denied"):
				return errs.New(errs.PermissionDenied, "device_code_denied", "authorization was denied in the browser")
			case api.IsCode(err, "invalid_device_code"), api.IsCode(err, "device_code_invalid_state"):
				return errs.New(errs.Unauthenticated, "invalid_device_code", "login session is no longer valid. Run:\n  incidentflow login")
			}
			if ctx.Err() != nil {
				return ctx.Err()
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

	return errs.New(errs.Timeout, "device_code_expired", "login timed out. Run:\n  incidentflow login")
}

// loginWithToken logs in with a Personal API Key (if_pat_...) — for CI and
// scripts. Personal API keys have no refresh token.
func loginWithToken(ctx context.Context, cfg *config.Config, token, workspace string) error {
	output.RegisterSecret(token)
	id, err := api.NewClient(cfg.APIURL, token, workspace).Identity(ctx)
	if err != nil {
		return fmt.Errorf("login failed: %w\n\nMake sure the key is correct and belongs to %s", err, cfg.APIURL)
	}
	// The server decides which workspace a key belongs to.
	switch {
	case id.Workspace != nil && workspace != "" && workspace != id.Workspace.Slug && workspace != id.Workspace.Name && workspace != id.Workspace.ID:
		return errs.New(errs.InvalidArgument, "workspace_mismatch", "the key belongs to workspace %q, not %q", id.Workspace.Slug, workspace)
	case id.Workspace != nil:
		workspace = id.Workspace.Slug
	case workspace == "":
		return errs.Usage("--workspace is required: the server did not say which workspace the key belongs to")
	}

	cfg.SetCredentials(token, "", workspace)
	if err := config.Save(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	reportLogin(cfg, id.User.Email, "token")
	return nil
}

func reportLogin(cfg *config.Config, email, method string) {
	msg := fmt.Sprintf("Logged in as %s", email)
	if cfg.Workspace != "" {
		msg += fmt.Sprintf("\n✓ Workspace: %s", cfg.Workspace)
	}
	msg += fmt.Sprintf("\n✓ Environment: %s (%s)", cfg.Env, cfg.APIURL)
	if cfg.Profile() != config.DefaultProfile {
		msg += "\n✓ Profile: " + cfg.Profile()
	}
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
		return "", errs.Usage("no token on stdin")
	}
	return token, nil
}

var logoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Revoke the current session",
	Long: `Revoke the CLI session on the server and remove local credentials.

For browser logins the server session is revoked (DELETE
/api/v1/auth/sessions/current), which also invalidates the refresh token.
Local credentials are removed even if the server cannot be reached.
A Personal API key is only removed locally; revoke it in the web app.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Only what is saved: a token from the environment is not ours to
		// revoke, and environment overrides must not end up in the file.
		name, _, err := config.ActiveProfile()
		if err != nil {
			return err
		}
		cfg, err := config.ReadProfile(name)
		if err != nil {
			return err
		}

		res := logoutResult{LoggedOut: true}
		if cfg.Token != "" && cfg.RefreshToken != "" {
			res.RevokeAttempted = true
			if err := revokeSession(cmd.Context(), cfg); err != nil {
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
		for _, v := range []string{"INCIDENTFLOW_TOKEN", "INCIDENTFLOW_API_TOKEN"} {
			if os.Getenv(v) != "" {
				output.Warn(v + " is still set and will be used by the next command")
			}
		}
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
func revokeSession(ctx context.Context, cfg *config.Config) error {
	if err := cfg.CheckTokenBinding(); err != nil {
		return err // never send the token to a host it was not issued for
	}
	client := api.NewClient(cfg.APIURL, cfg.Token, cfg.Workspace).
		WithRefresh(cfg.RefreshToken, func(api.TokenPair) error { return nil })
	return client.RevokeSession(ctx)
}

var whoamiCmd = &cobra.Command{
	Use:   "whoami",
	Short: "Show current authenticated user",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if err := cfg.RequireAuth(); err != nil {
			return err
		}

		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return err
		}
		id, err := client.Identity(cmd.Context())
		if err != nil {
			return err
		}
		who := briefIdentity(id, cfg)

		if output.IsJSON() {
			return output.JSON(map[string]any{
				"email":       who.Email,
				"name":        id.User.Name,
				"workspace":   who.Workspace,
				"environment": cfg.Env,
				"app_url":     cfg.AppURL,
				"api_url":     cfg.APIURL,
				"profile":     cfg.Profile(),
				"auth_type":   who.AuthType,
				"role":        who.Role,
				"scopes":      who.Scopes,
			})
		}

		w := output.Out()
		fmt.Fprintf(w, "Email:       %s\n", who.Email)
		fmt.Fprintf(w, "Workspace:   %s\n", who.Workspace)
		fmt.Fprintf(w, "Environment: %s\n", cfg.Env)
		fmt.Fprintf(w, "App URL:     %s\n", cfg.AppURL)
		fmt.Fprintf(w, "API URL:     %s\n", cfg.APIURL)
		return nil
	},
}

func init() {
	annotate(loginCmd, effectAnnotation, effectWrite)
	annotate(loginCmd, sideEffects, "creates a server session and saves credentials on this computer")
	annotate(logoutCmd, effectAnnotation, effectWrite)
	annotate(logoutCmd, sideEffects, "revokes the server session and deletes credentials from this computer")
	annotate(whoamiCmd, effectAnnotation, effectRead)
	annotate(whoamiCmd, operationAnnotation, "getIdentity")
	annotate(whoamiCmd, outputAnnotation, "email,name,workspace,environment,app_url,api_url,profile,auth_type,role,scopes")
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

// prompt reads one line from the terminal and gives up on cancellation.
func prompt(ctx context.Context, label string) (string, error) {
	fmt.Fprint(output.Err(), label)
	lines := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		lines <- strings.TrimSpace(line)
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line := <-lines:
		return line, nil
	}
}
