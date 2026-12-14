package install

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"k8s.io/apimachinery/pkg/util/validation"
)

// APIClient is the subset of api.Client used by the installer.
type APIClient interface {
	CreateRegistrationToken(ctx context.Context, req api.CreateTokenRequest) (*api.CreateTokenResponse, error)
	RevokeRegistrationToken(ctx context.Context, tokenID string) error
	RegisterAgent(ctx context.Context, registrationToken, clusterName, agentVersion string) (*api.RegisteredAgent, error)
	DeregisterCluster(ctx context.Context, clusterName string) (*api.RemoveClusterResponse, error)
	GetAgentStatus(ctx context.Context, clusterName string) (*api.AgentStatus, error)
}

// KubeClient is the subset of kube.Client used by the installer.
type KubeClient interface {
	ContextName() string
	Server() string
	Ping(ctx context.Context) error
	CheckPermissions(ctx context.Context, perms []kube.Permission) error
	InspectAgentInstall(ctx context.Context, namespace, deployment, credentialsSecret string) (kube.ExistingInstall, error)
	KubernetesAPI(ctx context.Context) (kube.KubernetesAPI, error)
	WriteAgentCredentials(ctx context.Context, namespace, name, agentID, token string) error
	RestartDeployment(ctx context.Context, namespace, name string) error
	WaitForDeployment(ctx context.Context, namespace, name string, timeout time.Duration) error
	GetDeploymentStatus(ctx context.Context, namespace, name string) (string, bool, error)
	GetPodStatus(ctx context.Context, namespace, labelSelector string) ([]kube.PodInfo, error)
	GetEvents(ctx context.Context, namespace string) ([]kube.EventInfo, error)
}

// HelmClientIface is the subset of helm.Client used by the installer.
type HelmClientIface interface {
	Version() (string, error)
	ShowChart(ctx context.Context, chartRef, version string) error
	HasDiffPlugin() bool
	Diff(ctx context.Context, opts helm.InstallOptions) (string, error)
	Upgrade(ctx context.Context, opts helm.InstallOptions) error
	Uninstall(ctx context.Context, releaseName, namespace string) error
	Status(ctx context.Context, releaseName, namespace string) (*helm.ReleaseStatus, error)
}

type Installer struct {
	API   APIClient
	Kube  KubeClient
	Helm  HelmClientIface
	Stdin io.Reader // answers the confirmation prompt; nil means os.Stdin on a terminal

	// HostCIDRs resolves the gateway host for the NetworkPolicy. nil means
	// kube.HostCIDRs (DNS); tests replace it.
	HostCIDRs func(ctx context.Context, host string) ([]string, error)
}

