package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/install"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

var clusterCmd = group("cluster", "Manage Kubernetes clusters")

var clusterInstallCmd = &cobra.Command{
	Use:     "install",
	Aliases: []string{"connect"},
	Short:   "Install IncidentFlow Agent into a Kubernetes cluster",
	Long: `Install IncidentFlow Agent into a Kubernetes cluster.

The target is the kubeconfig context given with --kube-context, or the current
context if omitted. The plan shows the context and API server before anything
changes. Without a terminal (CI, AI agents, --output json) --yes is required.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		flags := cmd.Flags()
		name, _ := flags.GetString("name")
		displayName, _ := flags.GetString("display-name")
		namespace, _ := flags.GetString("namespace")
		platformURL, _ := flags.GetString("platform-url")
		gatewayURL, _ := flags.GetString("gateway-url")
		chartRef, _ := flags.GetString("chart")
		chartVersion, _ := flags.GetString("chart-version")
		releaseName, _ := flags.GetString("release")
		kubeContext := kubeContextFlag(cmd)
		yes, _ := flags.GetBool("yes")
		dryRun, _ := flags.GetBool("dry-run")
		forceDiff, _ := flags.GetBool("diff")
		noDiff, _ := flags.GetBool("no-diff")
		printCommand, _ := flags.GetBool("print-command")
		namespaces, _ := flags.GetStringSlice("namespaces")
		networkPolicy, _ := flags.GetBool("network-policy")
		gatewayCIDRs, _ := flags.GetStringSlice("gateway-cidr")
		kubeAPICIDRs, _ := flags.GetStringSlice("kubernetes-api-cidr")
		kubeAPIPorts, _ := flags.GetIntSlice("kubernetes-api-port")

		cfg, err := requireAuth()
		if err != nil {
			return err
		}

		if platformURL == "" {
			platformURL = config.AgentAPIURL(cfg.Env, cfg.APIURL)
		} else if err := checkPlatformURL(cfg, platformURL); err != nil {
			return err
		}
		if gatewayURL == "" {
			gatewayURL = config.GatewayURL(cfg.Env)
		}
		// Local gateways listen on a plain port the chart's policy does not allow.
		if cfg.Env == config.EnvLocal && !flags.Changed("network-policy") {
			networkPolicy = false
		}

		installer, err := newInstaller(cfg, kubeContext)
		if err != nil {
			return err
		}

		result, err := installer.InstallCluster(cmd.Context(), install.Options{
			ClusterName:        name,
			DisplayName:        displayName,
			Namespace:          namespace,
			PlatformURL:        platformURL,
			GatewayURL:         gatewayURL,
			ChartRef:           chartRef,
			ChartVersion:       chartVersion,
			ReleaseName:        releaseName,
			Yes:                yes,
			DryRun:             dryRun,
			ForceDiff:          forceDiff,
			NoDiff:             noDiff,
			PrintCommand:       printCommand,
			Namespaces:         namespaces,
			NetworkPolicy:      networkPolicy,
			GatewayCIDRs:       gatewayCIDRs,
			KubernetesAPICIDRs: kubeAPICIDRs,
			KubernetesAPIPorts: kubeAPIPorts,
			InstallerVersion:   "incidentflow-cli/" + rootCmd.Version,
			ConfigEnv:          cfg.Env,
			ConfigAppURL:       cfg.AppURL,
			ConfigAPIURL:       cfg.APIURL,
		})
		if err != nil {
			return err
		}

		if result != nil && output.IsJSON() {
			return output.JSON(result)
		}
		return nil
	},
}

var clusterStatusCmd = &cobra.Command{
	Use:   "status [cluster]",
	Short: "Show status of registered clusters",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name, _ := cmd.Flags().GetString("name")
		if len(args) == 1 {
			if name != "" {
				return errs.Usage("name the cluster once: as an argument or with --name")
			}
			name = args[0]
		}

		cfg, err := requireAuth()
		if err != nil {
			return err
		}

		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return err
		}

		if name != "" {
			status, err := client.GetAgentStatus(cmd.Context(), name)
			if err != nil {
				return err
			}
			if output.IsJSON() {
				return output.JSON(status)
			}
			printAgentStatus(status)
			return nil
		}

		clusters, err := client.ListClusters(cmd.Context())
		if err != nil {
			return err
		}

		if output.IsJSON() {
			return output.JSON(map[string]any{"items": clusters})
		}

		if len(clusters) == 0 {
			output.Info("No clusters registered.\n\nRun:\n  incidentflow cluster install --name <name>")
			return nil
		}

		for i := range clusters {
			if i > 0 {
				fmt.Fprintln(output.Out())
			}
			printAgentStatus(&clusters[i])
		}
		return nil
	},
}

// uninstallResult is the JSON result of `cluster uninstall` and `cluster deregister`.
type uninstallResult struct {
	ClusterName          string `json:"cluster_name"`
	KubeContext          string `json:"kube_context,omitempty"`
	HelmReleaseRemoved   bool   `json:"helm_release_removed"`
	HelmReleaseAbsent    bool   `json:"helm_release_absent,omitempty"`
	Deregistered         bool   `json:"deregistered"`
	GatewayDisconnected  bool   `json:"gateway_disconnected,omitempty"`
	DeregistrationFailed string `json:"deregistration_error,omitempty"`
}

var clusterUninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Remove the IncidentFlow Agent Helm release from a cluster",
	Long: `Remove the IncidentFlow Agent Helm release from a Kubernetes cluster.

This only changes the cluster selected by --kube-context (or the current context).
The cluster stays registered in IncidentFlow until you run
  incidentflow cluster deregister --name <name>
or pass --revoke-credentials here. If deregistration fails, the command exits
non-zero even though the Helm release was removed.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		name, _ := cmd.Flags().GetString("name")
		namespace, _ := cmd.Flags().GetString("namespace")
		releaseName, _ := cmd.Flags().GetString("release")
		kubeContext := kubeContextFlag(cmd)
		revoke, _ := cmd.Flags().GetBool("revoke-credentials")

		cfg, err := requireAuth()
		if err != nil {
			return err
		}

		// Check the credentials before touching the cluster, so a bad login
		// cannot leave the release removed but the cluster registered.
		var apiClient *api.Client
		if revoke {
			if apiClient, err = api.NewClientFromConfig(cfg); err != nil {
				return err
			}
		}

		// Resolve the context through the kube client so the message names
		// the context helm will actually use.
		kubeClient, err := kube.NewClient(kubeContext)
		if err != nil {
			return err
		}
		helmClient, err := helm.NewClient(kubeClient.ContextName())
		if err != nil {
			return err
		}

		output.Header(fmt.Sprintf("Uninstalling IncidentFlow Agent from %s (context %s)", name, kubeClient.ContextName()))

		res := uninstallResult{ClusterName: name, KubeContext: kubeClient.ContextName()}
		// A missing release means the agent is already gone from this cluster;
		// that must not stop --revoke-credentials from deregistering it.
		if _, statusErr := helmClient.Status(cmd.Context(), releaseName, namespace); statusErr != nil {
			res.HelmReleaseAbsent = true
			output.Info(fmt.Sprintf("No Helm release %q in namespace %s (context %s); nothing to remove from Kubernetes.",
				releaseName, namespace, res.KubeContext))
		} else {
			if err := helmClient.Uninstall(cmd.Context(), releaseName, namespace); err != nil {
				return err
			}
			res.HelmReleaseRemoved = true
			output.Done("helm_release_uninstalled", "Helm release removed",
				output.Fields{"release": releaseName, "namespace": namespace, "kube_context": res.KubeContext})
		}

		var deregErr error
		if revoke {
			deregErr = deregister(cmd.Context(), apiClient, name, &res)
		} else {
			output.Info(fmt.Sprintf("\nCluster %s is still registered in IncidentFlow. To remove it:\n  incidentflow cluster deregister --name %s", name, name))
		}

		if output.IsJSON() {
			if err := output.JSON(res); err != nil {
				return err
			}
		}
		if deregErr != nil {
			return fmt.Errorf("the cluster is still registered in IncidentFlow: %w", deregErr)
		}
		return nil
	},
}

