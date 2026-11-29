package install

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
)

// APIClient is the subset of api.Client used by the installer.
type APIClient interface {
	CreateRegistrationToken(ctx context.Context, req api.CreateTokenRequest) (*api.CreateTokenResponse, error)
	RevokeRegistrationToken(ctx context.Context, tokenID string) error
	GetAgentStatus(ctx context.Context, clusterName string) (*api.AgentStatus, error)
}

// KubeClient is the subset of kube.Client used by the installer.
type KubeClient interface {
	ContextName() string
	Server() string
	Ping(ctx context.Context) error
	CheckPermissions(ctx context.Context) error
	WaitForDeployment(ctx context.Context, namespace, name string, timeout time.Duration) error
	GetDeploymentStatus(ctx context.Context, namespace, name string) (string, error)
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
}

// InstallCluster is the single source of truth for agent installation.
// Used by both the CLI and the MCP tool.
//
// Phases:
//
//	A — Preflight checks (always run, read-only)
//	B — Installation plan + optional helm diff (always run, read-only)
//	C — Confirmation prompt (skipped when opts.Yes or opts.DryRun)
//	D — Mutations: token creation, helm upgrade, rollout wait
func (i *Installer) InstallCluster(ctx context.Context, opts Options) (*Result, error) {
	opts.applyDefaults()

	if opts.ClusterName == "" {
		return nil, fmt.Errorf("--name is required")
	}
	if opts.GatewayURL == "" {
		return nil, fmt.Errorf("no agent gateway URL for environment %q: pass --gateway-url", opts.ConfigEnv)
	}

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

	if err := i.Kube.CheckPermissions(ctx); err != nil {
		return nil, err
	}
	output.Done("kube_permissions_verified", "Permissions verified", nil)

	if err := i.Helm.ShowChart(ctx, opts.ChartRef, opts.ChartVersion); err != nil {
		return nil, err
	}
	output.Done("helm_chart_found", "Helm chart found", output.Fields{"chart": opts.ChartRef, "chart_version": opts.ChartVersion})

	// ── Phase B: Plan ───────────────────────────────────────────────────────

	version := opts.ChartVersion
	if version == "" {
		version = "latest"
	}

	plan := &Plan{
		Environment: EnvironmentInfo{
			Env:    opts.ConfigEnv,
			AppURL: opts.ConfigAppURL,
			APIURL: opts.PlatformURL,
		},
		Kubernetes: KubernetesInfo{
			Context:   kubeCtx,
			Server:    i.Kube.Server(),
			Namespace: opts.Namespace,
			Release:   opts.ReleaseName,
		},
		Agent: AgentInfo{
			ClusterName: opts.ClusterName,
			ChartRef:    opts.ChartRef,
			Version:     version,
			PlatformURL: opts.PlatformURL,
			GatewayURL:  opts.GatewayURL,
		},
		Resources: defaultResources(opts.ReleaseName, opts.Namespace),
	}

	if output.Text() {
		plan.Print()
	}
	output.Event(output.LevelInfo, "install_plan_ready", output.Fields{
		"cluster_name": opts.ClusterName, "kube_context": kubeCtx, "server": plan.Kubernetes.Server,
		"namespace": opts.Namespace, "release": opts.ReleaseName, "chart": opts.ChartRef,
		"chart_version": version, "platform_url": opts.PlatformURL, "gateway_url": opts.GatewayURL,
		"environment": opts.ConfigEnv, "dry_run": opts.DryRun,
	})

	// Helm diff — uses a placeholder token so no real token is ever created here.
	if opts.ForceDiff && !i.Helm.HasDiffPlugin() {
		return nil, fmt.Errorf(
			"helm-diff plugin is not installed.\n\n" +
				"Install it with:\n  helm plugin install https://github.com/databus23/helm-diff",
		)
	}

	plan.HelmDiffAvailable = i.Helm.HasDiffPlugin()
	showDiff := !opts.NoDiff

	if showDiff {
		if plan.HelmDiffAvailable {
			diffOpts := helm.InstallOptions{
				ReleaseName: opts.ReleaseName,
				ChartRef:    opts.ChartRef,
				Version:     opts.ChartVersion,
				Namespace:   opts.Namespace,
				Set: map[string]string{
					"agent.clusterName":       opts.ClusterName,
					"agent.platformUrl":       opts.PlatformURL,
					"agent.gatewayUrl":        opts.GatewayURL,
					"agent.registrationToken": "***PLACEHOLDER***",
				},
			}
			if diffOut, err := i.Helm.Diff(ctx, diffOpts); err == nil {
				plan.HelmDiff = diffOut
			} else {
				output.Warn(fmt.Sprintf("helm diff failed: %s", err))
			}
		}

		if output.Text() {
			plan.PrintDiff()
		}
	}

	// Print equivalent helm command with token masked.
	if opts.PrintCommand && output.Text() {
		printHelmCommand(opts, kubeCtx)
	}

	// Dry run: output plan and exit before any mutations.
	if opts.DryRun {
		output.Done("install_dry_run_completed", "Dry run complete. No resources were created or modified.", nil)
		if output.IsJSON() {
			return nil, output.JSON(plan)
		}
		return nil, nil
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

	tokenResp, err := i.API.CreateRegistrationToken(ctx, api.CreateTokenRequest{
		ClusterName: opts.ClusterName,
		Name:        opts.DisplayName,
	})
	if err != nil {
		return nil, err
	}
	output.RegisterSecret(tokenResp.RegistrationToken)
	output.Done("registration_token_created", "Registration token created",
		output.Fields{"token_id": tokenResp.TokenItem.ID, "cluster_name": opts.ClusterName})

	helmOpts := helm.InstallOptions{
		ReleaseName: opts.ReleaseName,
		ChartRef:    opts.ChartRef,
		Version:     opts.ChartVersion,
		Namespace:   opts.Namespace,
		Wait:        false, // we handle waiting ourselves below
		Set: map[string]string{
			"agent.clusterName": opts.ClusterName,
			"agent.platformUrl": opts.PlatformURL,
			"agent.gatewayUrl":  opts.GatewayURL,
		},
		// Never on the helm command line: other local users can read it.
		SecretSet: map[string]string{
			"agent.registrationToken": tokenResp.RegistrationToken,
		},
	}

	if err := i.Helm.Upgrade(ctx, helmOpts); err != nil {
		// The token was never delivered to an agent; do not leave it usable.
		if rerr := i.API.RevokeRegistrationToken(ctx, tokenResp.TokenItem.ID); rerr != nil {
			output.Warn(fmt.Sprintf("Could not revoke the unused registration token %s: %s", tokenResp.TokenItem.ID, rerr))
		} else {
			output.Done("registration_token_revoked", "Unused registration token revoked",
				output.Fields{"token_id": tokenResp.TokenItem.ID})
		}
		return nil, err
	}
	output.Done("helm_release_installed", "Helm release installed",
		output.Fields{"release": opts.ReleaseName, "namespace": opts.Namespace, "kube_context": kubeCtx})

	timeout := time.Duration(opts.TimeoutSeconds) * time.Second

	if err := i.Kube.WaitForDeployment(ctx, opts.Namespace, opts.ReleaseName, timeout); err != nil {
		return nil, fmt.Errorf(
			"agent was installed but deployment did not become ready.\n\nRun:\n  incidentflow cluster diagnose --name %s",
			opts.ClusterName,
		)
	}
	output.Done("deployment_available", "Deployment available",
		output.Fields{"deployment": opts.ReleaseName, "namespace": opts.Namespace})

	agentStatus, err := i.pollUntilOnline(ctx, opts.ClusterName, timeout)
	if err != nil {
		return nil, fmt.Errorf(
			"agent was installed but did not become Online.\n\nRun:\n  incidentflow cluster diagnose --name %s",
			opts.ClusterName,
		)
	}
	output.Done("cluster_online", fmt.Sprintf("Agent registered, heartbeat received\n\nCluster %s is Online.", opts.ClusterName),
		output.Fields{"cluster_name": opts.ClusterName, "cluster_id": agentStatus.ClusterID, "agent_version": agentStatus.AgentVersion})

	return &Result{
		ClusterID:     agentStatus.ClusterID,
		ClusterName:   opts.ClusterName,
		KubeContext:   kubeCtx,
		Namespace:     opts.Namespace,
		ReleaseName:   opts.ReleaseName,
		TokenID:       tokenResp.TokenItem.ID,
		Connected:     true,
		LastHeartbeat: agentStatus.LastHeartbeat.Format(time.RFC3339),
		AgentVersion:  agentStatus.AgentVersion,
		Status:        agentStatus.Status,
	}, nil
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

// printHelmCommand prints the equivalent helm command with the token masked.
// Never prints real tokens.
func printHelmCommand(opts Options, kubeCtx string) {
	w := output.Err()
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Equivalent Helm command:")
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
	fmt.Fprintf(w, "    --set agent.clusterName=%s \\\n", opts.ClusterName)
	fmt.Fprintf(w, "    --set agent.platformUrl=%s \\\n", opts.PlatformURL)
	fmt.Fprintf(w, "    --set agent.gatewayUrl=%s \\\n", opts.GatewayURL)
	fmt.Fprintf(w, "    --set agent.registrationToken=<TOKEN_MASKED>\n")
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
