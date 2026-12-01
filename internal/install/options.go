package install

import (
	"github.com/incidentflow/incidentflow-cli/internal/config"
)

// Options controls the install process (single source of truth for CLI + MCP).
type Options struct {
	ClusterName    string
	DisplayName    string
	Namespace      string
	PlatformURL    string
	GatewayURL     string
	ChartRef       string
	ChartVersion   string
	ReleaseName    string
	TimeoutSeconds int

	// Namespaces is the chart's namespaceAllowlist: the only namespaces the
	// agent may read. The chart rejects an empty list.
	Namespaces []string

	// NetworkPolicy enables the chart's default-deny egress policy. The CIDR
	// lists are detected when empty: the gateway host is resolved and the
	// in-cluster API endpoints are read from default/kubernetes.
	NetworkPolicy      bool
	GatewayCIDRs       []string
	KubernetesAPICIDRs []string
	// KubernetesAPIPorts are the TCP ports allowed to KubernetesAPICIDRs.
	// Detected from default/kubernetes when empty (443 plus e.g. 6443).
	KubernetesAPIPorts []int

	// InstallerVersion is reported to the platform as the registering client.
	InstallerVersion string

	// UX control
	Yes          bool // skip confirmation prompt (CI / MCP / --yes flag)
	DryRun       bool // Phase A+B only; no mutations, no token created
	ForceDiff    bool // require helm-diff plugin; error if missing
	NoDiff       bool // skip diff even if plugin is installed
	PrintCommand bool // print equivalent helm command with token masked

	// Populated from loaded config — set by caller before passing to InstallCluster.
	ConfigEnv    string
	ConfigAppURL string
	ConfigAPIURL string // the API this CLI talks to (PlatformURL is the agent's view)
}

// Result is returned after a successful install (JSON-serialisable).
type Result struct {
	ClusterID     string `json:"cluster_id,omitempty"`
	ClusterName   string `json:"cluster_name"`
	KubeContext   string `json:"kube_context"`
	Namespace     string `json:"namespace"`
	ReleaseName   string `json:"release_name"`
	TokenID       string `json:"token_id,omitempty"`
	Registered    bool   `json:"registered"` // false when existing credentials were kept
	Connected     bool   `json:"connected"`
	LastHeartbeat string `json:"last_heartbeat,omitempty"`
	AgentVersion  string `json:"agent_version,omitempty"`
	Status        string `json:"status"`
}

func (o *Options) applyDefaults() {
	if o.Namespace == "" {
		o.Namespace = config.DefaultNamespace
	}
	if o.PlatformURL == "" {
		o.PlatformURL = config.DefaultAPIURL()
	}
	if o.GatewayURL == "" {
		o.GatewayURL = config.GatewayURL(o.ConfigEnv)
	}
	if o.ChartRef == "" {
		o.ChartRef = config.DefaultChartRef
	}
	if o.ReleaseName == "" {
		o.ReleaseName = config.DefaultRelease
	}
	if o.TimeoutSeconds == 0 {
		o.TimeoutSeconds = 300
	}
	if o.DisplayName == "" {
		o.DisplayName = o.ClusterName
	}
	if o.ChartVersion == "" {
		o.ChartVersion = "latest"
	}
	if o.InstallerVersion == "" {
		o.InstallerVersion = "incidentflow-cli"
	}
}

// CredentialsSecretName is the chart's default agent.credentialsSecretName.
const CredentialsSecretName = "incidentflow-agent-credentials"
