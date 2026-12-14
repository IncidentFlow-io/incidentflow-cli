package cli

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "incidentflow",
	Short: "IncidentFlow CLI — incidents, investigations, knowledge and clusters",
	Long: `IncidentFlow CLI

Investigate incidents, manage clusters and automate reliability workflows.

With --output json, stdout carries exactly one JSON document and errors go to
stderr as {"error": {...}}. The exit code is non-zero on failure.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		started = true
		flags := cmd.Flags()
		logFormat, _ := flags.GetString("log-format")
		if err := output.SetLogFormat(logFormat); err != nil {
			return err
		}
		format, _ := flags.GetString("output")
		if err := output.SetFormat(format); err != nil {
			return err
		}
		output.SetCommand(cmd.CommandPath())
		// Deprecated alias kept for scripts written against `cluster install --json`.
		if f := flags.Lookup("json"); f != nil && f.Changed {
			output.SetJSON(true)
		}
		if supported := commandFormats(cmd); !slices.Contains(supported, output.Format()) {
			return errs.Usage("%s does not support --output %s — supported: %s",
				cmd.CommandPath(), format, strings.Join(supported, ", "))
		}
		noColor, _ := flags.GetBool("no-color")
		output.SetNoColor(noColor)
		nonInteractive, _ := flags.GetBool("non-interactive")
		output.SetNonInteractive(nonInteractive)
		debug, _ := flags.GetBool("debug")
		output.SetDebug(debug)

		profile, _ := flags.GetString("profile")
		if err := config.SelectProfile(profile); err != nil {
			return err
		}
		if timeout, _ := flags.GetDuration("timeout"); timeout < 0 {
			return errs.Usage("--timeout must be positive")
		} else if timeout > 0 {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			cancelTimeout = cancel
			cmd.SetContext(ctx)
		}
		return nil
	},
}

var (
	// started is set once the command line was accepted by cobra. Errors
	// before that point are usage errors.
	started bool
	// cancelTimeout releases the --timeout timer.
	cancelTimeout context.CancelFunc
)

const formatsAnnotation = "incidentflow/formats"

// commandFormats lists the output formats a command supports.
func commandFormats(cmd *cobra.Command) []string {
	if v := cmd.Annotations[formatsAnnotation]; v != "" {
		return strings.Split(v, ",")
	}
	return []string{output.FormatText, output.FormatJSON}
}

// annotate merges command metadata used by help, validation and `schema`.
func annotate(cmd *cobra.Command, key, value string) {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[key] = value
}

// Main runs the CLI and returns the process exit code.
func Main() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		// A second Ctrl+C kills the process at once. The first one lets the
		// command clean up (revoke a registration token, save a refreshed
		// session), but not forever.
		stop()
		time.Sleep(30 * time.Second)
		os.Exit(errs.ExitCode(context.Canceled))
	}()
	return errs.ExitCode(execute(ctx, os.Args[1:]))
}

// execute runs one command line and reports its error.
func execute(ctx context.Context, args []string) error {
	started = false
	presetFormat(args)
	rootCmd.SetArgs(args)
	cmd, err := rootCmd.ExecuteContextC(ctx)
	if cancelTimeout != nil {
		cancelTimeout()
		cancelTimeout = nil
	}
	if err == nil {
		return nil
	}
	if cmd.Annotations[scopesAnnotation] == browserLogin && errs.KindOf(err) == errs.Unauthenticated && usesAPIKey() {
		err = errs.New(errs.Unauthenticated, "browser_login_required",
			"%s does not accept API keys. Run:\n  incidentflow login\nand unset INCIDENTFLOW_TOKEN if it is set (%w)", cmd.CommandPath(), err)
	}
	if isUsageError(err) {
		err = errs.Wrap(errs.InvalidArgument, "invalid_argument", err)
	}
	// Report the cause the user knows about, not a wrapped transport error.
	if ctx.Err() != nil && errs.KindOf(err) != errs.Interrupted {
		err = errs.New(errs.Interrupted, "interrupted", "interrupted: %w", err)
	}
	output.Fatal(err)
	return err
}

// usesAPIKey reports whether the active credentials are an API key.
func usesAPIKey() bool {
	cfg, err := config.Load()
	return err == nil && strings.HasPrefix(cfg.Token, "if_")
}

func isUsageError(err error) bool {
	if errs.KindOf(err) != errs.General {
		return false
	}
	// cobra checks required flags after PersistentPreRun, with a plain error.
	return !started || strings.HasPrefix(err.Error(), "required flag(s)") ||
		strings.HasPrefix(err.Error(), "if any flags in the group")
}

// presetFormat applies --output and --log-format before cobra parses the
// command line, so that parse errors follow the JSON contract as well.
func presetFormat(args []string) {
	_ = output.SetFormat("")
	_ = output.SetLogFormat("")
	value := func(i int, long, short string) (string, bool) {
		a := args[i]
		switch {
		case a == "--"+long || short != "" && a == "-"+short:
			if i+1 < len(args) {
				return args[i+1], true
			}
		case strings.HasPrefix(a, "--"+long+"="):
			return a[len(long)+3:], true
		case short != "" && strings.HasPrefix(a, "-"+short) && !strings.HasPrefix(a, "--"):
			return strings.TrimPrefix(a[2:], "="), true
		}
		return "", false
	}
	for i, a := range args {
		if a == "--" {
			return
		}
		if v, ok := value(i, "output", "o"); ok {
			_ = output.SetFormat(v)
		}
		if v, ok := value(i, "log-format", ""); ok {
			_ = output.SetLogFormat(v)
		}
	}
}

// group is a command that only holds subcommands. cobra would print help and
// exit 0 for an unknown subcommand, which hides typos from scripts.
func group(use, short string, aliases ...string) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, Aliases: aliases,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return errs.Usage("unknown command %q for %q. Run:\n  %s --help", args[0], cmd.CommandPath(), cmd.CommandPath())
			}
			return cmd.Help()
		},
	}
}

// authClient returns a client for the active profile. It makes no request.
func authClient() (*config.Config, *api.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	if err := cfg.RequireAuth(); err != nil {
		return nil, nil, err
	}
	client, err := api.NewClientFromConfig(cfg)
	return cfg, client, err
}

// errSilent marks a failure whose report was already printed.
var errSilent = errors.New("")

const (
	groupAuth       = "auth"
	groupPlatform   = "platform"
	groupOperations = "operations"
	groupAutomation = "automation"
)

func init() {
	rootCmd.Version = resolveVersion()
	rootCmd.SetVersionTemplate("incidentflow {{.Version}}\n")
	api.UserAgent = "incidentflow-cli/" + strings.TrimPrefix(rootCmd.Version, "v")

	// Help lists commands and flags in the order they are added here.
	cobra.EnableCommandSorting = false
	rootCmd.Flags().SortFlags = false
	pf := rootCmd.PersistentFlags()
	pf.SortFlags = false
	rootCmd.Flags().BoolP("help", "h", false, "Show help")
	rootCmd.Flags().BoolP("version", "v", false, "Show version")
	pf.StringP("output", "o", output.FormatText, "Output format: text, json; lists also jsonl")
	pf.String("profile", "", "IncidentFlow profile for this command")
	pf.Duration("timeout", 0, "Limit for the whole command, e.g. 30s")
	pf.String("log-format", "", "Log format: text, json")
	pf.Bool("no-color", false, "Disable colors")
	pf.Bool("non-interactive", false, "Never prompt or open a browser")
	pf.Bool("debug", false, "Log HTTP requests to stderr")

	rootCmd.AddGroup(
		&cobra.Group{ID: groupAuth, Title: "Authentication:"},
		&cobra.Group{ID: groupPlatform, Title: "Platform:"},
		&cobra.Group{ID: groupOperations, Title: "Operations:"},
		&cobra.Group{ID: groupAutomation, Title: "Automation:"},
	)
	add := func(id string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = id
			rootCmd.AddCommand(c)
		}
	}
	add(groupAuth, loginCmd, logoutCmd, whoamiCmd, newProfileCmd())
	add(groupPlatform, statusCmd, newIntegrationCmd(), doctorCmd)
	add(groupOperations, newIncidentCmd(), newInvestigationCmd(), newKnowledgeCmd(), newLogsCmd(), clusterCmd)
	add(groupAutomation, apiCmd, schemaCmd, newSkillCmd(), versionCmd)

	// `completion` and `help <command>` work but are left out of the list.
	rootCmd.CompletionOptions.HiddenDefaultCmd = true
	rootCmd.SetCompletionCommandGroupID(groupAutomation)
	rootCmd.SetHelpCommandGroupID(groupAutomation)
	rootCmd.InitDefaultHelpCmd()
	for _, c := range rootCmd.Commands() {
		if c.Name() == "help" {
			c.Hidden = true
		}
	}
	// cobra's template always lists "help", even when the command is hidden.
	rootCmd.SetUsageTemplate(strings.ReplaceAll(rootCmd.UsageTemplate(),
		`(or .IsAvailableCommand (eq .Name "help"))`, `.IsAvailableCommand`))
}