// InstallCluster is the single source of truth for agent installation.
// Used by both the CLI and the MCP tool.
//
// The agent chart gives the agent read-only access to its credentials Secret,
// so the installer registers the agent itself: it exchanges a one-time
// registration token for agent_id/agent_token and writes them into that
// Secret. The token never reaches Kubernetes, Helm values or release history.
//
// Phases:
//
//	A — Preflight checks (always run, read-only)
//	B — Installation plan + optional helm diff (always run, read-only)
//	C — Confirmation prompt (skipped when opts.Yes or opts.DryRun)
//	D — Mutations: register, helm upgrade, write credentials, rollout, wait
func (i *Installer) InstallCluster(ctx context.Context, opts Options) (*Result, error) {
	opts.applyDefaults()

	if opts.ClusterName == "" {
		return nil, fmt.Errorf("--name is required")
	}
	if isSystemNamespace(opts.Namespace) {
		return nil, fmt.Errorf("--namespace cannot install the agent in system namespace %q", opts.Namespace)
	}
	if opts.GatewayURL == "" {
		return nil, fmt.Errorf("no agent gateway URL for environment %q: pass --gateway-url wss://<host>/agent-gateway/agents/ws, "+
			"or log in to an environment with a gateway (incidentflow login --env dev)", opts.ConfigEnv)
	}
	// The agent refuses plaintext WebSockets because it sends its token over
	// them; fail here instead of leaving a crash-looping pod behind.
	if gw, err := url.Parse(opts.GatewayURL); err != nil || gw.Scheme != "wss" || gw.Host == "" {
		return nil, fmt.Errorf("gateway URL %q must be an absolute wss:// URL: the agent refuses plaintext WebSockets", opts.GatewayURL)
	}
	namespaces, err := normalizeNamespaces(opts.Namespaces)
	if err != nil {
		return nil, err
	}
	opts.Namespaces = namespaces

	output.Header("Installing IncidentFlow Agent")

	// ── Phase A: Preflight ──────────────────────────────────────────────────

	// The context comes from the kube client itself, so the plan always names
	// the cluster that helm and client-go will actually change.
	kubeCtx := i.Kube.ContextName()
	output.Done("kube_context_selected", fmt.Sprintf("Kubernetes context: %s", kubeCtx),
		output.Fields{"kube_context": kubeCtx, "server": i.Kube.Server()})

	if err := i.Kube.Ping(ctx); err != nil {
		return nil, err
	}
	output.Done("kube_api_reachable", "Kubernetes API reachable", output.Fields{"kube_context": kubeCtx})

	helmVer, err := i.Helm.Version()
	if err != nil {
		return nil, err
	}
	output.Done("helm_detected", fmt.Sprintf("Helm detected: %s", helmVer), output.Fields{"helm_version": helmVer})

	if err := i.Kube.CheckPermissions(ctx, kube.RequiredPermissions(opts.Namespace, opts.Namespaces)); err != nil {
		return nil, err
	}
	output.Done("kube_permissions_verified", "Permissions verified", nil)

	if err := i.Helm.ShowChart(ctx, opts.ChartRef, opts.ChartVersion); err != nil {
		return nil, err
	}
	output.Done("helm_chart_found", "Helm chart found", output.Fields{"chart": opts.ChartRef, "chart_version": opts.ChartVersion})

	existing, err := i.Kube.InspectAgentInstall(ctx, opts.Namespace, opts.ReleaseName, CredentialsSecretName)
	if err != nil {
		return nil, fmt.Errorf("inspecting namespace %s: %w", opts.Namespace, err)
	}

	np, err := i.networkPolicy(ctx, opts)
	if err != nil {
		return nil, err
	}

	// ── Phase B: Plan ───────────────────────────────────────────────────────

	version := opts.ChartVersion
	if version == "" {
		version = "latest"
	}

	plan := &Plan{
		Environment: EnvironmentInfo{
			Env:    opts.ConfigEnv,
			AppURL: opts.ConfigAppURL,
			APIURL: opts.ConfigAPIURL,
		},
		Kubernetes: KubernetesInfo{
			Context:   kubeCtx,
			Server:    i.Kube.Server(),
			Namespace: opts.Namespace,
			Release:   opts.ReleaseName,
		},
		Agent: AgentInfo{
			ClusterName:   opts.ClusterName,
			ChartRef:      opts.ChartRef,
			Version:       version,
			PlatformURL:   opts.PlatformURL,
			GatewayURL:    opts.GatewayURL,
			Namespaces:    opts.Namespaces,
			NetworkPolicy: np,
		},
		Existing:  existing,
		Resources: planResources(opts, existing, np.Enabled),
	}
	keepCredentials := existing.HasCredentials && !existing.ManagedByOtherTool(opts.ReleaseName)
	switch {
	case existing.ManagedByOtherTool(opts.ReleaseName):
		owner := "Helm release " + existing.HelmRelease
		if existing.ArgoCDInstance != "" {
			owner = "Argo CD application " + existing.ArgoCDInstance
		} else if existing.HelmRelease == "" {
			owner = "a tool other than Helm"
		}
		plan.Blockers = append(plan.Blockers, fmt.Sprintf(
			"Deployment %s/%s already exists and is managed by %s. Installing here would fight that owner: "+
				"remove it first, or install into another namespace with --namespace.",
			opts.Namespace, opts.ReleaseName, owner))
	case keepCredentials:
		plan.Notes = append(plan.Notes,
			"Existing agent credentials are kept: no registration token is issued and the cluster is not re-registered.")
	default:
		plan.Notes = append(plan.Notes,
			"A one-time registration token is issued and exchanged for agent credentials by this CLI. "+
				"The token never reaches Kubernetes or Helm; agent_id and agent_token are written to Secret "+
				opts.Namespace+"/"+CredentialsSecretName+".")
	}

	if output.Text() {
		plan.Print()
	}
	output.Event(output.LevelInfo, "install_plan_ready", output.Fields{
		"cluster_name": opts.ClusterName, "kube_context": kubeCtx, "server": plan.Kubernetes.Server,
		"namespace": opts.Namespace, "release": opts.ReleaseName, "chart": opts.ChartRef,
		"chart_version": version, "platform_url": opts.PlatformURL, "gateway_url": opts.GatewayURL,
		"environment": opts.ConfigEnv, "dry_run": opts.DryRun, "allowed_namespaces": opts.Namespaces,
		"network_policy": np.Enabled,
	})

	if opts.ForceDiff && !i.Helm.HasDiffPlugin() {
		return nil, fmt.Errorf(
			"helm-diff plugin is not installed.\n\n" +
				"Install it with:\n  helm plugin install https://github.com/databus23/helm-diff",
		)
	}

	helmOpts := helm.InstallOptions{
		ReleaseName: opts.ReleaseName,
		ChartRef:    opts.ChartRef,
		Version:     opts.ChartVersion,
		Namespace:   opts.Namespace,
		Wait:        false, // we handle waiting ourselves below
		Values:      chartValues(opts, np),
	}

	plan.HelmDiffAvailable = i.Helm.HasDiffPlugin()
	if !opts.NoDiff {
		if plan.HelmDiffAvailable {
			// The values carry no secrets, so the diff can use them as they are.
			if diffOut, err := i.Helm.Diff(ctx, helmOpts); err == nil {
				plan.HelmDiff = diffOut
			} else {
				output.Warn(fmt.Sprintf("helm diff failed: %s", err))
			}
		}
		if output.Text() {
			plan.PrintDiff()
		}
	}

	if opts.PrintCommand && output.Text() {
		printHelmCommand(opts, kubeCtx, np)
	}

	if opts.DryRun {
		if len(plan.Blockers) > 0 {
			output.Warn("Dry run complete, but installation would be refused: see the plan above.")
		} else {
			output.Done("install_dry_run_completed", "Dry run complete. No resources were created or modified.", nil)
		}
		if output.IsJSON() {
			return nil, output.JSON(plan)
		}
		return nil, nil
	}
	if len(plan.Blockers) > 0 {
		return nil, fmt.Errorf("installation refused:\n  %s", strings.Join(plan.Blockers, "\n  "))
	}

	// ── Phase C: Confirmation ───────────────────────────────────────────────

	if !opts.Yes {
		r := i.Stdin
		if r == nil {
			if !output.Interactive() {
				return nil, fmt.Errorf(
					"confirmation required to install into context %q.\n\n"+
						"Review the plan with --dry-run, then re-run with --yes.", kubeCtx)
			}
			r = os.Stdin
		}
		confirmed, err := promptConfirm(r, fmt.Sprintf("Install into context %q? [y/N]: ", kubeCtx))
		if err != nil {
			return nil, err
		}
		if !confirmed {
			output.Done("install_cancelled",
				"\nInstallation cancelled.\nNo registration token was created.\nNo Kubernetes resources were changed.", nil)
			return nil, nil
		}
		fmt.Fprintln(output.Err())
	}

	// ── Phase D: Mutations ──────────────────────────────────────────────────

	var (
		registered *api.RegisteredAgent
		tokenID    string
		// cleanup outlives a cancelled command: Ctrl+C must not leave a
		// usable registration token or agent credentials behind.
		cleanup = context.WithoutCancel(ctx)
		// rollback undoes a registration this run created, so a failed
		// install never leaves live agent credentials behind.
		rollback = func(string) {}
	)
	if !keepCredentials {
		_, statusErr := i.API.GetAgentStatus(ctx, opts.ClusterName)
		clusterExisted := statusErr == nil

		environment := ""
		switch opts.ConfigEnv {
		case config.EnvDev, config.EnvLocal:
			environment = "development"
		case config.EnvProd:
			environment = "production"
		}
		tokenResp, err := i.API.CreateRegistrationToken(ctx, api.CreateTokenRequest{
			ClusterName: opts.ClusterName,
			Name:        opts.DisplayName,
			DisplayName: opts.DisplayName,
			Environment: environment,
			Namespaces:  opts.Namespaces,
		})
		if err != nil {
			return nil, err
		}
		tokenID = tokenResp.TokenItem.ID
		output.RegisterSecret(tokenResp.RegistrationToken)
		output.Done("registration_token_created", "Registration token created",
			output.Fields{"token_id": tokenID, "cluster_name": opts.ClusterName})

		registered, err = i.API.RegisterAgent(ctx, tokenResp.RegistrationToken, opts.ClusterName, opts.InstallerVersion)
		if err != nil {
			i.revokeToken(cleanup, tokenID)
			return nil, err
		}
		output.RegisterSecret(registered.AgentToken)
		output.Done("agent_registered", "Agent registered",
			output.Fields{"cluster_name": opts.ClusterName, "cluster_id": registered.ClusterID, "agent_id": registered.AgentID})

		rollback = func(reason string) {
			if clusterExisted {
				output.Warn(fmt.Sprintf("Install failed (%s). Cluster %q was registered before this run and is left registered; "+
					"its new agent credentials stay valid until you run:\n  incidentflow cluster deregister --name %s",
					reason, opts.ClusterName, opts.ClusterName))
				return
			}
			if _, derr := i.API.DeregisterCluster(cleanup, opts.ClusterName); derr != nil {
				output.Warn(fmt.Sprintf("Could not roll back the registration of %q: %s\nRun:\n  incidentflow cluster deregister --name %s",
					opts.ClusterName, derr, opts.ClusterName))
				return
			}
			output.Done("registration_rolled_back", "Registration rolled back: agent credentials revoked",
				output.Fields{"cluster_name": opts.ClusterName})
		}
	}

	if err := i.Helm.Upgrade(ctx, helmOpts); err != nil {
		rollback("helm upgrade failed")
		return nil, err
	}
	output.Done("helm_release_installed", "Helm release installed",
		output.Fields{"release": opts.ReleaseName, "namespace": opts.Namespace, "kube_context": kubeCtx})

	if registered != nil {
		if err := i.Kube.WriteAgentCredentials(ctx, opts.Namespace, CredentialsSecretName, registered.AgentID, registered.AgentToken); err != nil {
			rollback("writing credentials failed")
			return nil, err
		}
		output.Done("agent_credentials_written", "Agent credentials stored in Secret "+opts.Namespace+"/"+CredentialsSecretName,
			output.Fields{"namespace": opts.Namespace, "secret": CredentialsSecretName})
		// A pod started by Helm before the credentials existed exits and backs
		// off; restart it so it reads them now.
		if err := i.Kube.RestartDeployment(ctx, opts.Namespace, opts.ReleaseName); err != nil {
			output.Warn(err.Error())
		}
	}

	timeout := time.Duration(opts.TimeoutSeconds) * time.Second

	if err := i.Kube.WaitForDeployment(ctx, opts.Namespace, opts.ReleaseName, timeout); err != nil {
		return nil, fmt.Errorf(
			"agent was installed but deployment did not become ready.\n\nRun:\n  incidentflow cluster diagnose --name %s --kube-context %s",
			opts.ClusterName, kubeCtx,
		)
	}
	output.Done("deployment_available", "Deployment available",
		output.Fields{"deployment": opts.ReleaseName, "namespace": opts.Namespace})

	agentStatus, err := i.pollUntilOnline(ctx, opts.ClusterName, timeout)
	if err != nil {
		return nil, fmt.Errorf(
			"agent was installed but did not become Online.\n\nRun:\n  incidentflow cluster diagnose --name %s --kube-context %s",
			opts.ClusterName, kubeCtx,
		)
	}
	output.Done("cluster_online", fmt.Sprintf("Agent connected, heartbeat received\n\nCluster %s is Online.", opts.ClusterName),
		output.Fields{"cluster_name": opts.ClusterName, "cluster_id": agentStatus.ClusterID, "agent_version": agentStatus.AgentVersion})

	return &Result{
		ClusterID:     agentStatus.ClusterID,
		ClusterName:   opts.ClusterName,
		KubeContext:   kubeCtx,
		Namespace:     opts.Namespace,
		ReleaseName:   opts.ReleaseName,
		TokenID:       tokenID,
		Registered:    registered != nil,
		Connected:     true,
		LastHeartbeat: agentStatus.LastHeartbeat.Format(time.RFC3339),
		AgentVersion:  agentStatus.AgentVersion,
		Status:        agentStatus.Status,
	}, nil
}

