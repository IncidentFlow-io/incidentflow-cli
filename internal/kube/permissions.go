package kube

import (
	"context"
	"fmt"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Permission struct {
	Verb      string
	Resource  string
	Group     string
	Namespace string // empty for cluster-scoped resources
}

// RequiredPermissions lists what installing the agent chart needs: the agent
// namespace with its workload and credentials Secret, and a read-only Role
// with its RoleBinding in every allowlisted namespace.
func RequiredPermissions(agentNamespace string, allowlist []string) []Permission {
	perms := []Permission{
		{Verb: "create", Resource: "namespaces"},
		{Verb: "create", Resource: "deployments", Group: "apps", Namespace: agentNamespace},
		{Verb: "patch", Resource: "deployments", Group: "apps", Namespace: agentNamespace},
		{Verb: "create", Resource: "secrets", Namespace: agentNamespace},
		{Verb: "update", Resource: "secrets", Namespace: agentNamespace},
		{Verb: "create", Resource: "serviceaccounts", Namespace: agentNamespace},
		{Verb: "create", Resource: "configmaps", Namespace: agentNamespace},
		{Verb: "create", Resource: "networkpolicies", Group: "networking.k8s.io", Namespace: agentNamespace},
		{Verb: "create", Resource: "roles", Group: "rbac.authorization.k8s.io", Namespace: agentNamespace},
		{Verb: "create", Resource: "rolebindings", Group: "rbac.authorization.k8s.io", Namespace: agentNamespace},
	}
	for _, ns := range allowlist {
		perms = append(perms,
			Permission{Verb: "create", Resource: "roles", Group: "rbac.authorization.k8s.io", Namespace: ns},
			Permission{Verb: "create", Resource: "rolebindings", Group: "rbac.authorization.k8s.io", Namespace: ns},
		)
	}
	return perms
}

func (c *Client) CheckPermissions(ctx context.Context, perms []Permission) error {
	var missing []string

	for _, p := range perms {
		sar := &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authv1.ResourceAttributes{
					Verb:      p.Verb,
					Resource:  p.Resource,
					Group:     p.Group,
					Namespace: p.Namespace,
				},
			},
		}

		result, err := c.clientset.AuthorizationV1().SelfSubjectAccessReviews().Create(
			ctx, sar, metav1.CreateOptions{},
		)
		if err != nil {
			return fmt.Errorf("checking permissions: %w", err)
		}

		if !result.Status.Allowed {
			where := ""
			if p.Namespace != "" {
				where = " in namespace " + p.Namespace
			}
			missing = append(missing, fmt.Sprintf("  - %s %s%s", p.Verb, p.Resource, where))
		}
	}

	if len(missing) > 0 {
		return fmt.Errorf(
			"IncidentFlow could not create resources in the cluster.\n\nRequired permissions:\n%s\n"+
				"Contact your cluster administrator to grant these permissions.",
			joinLines(missing),
		)
	}

	return nil
}

func joinLines(lines []string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}