var clusterDeregisterCmd = &cobra.Command{
	Use:   "deregister",
	Short: "Remove a cluster from IncidentFlow and revoke its agent credentials",
	Long: `Remove a cluster from IncidentFlow and revoke its agent credentials.

This does not touch Kubernetes: an agent still running in the cluster loses
access and stops reporting. Remove it with
  incidentflow cluster uninstall --name <name> --kube-context <context>`,
	RunE: func(cmd *cobra.Command, args []string) error {
		name, _ := cmd.Flags().GetString("name")
		yes, _ := cmd.Flags().GetBool("yes")

		cfg, err := requireAuth()
		if err != nil {
			return err
		}

		if !yes {
			if !output.Interactive() {
				return errs.Usage("confirmation required to deregister %q: re-run with --yes", name)
			}
			answer, err := prompt(cmd.Context(), fmt.Sprintf("Deregister cluster %q and revoke its agent credentials? [y/N]: ", name))
			if err != nil {
				return err
			}
			if answer != "y" && answer != "yes" {
				output.Info("Cancelled. Nothing was changed.")
				return nil
			}
		}

		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return err
		}
		res := uninstallResult{ClusterName: name}
		if err := deregister(cmd.Context(), client, name, &res); err != nil {
			return err
		}
		if output.IsJSON() {
			return output.JSON(res)
		}
		return nil
	},
}