func (i *Installer) revokeToken(ctx context.Context, tokenID string) {
	if rerr := i.API.RevokeRegistrationToken(ctx, tokenID); rerr != nil {
		output.Warn(fmt.Sprintf("Could not revoke the unused registration token %s: %s", tokenID, rerr))
		return
	}
	output.Done("registration_token_revoked", "Unused registration token revoked", output.Fields{"token_id": tokenID})
}

// NetworkPolicyPlan is the egress policy the chart will render.
type NetworkPolicyPlan struct {
	Enabled            bool     `json:"enabled"`
	GatewayCIDRs       []string `json:"gateway_cidrs,omitempty"`
	KubernetesAPICIDRs []string `json:"kubernetes_api_cidrs,omitempty"`
	KubernetesAPIPorts []int    `json:"kubernetes_api_ports,omitempty"`
}

// networkPolicy fills in the CIDRs the chart requires. The chart allows the
// gateway only on TCP 443, so a gateway on another port cannot work with it.
func (i *Installer) networkPolicy(ctx context.Context, opts Options) (NetworkPolicyPlan, error) {
	if !opts.NetworkPolicy {
		return NetworkPolicyPlan{}, nil
	}
	u, err := url.Parse(opts.GatewayURL)
	if err != nil || u.Hostname() == "" {
		return NetworkPolicyPlan{}, fmt.Errorf("invalid gateway URL %q", opts.GatewayURL)
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"wss": "443", "https": "443", "ws": "80", "http": "80"}[u.Scheme]
	}
	if port != "443" {
		return NetworkPolicyPlan{}, fmt.Errorf(
			"the agent NetworkPolicy allows the gateway only on port 443, but %s uses port %s.\n"+
				"Use a gateway on 443, or pass --network-policy=false (local and test clusters only)",
			opts.GatewayURL, port)
	}
	np := NetworkPolicyPlan{
		Enabled:            true,
		GatewayCIDRs:       opts.GatewayCIDRs,
		KubernetesAPICIDRs: opts.KubernetesAPICIDRs,
		KubernetesAPIPorts: opts.KubernetesAPIPorts,
	}
	if len(np.GatewayCIDRs) == 0 {
		resolve := i.HostCIDRs
		if resolve == nil {
			resolve = kube.HostCIDRs
		}
		cidrs, err := resolve(ctx, u.Hostname())
		if err != nil || len(cidrs) == 0 {
			return NetworkPolicyPlan{}, fmt.Errorf("could not resolve the gateway host for the NetworkPolicy (%v).\n"+
				"Pass --gateway-cidr with the gateway's egress addresses", err)
		}
		np.GatewayCIDRs = cidrs
	}
	if len(np.KubernetesAPICIDRs) == 0 || len(np.KubernetesAPIPorts) == 0 {
		apiEndpoint, err := i.Kube.KubernetesAPI(ctx)
		if len(np.KubernetesAPICIDRs) == 0 {
			if err != nil || len(apiEndpoint.CIDRs) == 0 {
				return NetworkPolicyPlan{}, fmt.Errorf("could not detect the Kubernetes API addresses for the NetworkPolicy (%v).\n"+
					"Pass --kubernetes-api-cidr", err)
			}
			np.KubernetesAPICIDRs = apiEndpoint.CIDRs
		}
		if len(np.KubernetesAPIPorts) == 0 {
			np.KubernetesAPIPorts = apiEndpoint.Ports
			if len(np.KubernetesAPIPorts) == 0 {
				np.KubernetesAPIPorts = kube.DefaultKubernetesAPIPorts
			}
		}
	}
	return np, nil
}

