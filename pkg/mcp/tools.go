// Package mcp holds MCP-style tool handlers that reuse the CLI's installer code.
//
// Status: this package is a library, not an MCP server. Nothing in this
// repository registers these handlers with an MCP transport yet, so no AI
// client can call them today. A local stdio MCP server would wrap Registry.
// Handlers write progress only to stderr (see internal/output), so they are
// safe to run behind a stdio transport, whose stdout is the protocol stream.
//
// Mutating handlers (install, uninstall, upgrade) skip the CLI confirmation
// prompt: the MCP client must get the user's approval before calling them.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/install"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
)

// ToolHandler is a generic MCP tool handler function.
type ToolHandler func(ctx context.Context, params json.RawMessage) (any, error)

// Registry returns all registered MCP tool handlers.
func Registry(cfg *config.Config) map[string]ToolHandler {
	return map[string]ToolHandler{
		"incidentflow.install_cluster":    installCluster(cfg),
		"incidentflow.cluster_status":     clusterStatus(cfg),
		"incidentflow.list_clusters":      listClusters(cfg),
		"incidentflow.uninstall_cluster":  uninstallCluster(cfg),
		"incidentflow.deregister_cluster": deregisterCluster(cfg),
		"incidentflow.diagnose_cluster":   diagnoseCluster(cfg),
		"incidentflow.upgrade_agent":      upgradeAgent(cfg),
	}
}

func decode(params json.RawMessage, v any) error {
	if len(params) == 0 {
		params = []byte("{}")
	}
	if err := json.Unmarshal(params, v); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}

func requireName(name string) error {
	if name == "" {
		return errors.New("cluster_name is required")
	}
	return nil
}

func newInstaller(cfg *config.Config, kubeContext string) (*install.Installer, error) {
	kubeClient, err := kube.NewClient(kubeContext)
	if err != nil {
		return nil, err
	}
	helmClient, err := helm.NewClient(kubeClient.ContextName())
	if err != nil {
		return nil, err
	}
	apiClient, err := api.NewClientFromConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &install.Installer{
		API:  apiClient,
		Kube: kubeClient,
		Helm: helmClient,
	}, nil
}

type installClusterParams struct {
	ClusterName  string `json:"cluster_name"`
	DisplayName  string `json:"display_name"`
	KubeContext  string `json:"kube_context"`
	Namespace    string `json:"namespace"`
	ChartVersion string `json:"chart_version"`
	DryRun       bool   `json:"dry_run"`
	// AllowedNamespaces is the chart's namespaceAllowlist (required).
	AllowedNamespaces []string `json:"allowed_namespaces"`
	// NetworkPolicy defaults to true, except for the local environment.
	NetworkPolicy *bool `json:"network_policy"`
}

func installCluster(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p installClusterParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		if err := requireName(p.ClusterName); err != nil {
			return nil, err
		}

		installer, err := newInstaller(cfg, p.KubeContext)
		if err != nil {
			return nil, err
		}

		networkPolicy := cfg.Env != config.EnvLocal
		if p.NetworkPolicy != nil {
			networkPolicy = *p.NetworkPolicy
		}
		return installer.InstallCluster(ctx, install.Options{
			ClusterName:   p.ClusterName,
			DisplayName:   p.DisplayName,
			Namespace:     p.Namespace,
			ChartVersion:  p.ChartVersion,
			PlatformURL:   config.AgentAPIURL(cfg.Env, cfg.APIURL),
			GatewayURL:    config.GatewayURL(cfg.Env),
			Namespaces:    p.AllowedNamespaces,
			NetworkPolicy: networkPolicy,
			DryRun:        p.DryRun,
			NoDiff:        true,
			ConfigEnv:     cfg.Env,
			ConfigAppURL:  cfg.AppURL,
			ConfigAPIURL:  cfg.APIURL,
			Yes:           true, // caller must obtain user approval first
		})
	}
}

type clusterNameParams struct {
	ClusterName string `json:"cluster_name"`
	KubeContext string `json:"kube_context"`
	Namespace   string `json:"namespace"`
}

func clusterStatus(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p clusterNameParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		if err := requireName(p.ClusterName); err != nil {
			return nil, err
		}
		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return nil, err
		}
		return client.GetAgentStatus(ctx, p.ClusterName)
	}
}

