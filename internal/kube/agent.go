package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Keys of the agent credentials Secret, as read by incidentflow-k8s-agent.
const (
	AgentIDKey    = "agent_id"
	AgentTokenKey = "agent_token"
)

// ExistingInstall describes what is already in the target namespace, so the
// plan can say "update" instead of "create" and refuse to fight another owner.
type ExistingInstall struct {
	NamespaceExists  bool   `json:"namespace_exists"`
	DeploymentExists bool   `json:"deployment_exists"`
	HelmRelease      string `json:"helm_release,omitempty"`    // meta.helm.sh/release-name on the Deployment
	ArgoCDInstance   string `json:"argocd_instance,omitempty"` // argocd.argoproj.io/instance label
	HasCredentials   bool   `json:"has_credentials"`
}

// ManagedByOtherTool reports whether the Deployment exists but is not owned by
// the given Helm release (for example an Argo CD application renders the chart
// without a Helm release, or a different release name owns it).
func (e ExistingInstall) ManagedByOtherTool(release string) bool {
	if !e.DeploymentExists {
		return false
	}
	return e.ArgoCDInstance != "" || e.HelmRelease != release
}

// InspectAgentInstall reads the namespace, Deployment and credentials Secret.
func (c *Client) InspectAgentInstall(ctx context.Context, namespace, deployment, credentialsSecret string) (ExistingInstall, error) {
	var out ExistingInstall
	if _, err := c.clientset.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return out, nil
		}
		return out, err
	}
	out.NamespaceExists = true

	d, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
	switch {
	case err == nil:
		out.DeploymentExists = true
		out.HelmRelease = d.Annotations["meta.helm.sh/release-name"]
		out.ArgoCDInstance = d.Labels["argocd.argoproj.io/instance"]
	case !apierrors.IsNotFound(err):
		return out, err
	}

	_, token, err := c.AgentCredentials(ctx, namespace, credentialsSecret)
	if err != nil {
		return out, err
	}
	out.HasCredentials = token != ""
	return out, nil
}

// AgentCredentials returns the agent identity stored in the credentials Secret.
// A missing Secret is not an error: both values are empty.
func (c *Client) AgentCredentials(ctx context.Context, namespace, name string) (agentID, token string, err error) {
	s, err := c.clientset.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reading Secret %s/%s: %w", namespace, name, err)
	}
	return string(s.Data[AgentIDKey]), string(s.Data[AgentTokenKey]), nil
}

// WriteAgentCredentials stores agent_id and agent_token in the credentials
// Secret. The chart renders that Secret without data, so Helm upgrades keep
// what is written here. Only the two keys are touched.
func (c *Client) WriteAgentCredentials(ctx context.Context, namespace, name, agentID, token string) error {
	secrets := c.clientset.CoreV1().Secrets(namespace)
	s, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{AgentIDKey: []byte(agentID), AgentTokenKey: []byte(token)},
		}, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("creating Secret %s/%s: %w", namespace, name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading Secret %s/%s: %w", namespace, name, err)
	}
	if s.Data == nil {
		s.Data = map[string][]byte{}
	}
	s.Data[AgentIDKey] = []byte(agentID)
	s.Data[AgentTokenKey] = []byte(token)
	if _, err := secrets.Update(ctx, s, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("writing Secret %s/%s: %w", namespace, name, err)
	}
	return nil
}

// RestartDeployment triggers a rollout like `kubectl rollout restart`, so a
// pod that started before its credentials existed picks them up at once.
func (c *Client) RestartDeployment(ctx context.Context, namespace, name string) error {
	patch, err := json.Marshal(map[string]any{
		"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
			"annotations": map[string]string{
				"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339),
			},
		}}},
	})
	if err != nil {
		return err
	}
	_, err = c.clientset.AppsV1().Deployments(namespace).Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("restarting deployment %s/%s: %w", namespace, name, err)
	}
	return nil
}

// KubernetesAPI is how pods reach the API server: the addresses and TCP ports
// the agent NetworkPolicy has to allow.
type KubernetesAPI struct {
	CIDRs []string
	Ports []int
}

// DefaultKubernetesAPIPorts is used when the API server endpoints cannot be
// read: 443 for the kubernetes Service and managed control planes, 6443 for
// kubeadm, k3s, kind, RKE2 and Talos.
var DefaultKubernetesAPIPorts = []int{443, 6443}

// KubernetesAPI returns /32 (or /128) blocks and ports for the in-cluster API:
// the ClusterIP and port of default/kubernetes, plus the API server endpoint
// addresses and ports behind it. The agent NetworkPolicy must allow both,
// because most CNIs apply policy after kube-proxy rewrites the ClusterIP:443
// to the endpoint, which listens on 6443 on many clusters.
func (c *Client) KubernetesAPI(ctx context.Context) (KubernetesAPI, error) {
	cidrs := map[string]struct{}{}
	ports := map[int]struct{}{}
	svc, err := c.clientset.CoreV1().Services("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		return KubernetesAPI{}, fmt.Errorf("reading service default/kubernetes: %w", err)
	}
	for _, ip := range svc.Spec.ClusterIPs {
		addHostCIDR(cidrs, ip)
	}
	for _, p := range svc.Spec.Ports {
		if p.Protocol == "" || p.Protocol == corev1.ProtocolTCP {
			ports[int(p.Port)] = struct{}{}
		}
	}

	slices, err := c.clientset.DiscoveryV1().EndpointSlices("default").List(ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=kubernetes",
	})
	endpointPorts := 0
	if err == nil {
		for _, sl := range slices.Items {
			for _, ep := range sl.Endpoints {
				for _, a := range ep.Addresses {
					addHostCIDR(cidrs, a)
				}
			}
			for _, p := range sl.Ports {
				if p.Port != nil && (p.Protocol == nil || *p.Protocol == corev1.ProtocolTCP) {
					ports[int(*p.Port)] = struct{}{}
					endpointPorts++
				}
			}
		}
	}
	// Without the endpoint port, allow the usual ones rather than guess wrong:
	// a missing port makes the agent time out on every API call.
	if endpointPorts == 0 {
		for _, p := range DefaultKubernetesAPIPorts {
			ports[p] = struct{}{}
		}
	}

	out := KubernetesAPI{CIDRs: sortedKeys(cidrs)}
	for p := range ports {
		out.Ports = append(out.Ports, p)
	}
	sort.Ints(out.Ports)
	return out, nil
}

// HostCIDRs resolves host to /32 or /128 blocks.
func HostCIDRs(ctx context.Context, host string) ([]string, error) {
	set := map[string]struct{}{}
	if ip := net.ParseIP(host); ip != nil {
		addHostCIDR(set, host)
		return sortedKeys(set), nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", host, err)
	}
	for _, ip := range ips {
		addHostCIDR(set, ip.String())
	}
	return sortedKeys(set), nil
}

func addHostCIDR(set map[string]struct{}, raw string) {
	ip := net.ParseIP(raw)
	if ip == nil {
		return
	}
	if ip.To4() != nil {
		set[ip.String()+"/32"] = struct{}{}
		return
	}
	set[ip.String()+"/128"] = struct{}{}
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
