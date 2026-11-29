package kube

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

type Client struct {
	clientset   *kubernetes.Clientset
	contextName string
	server      string
}

// NewClient builds a client for the given kubeconfig context.
// An empty contextName means the kubeconfig's current-context.
// The client always reports the context it actually uses (ContextName),
// so callers never have to read kubeconfig again and risk a mismatch.
func NewClient(contextName string) (*Client, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{CurrentContext: contextName}
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)

	raw, err := loader.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}

	name := contextName
	if name == "" {
		name = raw.CurrentContext
	}
	if name == "" {
		return nil, fmt.Errorf(
			"no Kubernetes context found.\n\nRun:\n  kubectl config get-contexts\n  kubectl config use-context <context>\n\nor pass --context <name>",
		)
	}
	kctx, ok := raw.Contexts[name]
	if !ok {
		return nil, fmt.Errorf(
			"Kubernetes context %q not found in kubeconfig.\n\nRun:\n  kubectl config get-contexts", name,
		)
	}

	cfg, err := loader.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("building client for context %q: %w", name, err)
	}

	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating kube client: %w", err)
	}

	server := cfg.Host
	if cl, ok := raw.Clusters[kctx.Cluster]; ok && cl.Server != "" {
		server = cl.Server
	}

	return &Client{clientset: cs, contextName: name, server: server}, nil
}

// ContextName is the kubeconfig context this client talks to.
func (c *Client) ContextName() string { return c.contextName }

// Server is the API server URL of that context.
func (c *Client) Server() string { return c.server }

func (c *Client) Ping(ctx context.Context) error {
	_, err := c.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil {
		return fmt.Errorf("Kubernetes API unreachable (context %s): %w", c.contextName, err)
	}
	return nil
}

func (c *Client) Clientset() *kubernetes.Clientset {
	return c.clientset
}