func listClusters(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return nil, err
		}
		clusters, err := client.ListClusters(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": clusters}, nil
	}
}

type uninstallParams struct {
	ClusterName       string `json:"cluster_name"`
	KubeContext       string `json:"kube_context"`
	Namespace         string `json:"namespace"`
	RevokeCredentials bool   `json:"revoke_credentials"`
}

func uninstallCluster(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p uninstallParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		if err := requireName(p.ClusterName); err != nil {
			return nil, err
		}

		namespace := p.Namespace
		if namespace == "" {
			namespace = config.DefaultNamespace
		}

		// Check the credentials before touching the cluster, so a bad
		// login cannot leave the release removed but the cluster registered.
		var apiClient *api.Client
		var err error
		if p.RevokeCredentials {
			if apiClient, err = api.NewClientFromConfig(cfg); err != nil {
				return nil, err
			}
		}

		kubeClient, err := kube.NewClient(p.KubeContext)
		if err != nil {
			return nil, err
		}
		helmClient, err := helm.NewClient(kubeClient.ContextName())
		if err != nil {
			return nil, err
		}

		// A missing release is already uninstalled; still deregister below.
		removed := false
		if _, statusErr := helmClient.Status(ctx, config.DefaultRelease, namespace); statusErr == nil {
			if err := helmClient.Uninstall(ctx, config.DefaultRelease, namespace); err != nil {
				return nil, err
			}
			removed = true
		}

		result := map[string]any{
			"cluster_name":         p.ClusterName,
			"kube_context":         kubeClient.ContextName(),
			"helm_release_removed": removed,
			"helm_release_absent":  !removed,
			"deregistered":         false,
		}

		if p.RevokeCredentials {
			resp, err := apiClient.DeregisterCluster(ctx, p.ClusterName)
			if err != nil {
				// Report the partial state instead of hiding it.
				return result, fmt.Errorf("the cluster is still registered in IncidentFlow: %w", err)
			}
			result["deregistered"] = resp.Removed
		}

		return result, nil
	}
}

func deregisterCluster(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p clusterNameParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		if err := requireName(p.ClusterName); err != nil {
			return nil, err
		}
		client, err := api.NewClientFromConfig(cfg)
		if err != nil {
			return nil, err
		}
		return client.DeregisterCluster(ctx, p.ClusterName)
	}
}

func diagnoseCluster(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p clusterNameParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}

		installer, err := newInstaller(cfg, p.KubeContext)
		if err != nil {
			return nil, err
		}

		return installer.Diagnose(ctx, install.DiagnosticsOptions{
			ClusterName: p.ClusterName,
			Namespace:   p.Namespace,
		})
	}
}

// upgradeAgent upgrades the chart and keeps the release's current values
// (cluster name, URLs, registration token). Without --reuse-values the
// upgrade would reset them to chart defaults and disconnect the agent.
func upgradeAgent(cfg *config.Config) ToolHandler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p struct {
			ClusterName  string `json:"cluster_name"`
			KubeContext  string `json:"kube_context"`
			Namespace    string `json:"namespace"`
			ChartRef     string `json:"chart_ref"`
			ChartVersion string `json:"chart_version"`
		}
		if err := decode(params, &p); err != nil {
			return nil, err
		}

		namespace := p.Namespace
		if namespace == "" {
			namespace = config.DefaultNamespace
		}
		chartRef := p.ChartRef
		if chartRef == "" {
			chartRef = config.DefaultChartRef
		}

		kubeClient, err := kube.NewClient(p.KubeContext)
		if err != nil {
			return nil, err
		}
		helmClient, err := helm.NewClient(kubeClient.ContextName())
		if err != nil {
			return nil, err
		}

		if err := helmClient.Upgrade(ctx, helm.InstallOptions{
			ReleaseName: config.DefaultRelease,
			ChartRef:    chartRef,
			Version:     p.ChartVersion,
			Namespace:   namespace,
			ReuseValues: true,
		}); err != nil {
			return nil, err
		}

		return map[string]string{
			"status":       "upgraded",
			"cluster_name": p.ClusterName,
			"kube_context": kubeClient.ContextName(),
		}, nil
	}
}