// chartValues is the values document for the agent chart. It contains no
// secrets: credentials are written to the Secret after registration.
func chartValues(opts Options, np NetworkPolicyPlan) map[string]any {
	netpol := map[string]any{"enabled": np.Enabled}
	if np.Enabled {
		netpol["gatewayCIDRs"] = np.GatewayCIDRs
		netpol["kubernetesAPICIDRs"] = np.KubernetesAPICIDRs
		netpol["kubernetesAPIPorts"] = np.KubernetesAPIPorts
	}
	return map[string]any{
		"clusterName": opts.ClusterName,
		// Without it the chart appends its own name to another release name,
		// and the Deployment is not the one the plan and the checks look for.
		"fullnameOverride":      opts.ReleaseName,
		"credentialsSecretName": CredentialsSecretName,
		"namespaceAllowlist":    opts.Namespaces,
		"networkPolicy":         netpol,
		"agent": map[string]any{
			"platformUrl": opts.PlatformURL,
			"gatewayUrl":  opts.GatewayURL,
		},
	}
}

func isSystemNamespace(namespace string) bool {
	switch namespace {
	case "kube-system", "kube-public", "kube-node-lease":
		return true
	default:
		return false
	}
}

func normalizeNamespaces(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		for _, ns := range strings.Split(raw, ",") {
			ns = strings.TrimSpace(ns)
			if ns == "" || seen[ns] {
				continue
			}
			if isSystemNamespace(ns) {
				return nil, fmt.Errorf("--namespaces cannot grant agent access to system namespace %q", ns)
			}
			if problems := validation.IsDNS1123Label(ns); len(problems) != 0 {
				return nil, fmt.Errorf("--namespaces contains invalid namespace %q: %s", ns, strings.Join(problems, ", "))
			}
			seen[ns] = true
			out = append(out, ns)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--namespaces is required: list the namespaces the agent may read, e.g. --namespaces default,payments")
	}
	return out, nil
}

