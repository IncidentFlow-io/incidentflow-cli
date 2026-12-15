package helm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

type InstallOptions struct {
	ReleaseName string
	ChartRef    string
	Version     string // chart version; empty or "latest" means no --version flag
	Namespace   string
	Set         map[string]string
	// SecretSet holds values that must not appear in the process list
	// (e.g. agent.registrationToken). They reach helm as a values document
	// on stdin (--values -), never as arguments, and are removed from any
	// helm output the CLI reports.
	SecretSet map[string]string
	// Values is a structured values document (lists, nested maps) passed on
	// stdin together with SecretSet, for values --set cannot express cleanly
	// such as namespaceAllowlist.
	Values  map[string]any
	Wait    bool
	Timeout string
	// ReuseValues keeps the release's current values (agent cluster name,
	// URLs, registration token) when upgrading only the chart.
	ReuseValues bool
}

func (c *Client) Upgrade(ctx context.Context, opts InstallOptions) error {
	args := []string{
		"upgrade", "--install", opts.ReleaseName, opts.ChartRef,
		"--namespace", opts.Namespace,
		"--create-namespace",
	}

	if opts.Version != "" && opts.Version != "latest" {
		args = append(args, "--version", opts.Version)
	}

	for k, v := range opts.Set {
		args = append(args, "--set", fmt.Sprintf("%s=%s", k, v))
	}

	if opts.ReuseValues {
		args = append(args, "--reuse-values")
	}

	stdin, err := opts.valuesDocument()
	if err != nil {
		return err
	}
	if stdin != nil {
		args = append(args, "--values", "-")
	}

	if opts.Wait {
		args = append(args, "--wait")
		if opts.Timeout != "" {
			args = append(args, "--timeout", opts.Timeout)
		}
	}

	cmd := exec.CommandContext(ctx, c.helmBin, c.clusterArgs(args)...)
	interruptGracefully(cmd)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("helm upgrade failed:\n%s", scrub(string(out), opts.SecretSet))
	}
	return nil
}

// interruptGracefully lets helm record the release state when the CLI is
// cancelled; killing it outright leaves the release in pending-upgrade.
func interruptGracefully(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 20 * time.Second
}

// valuesDocument merges Values and SecretSet into one JSON values document,
// or returns nil when there is nothing to pass on stdin.
func (opts InstallOptions) valuesDocument() ([]byte, error) {
	if len(opts.Values) == 0 && len(opts.SecretSet) == 0 {
		return nil, nil
	}
	doc := map[string]any{}
	for k, v := range opts.Values {
		doc[k] = v
	}
	mergeValues(doc, nestValues(opts.SecretSet))
	return json.Marshal(doc)
}

func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeValues(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

// nestValues turns {"a.b": v} into {"a": {"b": v}} for a values document.
func nestValues(flat map[string]string) map[string]any {
	root := map[string]any{}
	for key, v := range flat {
		parts := strings.Split(key, ".")
		m := root
		for _, p := range parts[:len(parts)-1] {
			next, ok := m[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				m[p] = next
			}
			m = next
		}
		m[parts[len(parts)-1]] = v
	}
	return root
}

// scrub removes secret values from helm output before it is reported.
func scrub(out string, secrets map[string]string) string {
	for _, v := range secrets {
		if v != "" {
			out = strings.ReplaceAll(out, v, "[REDACTED]")
		}
	}
	return out
}

func (c *Client) Uninstall(ctx context.Context, releaseName, namespace string) error {
	cmd := exec.CommandContext(ctx, c.helmBin, c.clusterArgs([]string{
		"uninstall", releaseName, "--namespace", namespace,
	})...)
	interruptGracefully(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("helm uninstall failed:\n%s", string(out))
	}
	return nil
}

type ReleaseStatus struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	Status       string `json:"status"`
	Chart        string `json:"chart,omitempty"`
	ChartVersion string `json:"chart_version,omitempty"`
	AppVersion   string `json:"app_version,omitempty"`
	Revision     int    `json:"revision"`
}

func (c *Client) Status(ctx context.Context, releaseName, namespace string) (*ReleaseStatus, error) {
	cmd := exec.CommandContext(ctx, c.helmBin, c.clusterArgs([]string{
		"status", releaseName, "--namespace", namespace, "--output", "json",
	})...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm release %q not found in namespace %q", releaseName, namespace)
	}

	var raw struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Version   int    `json:"version"`
		Info      struct {
			Status string `json:"status"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parsing helm status: %w", err)
	}

	rs := &ReleaseStatus{Name: releaseName, Namespace: namespace, Status: raw.Info.Status, Revision: raw.Version}
	// `helm status` does not print the chart. `get metadata` needs Helm 3.13;
	// with an older Helm the version stays unknown, which is not an error.
	out, err = exec.CommandContext(ctx, c.helmBin, c.clusterArgs([]string{
		"get", "metadata", releaseName, "--namespace", namespace, "--output", "json",
	})...).Output()
	var meta struct {
		Chart      string `json:"chart"`
		Version    string `json:"version"`
		AppVersion string `json:"appVersion"`
	}
	if err == nil && json.Unmarshal(out, &meta) == nil {
		rs.Chart, rs.ChartVersion, rs.AppVersion = meta.Chart, meta.Version, meta.AppVersion
	}
	return rs, nil
}
