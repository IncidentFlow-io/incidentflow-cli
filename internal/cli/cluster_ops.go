package cli

import (
	"context"
	"errors"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/install"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var clusterListCmd = &cobra.Command{
	Use: "list", Short: "List registered clusters", Args: exactArgs(),
	RunE: func(cmd *cobra.Command, _ []string) error {
		_, client, err := authClient()
		if err != nil {
			return err
		}
		clusters, err := client.ListClusters(cmd.Context())
		if err != nil {
			return err
		}
		if output.Format() == output.FormatJSONL {
			for _, c := range clusters {
				b, err := marshal(c)
				if err != nil {
					return err
				}
				if err := output.Document(b, true); err != nil {
					return err
				}
			}
			return nil
		}
		if output.IsJSON() {
			return output.JSON(map[string]any{"items": clusters})
		}
		if len(clusters) == 0 {
			output.Info("No clusters registered.\n\nRun:\n  incidentflow cluster install --name <name>")
			return nil
		}
		rows := [][]string{}
		for _, c := range clusters {
			heartbeat := ""
			if !c.LastHeartbeat.IsZero() {
				heartbeat = output.FormatDuration(c.LastHeartbeat)
			}
			rows = append(rows, []string{c.ClusterName, cmpOr(c.Status, "no agent"), heartbeat, c.AgentVersion, c.Environment, c.ClusterID})
		}
		return output.Table([]string{"NAME", "AGENT", "HEARTBEAT", "VERSION", "ENV", "ID"}, rows)
	},
}

var clusterGetCmd = &cobra.Command{
	Use: "get <cluster>", Short: "Show one registered cluster", Args: exactArgs("cluster"),
	RunE: func(cmd *cobra.Command, args []string) error {
		_, client, err := authClient()
		if err != nil {
			return err
		}
		st, err := client.GetAgentStatus(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		if output.IsJSON() {
			return output.JSON(st)
		}
		printAgentStatus(st)
		return nil
	},
}

var clusterWaitCmd = &cobra.Command{
	Use: "wait <cluster>", Short: "Wait until the agent of a cluster is connected", Args: exactArgs("cluster"),
	Long: `Wait until the agent of a cluster is connected. Reads only the platform, so it
needs no kubeconfig. Exits 9 when --timeout (default 5m) passes first.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := newPoller(cmd)
		if err != nil {
			return err
		}
		_, client, err := authClient()
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
		}
		timedOut := func(err error) error {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errs.New(errs.Timeout, "wait_timeout", "cluster %q is not online", args[0])
			}
			return err
		}
		for {
			st, err := client.GetAgentStatus(ctx, args[0])
			// A cluster that is being installed may not be registered yet.
			if err != nil && !errors.Is(err, api.ErrClusterNotFound) && !keepPolling(ctx, err) {
				return timedOut(err)
			}
			if err == nil && (st.Connected || st.Status == "online") {
				if output.IsJSON() {
					return output.JSON(st)
				}
				printAgentStatus(st)
				return nil
			}
			if err := p.wait(ctx, err); err != nil {
				return timedOut(err)
			}
		}
	},
}

var clusterUpgradeCmd = &cobra.Command{
	Use: "upgrade <cluster>", Short: "Upgrade the agent of a cluster to another chart version", Args: exactArgs("cluster"),
	Long: `Upgrade the agent of a cluster to another chart version.

Works on the Helm release in the kubeconfig context given with --kube-context,
or in the current context, and keeps its values and credentials. Check that the
context is the cluster you name: the plan shows it before anything changes.
If the upgrade fails, the error says how to go back.`,
	Example: `  incidentflow cluster upgrade prod-eks --kube-context prod --dry-run
  incidentflow cluster upgrade prod-eks --kube-context prod --chart-version 0.4.2`,
	RunE: func(cmd *cobra.Command, args []string) error {
		f := cmd.Flags()
		cfg, err := requireAuth()
		if err != nil {
			return err
		}
		dryRun, _ := f.GetBool("dry-run")
		if yes, _ := f.GetBool("yes"); !yes && !dryRun && !output.Interactive() {
			return errs.New(errs.InvalidArgument, "confirmation_required", "confirmation required: review with --dry-run, then re-run with --yes")
		}
		installer, err := newInstaller(cfg, kubeContextFlag(cmd))
		if err != nil {
			return err
		}
		opts := install.UpgradeOptions{ClusterName: args[0], DryRun: dryRun, Confirm: func(q string) error { return confirm(cmd, q) }}
		opts.Namespace, _ = f.GetString("namespace")
		opts.ReleaseName, _ = f.GetString("release")
		opts.ChartRef, _ = f.GetString("chart")
		opts.ChartVersion, _ = f.GetString("chart-version")
		res, err := installer.UpgradeAgent(cmd.Context(), opts)
		if err != nil {
			return err
		}
		if output.IsJSON() {
			return output.JSON(res)
		}
		return nil
	},
}

func init() {
	clusterCmd.AddCommand(clusterListCmd, clusterGetCmd, clusterUpgradeCmd, clusterWaitCmd)
	annotate(clusterListCmd, formatsAnnotation, "text,json,jsonl")
	addIntervalFlag(clusterWaitCmd)

	f := clusterUpgradeCmd.Flags()
	addKubeContextFlag(clusterUpgradeCmd)
	f.String("namespace", config.DefaultNamespace, "Kubernetes namespace")
	f.String("release", config.DefaultRelease, "Helm release name")
	f.String("chart", config.DefaultChartRef, "Helm chart reference")
	f.String("chart-version", "", "Helm chart version (default: latest)")
	f.Bool("dry-run", false, "Check everything and exit without changing anything")
	addYesFlag(clusterUpgradeCmd)

	const agentFields = "cluster_id,cluster_name,display_name,cluster_status,agent_status,connected,last_heartbeat,agent_version,environment"
	for _, c := range []*cobra.Command{clusterListCmd, clusterGetCmd, clusterWaitCmd, clusterStatusCmd} {
		annotate(c, effectAnnotation, effectRead)
		annotate(c, scopesAnnotation, browserLogin)
		annotate(c, outputAnnotation, agentFields)
	}
	annotate(clusterDiagnoseCmd, effectAnnotation, effectRead)
	annotate(clusterDiagnoseCmd, scopesAnnotation, browserLogin)
	annotate(clusterDiagnoseCmd, outputAnnotation, "cluster_name,kube_context,server,namespace,release,helm_release,deployment,pods,warning_events,platform,managed_by,stale_heartbeat,context_mismatch,findings,healthy")
	for c, what := range map[*cobra.Command]string{
		clusterInstallCmd:    "registers the cluster and installs a Helm release in the selected Kubernetes context",
		clusterUpgradeCmd:    "upgrades a Helm release in the selected Kubernetes context",
		clusterUninstallCmd:  "removes a Helm release from the selected Kubernetes context; with --revoke-credentials also deregisters the cluster",
		clusterDeregisterCmd: "removes the cluster from IncidentFlow and revokes its agent credentials",
	} {
		annotate(c, effectAnnotation, effectWrite)
		annotate(c, sideEffects, what)
		annotate(c, scopesAnnotation, browserLogin)
	}
}

// browserLogin marks commands that API keys cannot use at all.
const browserLogin = "browser login"
