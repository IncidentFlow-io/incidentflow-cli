package cli

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// profileInfo is a profile without its credentials.
type profileInfo struct {
	Name        string `json:"name"`
	Current     bool   `json:"current"`
	Environment string `json:"environment"`
	APIURL      string `json:"api_url"`
	AppURL      string `json:"app_url"`
	Workspace   string `json:"workspace"`
	// Auth is session, api_key or none: what is stored, not what is valid.
	Auth string `json:"auth"`
}

func describeProfile(name, current string) (profileInfo, error) {
	cfg, err := config.ReadProfile(name)
	if err != nil {
		return profileInfo{}, err
	}
	auth := "none"
	switch {
	case cfg.RefreshToken != "":
		auth = "session"
	case cfg.Token != "":
		auth = "api_key"
	}
	return profileInfo{Name: name, Current: name == current, Environment: cfg.Env,
		APIURL: cfg.APIURL, AppURL: cfg.AppURL, Workspace: cfg.Workspace, Auth: auth}, nil
}

func newProfileCmd() *cobra.Command {
	cmd := group("profile", "Manage IncidentFlow targets and their credentials")
	cmd.Long = `Manage IncidentFlow targets and their credentials.

A profile is one IncidentFlow environment and the login for it. A command uses
the first of: --profile, INCIDENTFLOW_PROFILE, the profile chosen with
` + "`profile use`" + `, and "default". --profile never changes the saved choice.

Stored credentials are only ever sent to the API host that issued them.
Kubernetes contexts are separate: use --kube-context on cluster commands.`

	list := &cobra.Command{
		Use: "list", Short: "List profiles", Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			names, err := config.Profiles()
			if err != nil {
				return err
			}
			current, _, err := config.ActiveProfile()
			if err != nil {
				return err
			}
			items, rows := []profileInfo{}, [][]string{}
			for _, name := range names {
				p, err := describeProfile(name, current)
				if err != nil {
					return err
				}
				items = append(items, p)
				mark := ""
				if p.Current {
					mark = "*"
				}
				rows = append(rows, []string{name, mark, p.Environment, p.Auth, p.Workspace, p.APIURL})
			}
			if output.IsJSON() {
				return output.JSON(map[string]any{"items": items})
			}
			return output.Table([]string{"NAME", "CURRENT", "ENV", "AUTH", "WORKSPACE", "API URL"}, rows)
		},
	}
	current := &cobra.Command{
		Use: "current", Short: "Print the profile in use", Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, _, err := config.ActiveProfile()
			if err != nil {
				return err
			}
			if output.IsJSON() {
				return output.JSON(map[string]string{"name": name})
			}
			_, err = fmt.Fprintln(output.Out(), name)
			return err
		},
	}
	show := &cobra.Command{
		Use: "show [profile]", Short: "Show a profile without its credentials", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			active, _, err := config.ActiveProfile()
			if err != nil {
				return err
			}
			name := active
			if len(args) == 1 {
				name = args[0]
			}
			p, err := describeProfile(name, active)
			if err != nil {
				return err
			}
			return printProfile(p)
		},
	}
	add := &cobra.Command{
		Use: "add <profile>", Short: "Create a profile", Args: exactArgs("profile"),
		Example: "  incidentflow profile add dev --env dev\n  incidentflow login --profile dev",
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := config.ValidateProfileName(name); err != nil {
				return err
			}
			if config.ProfileExists(name) {
				return errs.New(errs.Conflict, "profile_exists", "profile %q already exists", name)
			}
			cfg, err := profileTarget(cmd, name)
			if err != nil {
				return err
			}
			if err := config.Save(cfg); err != nil {
				return err
			}
			output.Done("profile_created", fmt.Sprintf("Profile %s created (%s). Log in with:\n  incidentflow login --profile %s", name, cfg.APIURL, name), nil)
			if !output.IsJSON() {
				return nil
			}
			active, _, err := config.ActiveProfile()
			if err != nil {
				return err
			}
			p, err := describeProfile(name, active)
			if err != nil {
				return err
			}
			return printProfile(p)
		},
	}
	add.Flags().String("env", config.EnvProd, "Environment: prod, dev, local")
	add.Flags().String("api-url", "", "API URL of a self-hosted IncidentFlow, instead of --env")
	add.Flags().String("app-url", "", "Web app URL that belongs to --api-url")
	add.MarkFlagsMutuallyExclusive("env", "api-url")

	use := &cobra.Command{
		Use: "use <profile>", Short: "Choose the profile used by default", Args: exactArgs("profile"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := config.UseProfile(args[0]); err != nil {
				return err
			}
			output.Done("profile_selected", "Using profile "+args[0], nil)
			if active, explicit, err := config.ActiveProfile(); err == nil && explicit && active != args[0] {
				output.Warn(fmt.Sprintf("INCIDENTFLOW_PROFILE or --profile still selects %q here", active))
			}
			if output.IsJSON() {
				return output.JSON(map[string]string{"name": args[0]})
			}
			return nil
		},
	}
	remove := &cobra.Command{
		Use: "remove <profile>", Short: "Delete a profile and its stored credentials", Args: exactArgs("profile"),
		Long: `Delete a profile and its stored credentials from this computer.

This does not end the session on the server. To do that as well, run
  incidentflow logout --profile <profile>
first.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if name != config.DefaultProfile {
				p, err := describeProfile(name, "")
				if err != nil {
					return err
				}
				if p.Auth != "none" {
					if err := confirm(cmd, fmt.Sprintf("Delete profile %q and its stored credentials?", name)); err != nil {
						return err
					}
				}
			}
			if err := config.RemoveProfile(name); err != nil {
				return err
			}
			output.Done("profile_removed", "Profile "+name+" removed", nil)
			if output.IsJSON() {
				return output.JSON(map[string]any{"name": name, "removed": true})
			}
			return nil
		},
	}
	addYesFlag(remove)

	for _, c := range []*cobra.Command{list, current, show} {
		annotate(c, effectAnnotation, effectLocal)
	}
	for c, what := range map[*cobra.Command]string{
		add: "creates a file in ~/.incidentflow", use: "changes the default profile of this computer",
		remove: "deletes the profile's stored credentials from this computer",
	} {
		annotate(c, effectAnnotation, effectWrite)
		annotate(c, sideEffects, what)
	}
	cmd.AddCommand(list, current, show, add, use, remove)
	return cmd
}

func printProfile(p profileInfo) error {
	if output.IsJSON() {
		return output.JSON(p)
	}
	output.Pairs(
		output.Pair{Label: "Profile", Value: p.Name}, output.Pair{Label: "Environment", Value: p.Environment},
		output.Pair{Label: "API URL", Value: p.APIURL}, output.Pair{Label: "App URL", Value: p.AppURL},
		output.Pair{Label: "Workspace", Value: p.Workspace}, output.Pair{Label: "Stored login", Value: strings.ReplaceAll(p.Auth, "_", " ")},
	)
	return nil
}

func profileTarget(cmd *cobra.Command, name string) (*config.Config, error) {
	apiURL, _ := cmd.Flags().GetString("api-url")
	appURL, _ := cmd.Flags().GetString("app-url")
	if apiURL == "" {
		if appURL != "" {
			return nil, errs.Usage("--app-url needs --api-url")
		}
		env, _ := cmd.Flags().GetString("env")
		urls, err := config.EnvURLs(env)
		if err != nil {
			return nil, errs.Wrap(errs.InvalidArgument, "invalid_argument", err)
		}
		return config.NewProfile(name, urls, env), nil
	}
	for flag, u := range map[string]string{"--api-url": apiURL, "--app-url": appURL} {
		if u != "" {
			if err := checkBaseURL(u); err != nil {
				return nil, errs.Usage("invalid %s: %v", flag, err)
			}
		}
	}
	return config.NewProfile(name, config.EnvConfig{APIURL: strings.TrimRight(apiURL, "/"),
		AppURL: strings.TrimRight(cmpOr(appURL, apiURL), "/")}, config.EnvCustom), nil
}

// checkBaseURL accepts https anywhere and plain http only on this computer:
// the URL receives credentials.
func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("%q is not an absolute http(s) URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("credentials, query and fragment are not allowed in the URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if u.Scheme == "http" && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("plain http is allowed only for localhost, because the URL receives credentials")
	}
	return nil
}

func addYesFlag(cmd *cobra.Command) {
	cmd.Flags().BoolP("yes", "y", false, "Skip the confirmation prompt (required without a terminal)")
}

// confirm asks before a change. Without a terminal it needs --yes.
func confirm(cmd *cobra.Command, question string) error {
	if yes, _ := cmd.Flags().GetBool("yes"); yes {
		return nil
	}
	if !output.Interactive() {
		return errs.New(errs.InvalidArgument, "confirmation_required", "confirmation required: %s Re-run with --yes", question)
	}
	answer, err := prompt(cmd.Context(), question+" [y/N]: ")
	if err != nil {
		return err
	}
	if a := strings.ToLower(answer); a != "y" && a != "yes" {
		return errs.New(errs.Interrupted, "cancelled", "cancelled, nothing was changed")
	}
	return nil
}