func deregister(ctx context.Context, client *api.Client, name string, res *uninstallResult) error {
	resp, err := client.DeregisterCluster(ctx, name)
	if err != nil {
		res.DeregistrationFailed = err.Error()
		output.Error(fmt.Sprintf("Could not deregister cluster: %s", err))
		return err
	}
	res.Deregistered = resp.Removed
	res.GatewayDisconnected = resp.GatewayDisconnected
	output.Done("cluster_deregistered", fmt.Sprintf("Cluster %s deregistered", name),
		output.Fields{"cluster_name": name, "cluster_id": resp.ClusterID, "gateway_disconnected": resp.GatewayDisconnected})
	return nil
}

var clusterDiagnoseCmd = &cobra.Command{
	Use:   "diagnose",
	Short: "Run diagnostics on a cluster agent",
	Long: `Run diagnostics on a cluster agent.

Combines checks from the local kubeconfig context (Helm release, deployment,
pods, warning events) with what the IncidentFlow platform reports. Each check
names its source, and the report flags a likely wrong --kube-context.
Exits non-zero when the agent is not healthy.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		name, _ := cmd.Flags().GetString("name")
		namespace, _ := cmd.Flags().GetString("namespace")
		releaseName, _ := cmd.Flags().GetString("release")
		kubeContext := kubeContextFlag(cmd)

		cfg, err := requireAuth()
		if err != nil {
			return err
		}

		installer, err := newInstaller(cfg, kubeContext)
		if err != nil {
			return err
		}

		report, err := installer.Diagnose(cmd.Context(), install.DiagnosticsOptions{
			ClusterName: name,
			Namespace:   namespace,
			ReleaseName: releaseName,
		})
		if err != nil {
			return err
		}

		if output.IsJSON() {
			if err := output.JSON(report); err != nil {
				return err
			}
		} else {
			report.Print()
		}
		if !report.Healthy {
			return errUnhealthy
		}
		return nil
	},
}

// errUnhealthy sets a non-zero exit code; the report itself is already printed.
var errUnhealthy = errs.New(errs.Unhealthy, "agent_unhealthy", "cluster agent is not healthy")

func init() {
	clusterCmd.AddCommand(clusterInstallCmd)
	clusterCmd.AddCommand(clusterStatusCmd)
	clusterCmd.AddCommand(clusterUninstallCmd)
	clusterCmd.AddCommand(clusterDeregisterCmd)
	clusterCmd.AddCommand(clusterDiagnoseCmd)

	clusterInstallCmd.Flags().String("name", "", "Cluster name (required)")
	clusterInstallCmd.Flags().String("display-name", "", "Human-readable display name")
	addKubeContextFlag(clusterInstallCmd)
	clusterInstallCmd.Flags().String("namespace", config.DefaultNamespace, "Kubernetes namespace")
	clusterInstallCmd.Flags().String("release", config.DefaultRelease, "Helm release name")
	clusterInstallCmd.Flags().String("platform-url", "", "Platform API URL as seen from inside the cluster (default: the logged-in environment's; host.docker.internal for --env local)")
	clusterInstallCmd.Flags().String("gateway-url", "", "Agent gateway WebSocket URL as seen from inside the cluster (default: the logged-in environment's gateway)")
	clusterInstallCmd.Flags().String("chart", config.DefaultChartRef, "Helm chart reference")
	clusterInstallCmd.Flags().String("chart-version", "", "Helm chart version (default: latest)")
	clusterInstallCmd.Flags().BoolP("yes", "y", false, "Skip the confirmation prompt (required without a terminal)")
	clusterInstallCmd.Flags().Bool("dry-run", false, "Show plan and exit without making any changes")
	clusterInstallCmd.Flags().Bool("diff", false, "Force helm diff (error if helm-diff plugin is missing)")
	clusterInstallCmd.Flags().Bool("no-diff", false, "Skip helm diff even if plugin is installed")
	clusterInstallCmd.Flags().Bool("print-command", false, "Print the equivalent helm command (contains no secrets)")
	clusterInstallCmd.Flags().StringSlice("namespaces", nil, "Namespaces the agent may read, comma-separated (required), e.g. default,payments")
	clusterInstallCmd.Flags().Bool("network-policy", true, "Restrict agent egress to the gateway and Kubernetes API (off by default for --env local)")
	clusterInstallCmd.Flags().StringSlice("gateway-cidr", nil, "Gateway egress CIDRs for the NetworkPolicy (default: resolved from the gateway host)")
	clusterInstallCmd.Flags().StringSlice("kubernetes-api-cidr", nil, "Kubernetes API CIDRs for the NetworkPolicy (default: read from default/kubernetes)")
	clusterInstallCmd.Flags().IntSlice("kubernetes-api-port", nil, "Kubernetes API ports for the NetworkPolicy (default: read from default/kubernetes, e.g. 443,6443)")
	clusterInstallCmd.Flags().Bool("json", false, "Deprecated: use --output json")
	_ = clusterInstallCmd.Flags().MarkDeprecated("json", "use --output json")
	_ = clusterInstallCmd.MarkFlagRequired("name")

	clusterStatusCmd.Flags().String("name", "", "Cluster name (optional, lists all if omitted)")

	clusterUninstallCmd.Flags().String("name", "", "Cluster name (required)")
	addKubeContextFlag(clusterUninstallCmd)
	clusterUninstallCmd.Flags().String("namespace", config.DefaultNamespace, "Kubernetes namespace")
	clusterUninstallCmd.Flags().String("release", config.DefaultRelease, "Helm release name")
	clusterUninstallCmd.Flags().Bool("revoke-credentials", false, "Also deregister the cluster from IncidentFlow")
	_ = clusterUninstallCmd.MarkFlagRequired("name")

	clusterDeregisterCmd.Flags().String("name", "", "Cluster name (required)")
	clusterDeregisterCmd.Flags().BoolP("yes", "y", false, "Skip the confirmation prompt (required without a terminal)")
	_ = clusterDeregisterCmd.MarkFlagRequired("name")

	clusterDiagnoseCmd.Flags().String("name", "", "Cluster name (required)")
	addKubeContextFlag(clusterDiagnoseCmd)
	clusterDiagnoseCmd.Flags().String("namespace", config.DefaultNamespace, "Kubernetes namespace")
	clusterDiagnoseCmd.Flags().String("release", config.DefaultRelease, "Helm release name")
	_ = clusterDiagnoseCmd.MarkFlagRequired("name")
}

// addKubeContextFlag adds --kube-context and its old spelling --context, which
// keeps its meaning: a kubeconfig context, never an IncidentFlow profile.
func addKubeContextFlag(cmd *cobra.Command) {
	cmd.Flags().String("kube-context", "", "Kubeconfig context to use (default: current context)")
	cmd.Flags().String("context", "", "Deprecated: use --kube-context")
	_ = cmd.Flags().MarkHidden("context")
	cmd.MarkFlagsMutuallyExclusive("context", "kube-context")
}

func kubeContextFlag(cmd *cobra.Command) string {
	if cmd.Flags().Changed("context") {
		output.Warn("--context is deprecated here, use --kube-context")
		v, _ := cmd.Flags().GetString("context")
		return v
	}
	v, _ := cmd.Flags().GetString("kube-context")
	return v
}

// confirmInput, when set, answers the install confirmation prompt (tests).
var confirmInput io.Reader

// checkPlatformURL refuses a --platform-url on another host than the API the
// user is logged in to: the registration token is issued by that API and the
// agent would present it to whatever --platform-url names. Only the local
// environment may differ (a kind cluster reaches the host through another
// name, e.g. host.docker.internal).
func checkPlatformURL(cfg *config.Config, platformURL string) error {
	if config.SameOrigin(platformURL, cfg.APIURL) {
		return nil
	}
	if cfg.Env == config.EnvLocal {
		output.Warn(fmt.Sprintf("--platform-url %s differs from the logged-in API %s", platformURL, cfg.APIURL))
		return nil
	}
	return fmt.Errorf("--platform-url %s is not the API you are logged in to (%s, environment %s).\n"+
		"The registration token is issued by that API. Log in to the target environment instead:\n"+
		"  incidentflow login --env <env>", platformURL, cfg.APIURL, cfg.Env)
}

func newInstaller(cfg *config.Config, kubeContext string) (*install.Installer, error) {
	apiClient, err := api.NewClientFromConfig(cfg)
	if err != nil {
		return nil, err
	}
	kubeClient, err := kube.NewClient(kubeContext)
	if err != nil {
		return nil, err
	}
	// Pin helm to the context the kube client resolved, even when the user
	// did not pass --kube-context, so a concurrent `kubectl config use-context`
	// cannot split the two.
	helmClient, err := helm.NewClient(kubeClient.ContextName())
	if err != nil {
		return nil, err
	}
	return &install.Installer{
		API:   apiClient,
		Kube:  kubeClient,
		Helm:  helmClient,
		Stdin: confirmInput,
	}, nil
}

func requireAuth() (*config.Config, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if err := cfg.RequireAuth(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func printAgentStatus(a *api.AgentStatus) {
	w := output.Out()
	fmt.Fprintf(w, "Cluster:        %s\n", a.ClusterName)
	if a.DisplayName != "" && a.DisplayName != a.ClusterName {
		fmt.Fprintf(w, "Display name:   %s\n", a.DisplayName)
	}
	fmt.Fprintf(w, "Cluster ID:     %s\n", a.ClusterID)
	agentStatus := a.Status
	if agentStatus == "" {
		agentStatus = "no agent"
	}
	fmt.Fprintf(w, "Agent status:   %s\n", agentStatus)
	if !a.LastHeartbeat.IsZero() {
		fmt.Fprintf(w, "Last heartbeat: %s\n", output.FormatDuration(a.LastHeartbeat))
	}
	if a.AgentVersion != "" {
		fmt.Fprintf(w, "Agent version:  %s\n", a.AgentVersion)
	}
	if a.Environment != "" {
		fmt.Fprintf(w, "Environment:    %s\n", a.Environment)
	}
}