func promptConfirm(r io.Reader, prompt string) (bool, error) {
	fmt.Fprint(output.Err(), prompt)
	scanner := bufio.NewScanner(r)
	if scanner.Scan() {
		answer := strings.TrimSpace(strings.ToLower(scanner.Text()))
		return answer == "y" || answer == "yes", nil
	}
	if err := scanner.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// printHelmCommand prints the Helm command the installer runs. It carries no
// secrets: the agent credentials are written to a Secret after registration.
func printHelmCommand(opts Options, kubeCtx string, np NetworkPolicyPlan) {
	w := output.Err()
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Equivalent Helm command (no secrets; the CLI registers the agent and then")
	fmt.Fprintf(w, "writes agent_id and agent_token to Secret %s/%s):\n", opts.Namespace, CredentialsSecretName)
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  helm upgrade --install %s %s \\\n", opts.ReleaseName, opts.ChartRef)
	if kubeCtx != "" {
		fmt.Fprintf(w, "    --kube-context %s \\\n", kubeCtx)
	}
	fmt.Fprintf(w, "    --namespace %s \\\n", opts.Namespace)
	fmt.Fprintf(w, "    --create-namespace \\\n")
	if opts.ChartVersion != "" && opts.ChartVersion != "latest" {
		fmt.Fprintf(w, "    --version %s \\\n", opts.ChartVersion)
	}
	fmt.Fprintf(w, "    --set-string clusterName=%s \\\n", opts.ClusterName)
	fmt.Fprintf(w, "    --set fullnameOverride=%s \\\n", opts.ReleaseName)
	fmt.Fprintf(w, "    --set credentialsSecretName=%s \\\n", CredentialsSecretName)
	fmt.Fprintf(w, "    --set 'namespaceAllowlist={%s}' \\\n", strings.Join(opts.Namespaces, ","))
	fmt.Fprintf(w, "    --set agent.platformUrl=%s \\\n", opts.PlatformURL)
	fmt.Fprintf(w, "    --set agent.gatewayUrl=%s \\\n", opts.GatewayURL)
	if np.Enabled {
		fmt.Fprintf(w, "    --set 'networkPolicy.gatewayCIDRs={%s}' \\\n", strings.Join(np.GatewayCIDRs, ","))
		fmt.Fprintf(w, "    --set 'networkPolicy.kubernetesAPICIDRs={%s}' \\\n", strings.Join(np.KubernetesAPICIDRs, ","))
		fmt.Fprintf(w, "    --set 'networkPolicy.kubernetesAPIPorts={%s}'\n", joinInts(np.KubernetesAPIPorts, ","))
	} else {
		fmt.Fprintf(w, "    --set networkPolicy.enabled=false\n")
	}
	fmt.Fprintln(w)
}

func (i *Installer) pollUntilOnline(ctx context.Context, clusterName string, timeout time.Duration) (*api.AgentStatus, error) {
	deadline := time.Now().Add(timeout)

	for time.Now().Before(deadline) {
		status, err := i.API.GetAgentStatus(ctx, clusterName)
		if err == nil && (status.Connected || status.Status == "online") {
			return status, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}

	return nil, fmt.Errorf("timeout waiting for cluster %s to become Online", clusterName)
}

func joinInts(in []int, sep string) string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = strconv.Itoa(v)
	}
	return strings.Join(out, sep)
}
