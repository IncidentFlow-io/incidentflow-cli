package install

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
)

type DiagnosticsOptions struct {
	ClusterName string
	Namespace   string
	ReleaseName string
}

// Sources of a diagnostic check. Local checks read the kubeconfig context on
// this machine; platform checks read what IncidentFlow knows about the cluster.
const (
	SourceHelm     = "local_helm"
	SourceKube     = "local_kubernetes"
	SourcePlatform = "platform_api"
)

// HeartbeatStaleAfter is how old the last heartbeat may be before the agent
// is treated as disconnected. Agents send one every 30 seconds by default.
const HeartbeatStaleAfter = 3 * time.Minute

// Check is one section of the report. Error is set when the check could not run.
type Check[T any] struct {
	Source string `json:"source"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Data   T      `json:"data,omitzero"`
}

// DiagnosticsReport is the result of `cluster diagnose` (JSON-serialisable).
type DiagnosticsReport struct {
	ClusterName string `json:"cluster_name"`
	KubeContext string `json:"kube_context"`
	Server      string `json:"server,omitempty"`
	Namespace   string `json:"namespace"`
	Release     string `json:"release"`

	HelmRelease Check[*helm.ReleaseStatus] `json:"helm_release"`
	Deployment  Check[string]              `json:"deployment"`
	Pods        Check[[]kube.PodInfo]      `json:"pods"`
	Warnings    Check[[]kube.EventInfo]    `json:"warning_events"`
	Platform    Check[*api.AgentStatus]    `json:"platform"`

	// ManagedBy names the tool that owns the agent Deployment when it is not
	// a Helm release in this context, e.g. "argocd:<application>".
	ManagedBy string `json:"managed_by,omitempty"`
	// StaleHeartbeat is set when the platform reports the agent online but
	// its last heartbeat is older than HeartbeatStaleAfter.
	StaleHeartbeat bool `json:"stale_heartbeat"`

	// ContextMismatch is set when the local kubeconfig context has a healthy
	// agent but the platform does not see this cluster online — usually the
	// wrong --kube-context or --name.
	ContextMismatch bool     `json:"context_mismatch"`
	Findings        []string `json:"findings"`
	Healthy         bool     `json:"healthy"`
}

func (i *Installer) Diagnose(ctx context.Context, opts DiagnosticsOptions) (*DiagnosticsReport, error) {
	if opts.ClusterName == "" {
		return nil, errors.New("--name is required")
	}
	if opts.Namespace == "" {
		opts.Namespace = config.DefaultNamespace
	}
	if opts.ReleaseName == "" {
		opts.ReleaseName = config.DefaultRelease
	}

	r := &DiagnosticsReport{
		ClusterName: opts.ClusterName,
		KubeContext: i.Kube.ContextName(),
		Server:      i.Kube.Server(),
		Namespace:   opts.Namespace,
		Release:     opts.ReleaseName,
		Findings:    []string{},
	}

	r.HelmRelease.Source = SourceHelm
	if rs, err := i.Helm.Status(ctx, opts.ReleaseName, opts.Namespace); err != nil {
		r.HelmRelease.Error = err.Error()
	} else {
		r.HelmRelease.Data = rs
		r.HelmRelease.OK = rs.Status == "deployed"
	}

	r.Deployment.Source = SourceKube
	if st, ready, err := i.Kube.GetDeploymentStatus(ctx, opts.Namespace, opts.ReleaseName); err != nil {
		r.Deployment.Error = err.Error()
	} else {
		r.Deployment.Data = st
		r.Deployment.OK = ready
	}

	// A chart rendered by Argo CD has no Helm release; that is not a fault.
	deploymentExists := r.Deployment.Error == ""
	if r.HelmRelease.Error != "" && deploymentExists {
		if existing, err := i.Kube.InspectAgentInstall(ctx, opts.Namespace, opts.ReleaseName, CredentialsSecretName); err == nil {
			switch {
			case existing.ArgoCDInstance != "":
				r.ManagedBy = "argocd:" + existing.ArgoCDInstance
			case existing.HelmRelease != "" && existing.HelmRelease != opts.ReleaseName:
				r.ManagedBy = "helm:" + existing.HelmRelease
			}
		}
	}

	r.Pods.Source = SourceKube
	if pods, err := i.Kube.GetPodStatus(ctx, opts.Namespace, "app.kubernetes.io/name=incidentflow-k8s-agent"); err != nil {
		r.Pods.Error = err.Error()
	} else {
		r.Pods.Data = pods
		r.Pods.OK = len(pods) > 0
		for _, p := range pods {
			if !p.Ready {
				r.Pods.OK = false
			}
		}
	}

	r.Warnings.Source = SourceKube
	if events, err := i.Kube.GetEvents(ctx, opts.Namespace); err != nil {
		r.Warnings.Error = err.Error()
	} else {
		r.Warnings.Data = events
		r.Warnings.OK = len(events) == 0
	}

	r.Platform.Source = SourcePlatform
	notRegistered := false
	if st, err := i.API.GetAgentStatus(ctx, opts.ClusterName); err != nil {
		r.Platform.Error = err.Error()
		notRegistered = errors.Is(err, api.ErrClusterNotFound)
	} else {
		r.Platform.Data = st
		r.Platform.OK = st.Connected || st.Status == "online"
		if r.Platform.OK && !st.LastHeartbeat.IsZero() && time.Since(st.LastHeartbeat) > HeartbeatStaleAfter {
			r.Platform.OK = false
			r.StaleHeartbeat = true
		}
	}

	installed := r.HelmRelease.OK || r.ManagedBy != ""
	localHealthy := installed && r.Deployment.OK && r.Pods.OK
	switch {
	case r.HelmRelease.Error != "" && !deploymentExists && r.Platform.OK:
		r.ContextMismatch = true
		r.Findings = append(r.Findings, fmt.Sprintf(
			"The platform sees %q online, but context %q has no release %q in namespace %q. "+
				"The kubeconfig context is probably not this cluster — pass --kube-context.",
			opts.ClusterName, r.KubeContext, opts.ReleaseName, opts.Namespace))
	case localHealthy && !r.Platform.OK:
		r.ContextMismatch = true
		r.Findings = append(r.Findings, fmt.Sprintf(
			"The agent in context %q is running, but the platform does not see %q online. "+
				"Check --name, the gateway URL and the agent logs.",
			r.KubeContext, opts.ClusterName))
	}
	if r.ManagedBy != "" {
		r.Findings = append(r.Findings, fmt.Sprintf(
			"The agent in namespace %s is managed by %s, not by Helm release %q; manage it there.",
			opts.Namespace, r.ManagedBy, opts.ReleaseName))
	}
	if deploymentExists && r.Deployment.OK && len(r.Pods.Data) == 0 && r.Pods.Error == "" {
		r.Findings = append(r.Findings, fmt.Sprintf("Deployment %s/%s runs no pods (%s): it is scaled to zero.",
			opts.Namespace, opts.ReleaseName, r.Deployment.Data))
	}
	if deploymentExists && !r.Deployment.OK {
		r.Findings = append(r.Findings, fmt.Sprintf(
			"Deployment %s/%s is not ready (%s). Check the pod logs:\n    kubectl --context %s -n %s logs deploy/%s",
			opts.Namespace, opts.ReleaseName, r.Deployment.Data, r.KubeContext, opts.Namespace, opts.ReleaseName))
	}
	if r.StaleHeartbeat {
		r.Findings = append(r.Findings, fmt.Sprintf(
			"The platform still lists %q as online, but its last heartbeat was %s. The agent is not connected.",
			opts.ClusterName, output.FormatDuration(r.Platform.Data.LastHeartbeat)))
	}
	if notRegistered {
		r.Findings = append(r.Findings, fmt.Sprintf("No cluster named %q is registered in this workspace.", opts.ClusterName))
	}
	if !r.Warnings.OK && r.Warnings.Error == "" {
		r.Findings = append(r.Findings, fmt.Sprintf("%d warning event(s) in namespace %s.", len(r.Warnings.Data), opts.Namespace))
	}

	r.Healthy = localHealthy && r.Platform.OK

	output.Event(output.LevelInfo, "cluster_diagnosed", output.Fields{
		"cluster_name": r.ClusterName, "kube_context": r.KubeContext, "healthy": r.Healthy,
		"context_mismatch": r.ContextMismatch, "findings": r.Findings,
	})
	return r, nil
}

// Print writes the human-readable report to stdout.
func (r *DiagnosticsReport) Print() {
	w := output.Out()
	mark := func(ok bool, errMsg string) string {
		switch {
		case errMsg != "":
			return "✗"
		case ok:
			return "✓"
		default:
			return "!"
		}
	}

	fmt.Fprintf(w, "Diagnostics: %s\n", r.ClusterName)
	fmt.Fprintf(w, "  Kubernetes context: %s", r.KubeContext)
	if r.Server != "" {
		fmt.Fprintf(w, " (%s)", r.Server)
	}
	fmt.Fprintf(w, "\n  Namespace: %s   Release: %s\n\n", r.Namespace, r.Release)

	if r.ManagedBy != "" {
		fmt.Fprintf(w, "%s Helm release              [%s]\n", mark(true, ""), r.HelmRelease.Source)
		fmt.Fprintf(w, "    none in this context; the Deployment is managed by %s\n", r.ManagedBy)
	} else {
		fmt.Fprintf(w, "%s Helm release              [%s]\n", mark(r.HelmRelease.OK, r.HelmRelease.Error), r.HelmRelease.Source)
	}
	if r.ManagedBy != "" {
		// already explained above
	} else if r.HelmRelease.Error != "" {
		fmt.Fprintf(w, "    %s\n", r.HelmRelease.Error)
	} else if rs := r.HelmRelease.Data; rs != nil {
		fmt.Fprintf(w, "    %s  %s  rev %d  %s %s\n", rs.Name, rs.Status, rs.Revision, rs.Chart, rs.ChartVersion)
	}

	fmt.Fprintf(w, "%s Deployment                [%s]\n", mark(r.Deployment.OK, r.Deployment.Error), r.Deployment.Source)
	if r.Deployment.Error != "" {
		fmt.Fprintf(w, "    %s\n", r.Deployment.Error)
	} else {
		fmt.Fprintf(w, "    %s\n", r.Deployment.Data)
	}

	fmt.Fprintf(w, "%s Pods                      [%s]\n", mark(r.Pods.OK, r.Pods.Error), r.Pods.Source)
	switch {
	case r.Pods.Error != "":
		fmt.Fprintf(w, "    %s\n", r.Pods.Error)
	case len(r.Pods.Data) == 0:
		fmt.Fprintln(w, "    no pods found")
	default:
		for _, p := range r.Pods.Data {
			line := fmt.Sprintf("    %s  %s  ready=%t  restarts=%d", p.Name, p.Phase, p.Ready, p.Restarts)
			if p.Reason != "" {
				line += "  " + p.Reason
			}
			fmt.Fprintln(w, line)
		}
	}

	fmt.Fprintf(w, "%s Warning events            [%s]\n", mark(r.Warnings.OK, r.Warnings.Error), r.Warnings.Source)
	switch {
	case r.Warnings.Error != "":
		fmt.Fprintf(w, "    %s\n", r.Warnings.Error)
	case len(r.Warnings.Data) == 0:
		fmt.Fprintln(w, "    no warnings")
	default:
		for _, e := range r.Warnings.Data {
			fmt.Fprintf(w, "    [%s] %s: %s\n", e.Reason, e.Object, e.Message)
		}
	}

	fmt.Fprintf(w, "%s Platform status           [%s]\n", mark(r.Platform.OK, r.Platform.Error), r.Platform.Source)
	if r.Platform.Error != "" {
		fmt.Fprintf(w, "    %s\n", r.Platform.Error)
	} else if st := r.Platform.Data; st != nil {
		fmt.Fprintf(w, "    Status: %s", orDash(st.Status))
		if !st.LastHeartbeat.IsZero() {
			fmt.Fprintf(w, "   Last heartbeat: %s", output.FormatDuration(st.LastHeartbeat))
		}
		fmt.Fprintf(w, "   Agent version: %s\n", orDash(st.AgentVersion))
		if r.StaleHeartbeat {
			fmt.Fprintln(w, "    heartbeat is stale: the agent is not connected")
		}
	}

	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "\nFindings:")
		for _, f := range r.Findings {
			fmt.Fprintf(w, "  - %s\n", f)
		}
	}
	fmt.Fprintf(w, "\nHealthy: %t\n", r.Healthy)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
