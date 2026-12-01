package cli

import (
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// Version is set at build time with
// -ldflags "-X github.com/incidentflow/incidentflow-cli/internal/cli.Version=v1.2.3".
var Version = "dev"

var rootCmd = &cobra.Command{
	Use:   "incidentflow",
	Short: "IncidentFlow CLI — manage clusters and agents",
	Long: `incidentflow is the official CLI for IncidentFlow.

Install and manage IncidentFlow Agents in Kubernetes clusters,
monitor cluster status, and interact with the IncidentFlow platform.

Output contract:
  --output json      stdout carries exactly one JSON document; errors go to
                     stderr as {"error": {...}}; the exit code is non-zero.
  --log-format json  progress and errors on stderr become JSON Lines in the
                     IncidentFlow platform log format (timestamp, level, event,
                     logger, service). Also enabled by INCIDENTFLOW_LOG_FORMAT=json.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		format, _ := cmd.Flags().GetString("output")
		if err := output.SetFormat(format); err != nil {
			return err
		}
		logFormat, _ := cmd.Flags().GetString("log-format")
		if err := output.SetLogFormat(logFormat); err != nil {
			return err
		}
		output.SetCommand(cmd.CommandPath())
		// Deprecated alias kept for scripts written against `cluster install --json`.
		if f := cmd.Flags().Lookup("json"); f != nil && f.Changed {
			output.SetJSON(true)
		}
		return nil
	},
}

func Execute() error {
	if err := rootCmd.Execute(); err != nil {
		output.Fatal(err)
		return err
	}
	return nil
}

func init() {
	rootCmd.Version = resolveVersion()
	rootCmd.SetVersionTemplate("incidentflow {{.Version}}\n")
	rootCmd.PersistentFlags().StringP("output", "o", output.FormatText, "Output format: text or json")
	rootCmd.PersistentFlags().String("log-format", "", "Log format on stderr: text or json (default: $INCIDENTFLOW_LOG_FORMAT or text)")

	rootCmd.AddCommand(loginCmd)
	rootCmd.AddCommand(logoutCmd)
	rootCmd.AddCommand(whoamiCmd)
	rootCmd.AddCommand(clusterCmd)
	rootCmd.AddCommand(versionCmd)
}
