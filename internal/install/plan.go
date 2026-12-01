package install

import (
	"fmt"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
)

// Plan describes what an installation will do before any mutations happen.
type Plan struct {
	Environment EnvironmentInfo      `json:"environment"`
	Kubernetes  KubernetesInfo       `json:"kubernetes"`
	Agent       AgentInfo            `json:"agent"`
	Existing    kube.ExistingInstall `json:"existing"`
	Resources   []Resource           `json:"resources"`
	Notes       []string             `json:"notes,omitempty"`
	// Blockers explain why a real install would be refused.
	Blockers          []string `json:"blockers,omitempty"`
	HelmDiffAvailable bool     `json:"helm_diff_available"`
	HelmDiff          string   `json:"helm_diff,omitempty"`
}

type EnvironmentInfo struct {
	Env    string `json:"env"`
	AppURL string `json:"app_url"`
	APIURL string `json:"api_url"`
}

type KubernetesInfo struct {
	Context   string `json:"context"`
	Server    string `json:"server,omitempty"`
	Namespace string `json:"namespace"`
	Release   string `json:"release"`
}

type AgentInfo struct {
	ClusterName   string            `json:"cluster_name"`
	ChartRef      string            `json:"chart"`
	Version       string            `json:"version"`
	PlatformURL   string            `json:"platform_url"`
	GatewayURL    string            `json:"gateway_url"`
	Namespaces    []string          `json:"allowed_namespaces"`
	NetworkPolicy NetworkPolicyPlan `json:"network_policy"`
}

type Resource struct {
	Action string `json:"action"` // "+" create, "~" update
	Kind   string `json:"kind"`
	Name   string `json:"name"`
}

// planResources lists what the chart renders, marking objects that already
// exist as updates.
func planResources(opts Options, existing kube.ExistingInstall, networkPolicy bool) []Resource {
	act := func(exists bool) string {
		if exists {
			return "~"
		}
		return "+"
	}
	release := opts.ReleaseName
	inRelease := existing.DeploymentExists // the rest of the release exists with it
	res := []Resource{
		{act(existing.NamespaceExists), "Namespace", opts.Namespace},
		{act(inRelease), "ServiceAccount", release},
		{act(inRelease), "ConfigMap", release + "-config"},
		{act(existing.HasCredentials || inRelease), "Secret", CredentialsSecretName},
		{act(inRelease), "Role", opts.Namespace + "/" + release + "-credentials"},
		{act(inRelease), "RoleBinding", opts.Namespace + "/" + release + "-credentials"},
	}
	for _, ns := range opts.Namespaces {
		res = append(res,
			Resource{act(inRelease), "Role", ns + "/" + release},
			Resource{act(inRelease), "RoleBinding", ns + "/" + release},
		)
	}
	if networkPolicy {
		res = append(res, Resource{act(inRelease), "NetworkPolicy", release})
	}
	res = append(res, Resource{act(existing.DeploymentExists), "Deployment", release})
	return res
}

// Print writes the human-readable plan to stderr; stdout stays for data.
func (p *Plan) Print() {
	w := output.Err()
	col := func(label, value string) {
		fmt.Fprintf(w, "    %-16s %s\n", label, value)
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "Installation Plan")
	fmt.Fprintln(w)

	fmt.Fprintln(w, "  Environment")
	col("Env:", p.Environment.Env)
	col("App URL:", p.Environment.AppURL)
	col("API URL:", p.Environment.APIURL)
	fmt.Fprintln(w)

	fmt.Fprintln(w, "  Kubernetes")
	col("Context:", p.Kubernetes.Context)
	if p.Kubernetes.Server != "" {
		col("Server:", p.Kubernetes.Server)
	}
	col("Namespace:", p.Kubernetes.Namespace)
	col("Release:", p.Kubernetes.Release)
	fmt.Fprintln(w)

	fmt.Fprintln(w, "  Agent")
	col("Cluster name:", p.Agent.ClusterName)
	col("Chart:", p.Agent.ChartRef)
	col("Version:", p.Agent.Version)
	col("Platform URL:", p.Agent.PlatformURL)
	col("Gateway URL:", p.Agent.GatewayURL)
	col("Namespaces:", strings.Join(p.Agent.Namespaces, ", "))
	if p.Agent.NetworkPolicy.Enabled {
		col("Egress policy:", "gateway "+strings.Join(p.Agent.NetworkPolicy.GatewayCIDRs, ", ")+
			"; API "+strings.Join(p.Agent.NetworkPolicy.KubernetesAPICIDRs, ", ")+
			" ports "+joinInts(p.Agent.NetworkPolicy.KubernetesAPIPorts, ", "))
	} else {
		col("Egress policy:", "disabled")
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "  Resources that may be created or updated:")
	for _, r := range p.Resources {
		fmt.Fprintf(w, "    %s %-24s %s\n", output.Green(r.Action), r.Kind, r.Name)
	}
	fmt.Fprintln(w)
	for _, n := range p.Notes {
		fmt.Fprintf(w, "  %s\n", n)
	}
	for _, b := range p.Blockers {
		fmt.Fprintf(w, "  ✗ %s\n", b)
	}
	if len(p.Notes)+len(p.Blockers) > 0 {
		fmt.Fprintln(w)
	}
}

func (p *Plan) PrintDiff() {
	w := output.Err()
	fmt.Fprintln(w, "Helm Diff")
	fmt.Fprintln(w)

	if !p.HelmDiffAvailable {
		fmt.Fprintln(w, "  helm-diff plugin not installed. Skipping detailed diff.")
		fmt.Fprintln(w, "  Install it with:")
		fmt.Fprintln(w, "    helm plugin install https://github.com/databus23/helm-diff")
		fmt.Fprintln(w)
		return
	}

	if strings.TrimSpace(p.HelmDiff) == "" {
		fmt.Fprintln(w, "  No changes detected.")
		fmt.Fprintln(w)
		return
	}

	for _, line := range strings.Split(strings.TrimRight(p.HelmDiff, "\n"), "\n") {
		fmt.Fprintln(w, "  "+line)
	}
	fmt.Fprintln(w)
}
