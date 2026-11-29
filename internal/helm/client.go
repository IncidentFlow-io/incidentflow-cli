package helm

import (
	"fmt"
	"os/exec"
	"strings"
)

type Client struct {
	helmBin     string
	kubeContext string
}

// NewClient finds helm in PATH. kubeContext, when set, is passed to every
// command that talks to the cluster as --kube-context, so helm and the
// Kubernetes client always target the same cluster.
func NewClient(kubeContext string) (*Client, error) {
	bin, err := exec.LookPath("helm")
	if err != nil {
		return nil, fmt.Errorf(
			"Helm is not installed.\n\nInstall Helm 3 and run again:\n  https://helm.sh/docs/intro/install/",
		)
	}
	return &Client{helmBin: bin, kubeContext: kubeContext}, nil
}

// clusterArgs appends --kube-context when one was chosen.
func (c *Client) clusterArgs(args []string) []string {
	if c.kubeContext != "" {
		args = append(args, "--kube-context", c.kubeContext)
	}
	return args
}

func (c *Client) Version() (string, error) {
	out, err := exec.Command(c.helmBin, "version", "--short").Output()
	if err != nil {
		return "", fmt.Errorf("helm version: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}
