package install

import (
	"context"
	"fmt"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
)

type UpgradeOptions struct {
	ClusterName  string
	Namespace    string
	ReleaseName  string
	ChartRef     string
	ChartVersion string // empty means latest
	DryRun       bool
	Timeout      time.Duration
	// Confirm is asked once, after the preflight and before the change.
	Confirm func(question string) error
}

// UpgradeResult is the JSON of `cluster upgrade`. With DryRun nothing was
// changed and the To fields are empty.
type UpgradeResult struct {
	ClusterName  string `json:"cluster_name"`
	KubeContext  string `json:"kube_context"`
	Namespace    string `json:"namespace"`
	Release      string `json:"release"`
	DryRun       bool   `json:"dry_run"`
	FromChart    string `json:"from_chart_version"`
	ToChart      string `json:"to_chart_version,omitempty"`
	FromRevision int    `json:"from_revision"`
	ToRevision   int    `json:"to_revision,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
	Connected    bool   `json:"connected"`
}

// UpgradeAgent moves an installed agent to another chart version and keeps
// the release's values and credentials. It never installs or registers.
func (i *Installer) UpgradeAgent(ctx context.Context, opts UpgradeOptions) (*UpgradeResult, error) {
	if opts.Namespace == "" {
		opts.Namespace = config.DefaultNamespace
	}
	if opts.ReleaseName == "" {
		opts.ReleaseName = config.DefaultRelease
	}
	if opts.ChartRef == "" {
		opts.ChartRef = config.DefaultChartRef
	}
	kubeCtx := i.Kube.ContextName()
	output.Done("kube_context_selected", "Kubernetes context: "+kubeCtx, output.Fields{"kube_context": kubeCtx, "server": i.Kube.Server()})
	if err := i.Kube.Ping(ctx); err != nil {
		return nil, err
	}
	before, err := i.Helm.Status(ctx, opts.ReleaseName, opts.Namespace)
	if err != nil {
		return nil, errs.New(errs.NotFound, "agent_not_installed",
			"%w in context %s. Upgrade works on an existing Helm release; to install the agent run:\n  incidentflow cluster install --name %s", err, kubeCtx, opts.ClusterName)
	}
	existing, err := i.Kube.InspectAgentInstall(ctx, opts.Namespace, opts.ReleaseName, CredentialsSecretName)
	if err != nil {
		return nil, fmt.Errorf("inspecting namespace %s: %w", opts.Namespace, err)
	}
	if existing.ArgoCDInstance != "" {
		return nil, errs.New(errs.Conflict, "managed_elsewhere",
			"the agent in %s is managed by Argo CD application %s: change the chart version there", opts.Namespace, existing.ArgoCDInstance)
	}
	if _, err := i.API.GetAgentStatus(ctx, opts.ClusterName); err != nil {
		return nil, err
	}
	if err := i.Kube.CheckPermissions(ctx, kube.RequiredPermissions(opts.Namespace, nil)); err != nil {
		return nil, err
	}
	if err := i.Helm.ShowChart(ctx, opts.ChartRef, opts.ChartVersion); err != nil {
		return nil, err
	}

	res := &UpgradeResult{ClusterName: opts.ClusterName, KubeContext: kubeCtx, Namespace: opts.Namespace, Release: opts.ReleaseName,
		DryRun: opts.DryRun, FromChart: before.ChartVersion, FromRevision: before.Revision}
	target := opts.ChartVersion
	if target == "" {
		target = "latest"
	}
	from := ""
	if before.ChartVersion != "" {
		from = "from chart " + before.ChartVersion + " "
	}
	what := fmt.Sprintf("Upgrade release %s/%s in context %q %sto %s", opts.Namespace, opts.ReleaseName, kubeCtx, from, target)
	if opts.DryRun {
		output.Done("upgrade_dry_run_completed", what+".\nDry run: nothing was changed.", nil)
		return res, nil
	}
	if opts.Confirm != nil {
		if err := opts.Confirm(what + "?"); err != nil {
			return nil, err
		}
	}

	recover := fmt.Sprintf("To go back to the previous version run:\n  helm --kube-context %s -n %s rollback %s %d", kubeCtx, opts.Namespace, opts.ReleaseName, before.Revision)
	if err := i.Helm.Upgrade(ctx, helm.InstallOptions{ReleaseName: opts.ReleaseName, ChartRef: opts.ChartRef, Version: opts.ChartVersion,
		Namespace: opts.Namespace, ReuseValues: true}); err != nil {
		return nil, fmt.Errorf("%w\n\n%s", err, recover)
	}
	output.Done("helm_release_upgraded", "Helm release upgraded", output.Fields{"release": opts.ReleaseName, "namespace": opts.Namespace, "kube_context": kubeCtx})
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	if err := i.Kube.WaitForDeployment(ctx, opts.Namespace, opts.ReleaseName, timeout); err != nil {
		return nil, fmt.Errorf("the release was upgraded but the deployment did not become ready: %w\n\n%s", err, recover)
	}
	st, err := i.WaitOnline(ctx, opts.ClusterName, timeout)
	if err != nil {
		return nil, fmt.Errorf("the release was upgraded but the agent is not connected: %w\n\n%s", err, recover)
	}
	if after, err := i.Helm.Status(ctx, opts.ReleaseName, opts.Namespace); err == nil {
		res.ToChart, res.ToRevision = after.ChartVersion, after.Revision
	}
	res.Connected, res.AgentVersion = true, st.AgentVersion
	output.Done("cluster_online", fmt.Sprintf("Cluster %s is online", opts.ClusterName), output.Fields{"cluster_name": opts.ClusterName, "agent_version": st.AgentVersion})
	return res, nil
}

// WaitOnline polls the platform until the agent of a cluster is connected.
func (i *Installer) WaitOnline(ctx context.Context, clusterName string, timeout time.Duration) (*api.AgentStatus, error) {
	return i.pollUntilOnline(ctx, clusterName, timeout)
}
