package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/config"
	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/install"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// platformStatus is the JSON of `status`.
type platformStatus struct {
	CLIVersion    string         `json:"cli_version"`
	Profile       string         `json:"profile"`
	Environment   string         `json:"environment"`
	APIURL        string         `json:"api_url"`
	APIReachable  bool           `json:"api_reachable"`
	LatencyMS     int64          `json:"latency_ms"`
	Authenticated bool           `json:"authenticated"`
	Identity      *identityBrief `json:"identity"`
}

type identityBrief struct {
	AuthType  string   `json:"auth_type"`
	Email     string   `json:"email"`
	Workspace string   `json:"workspace"`
	Role      string   `json:"role"`
	Scopes    []string `json:"scopes"` // null for a browser login: not limited by scopes
}

func briefIdentity(id *api.Identity, cfg *config.Config) *identityBrief {
	b := &identityBrief{AuthType: id.AuthType, Email: id.User.Email, Workspace: cfg.Workspace, Role: id.Role, Scopes: id.Scopes}
	if id.Workspace != nil {
		b.Workspace = id.Workspace.Slug
	}
	return b
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the connection, account and workspace in use",
	Long: `Show the connection, account and workspace in use. Makes one request.

Exits non-zero when the API cannot be reached or rejects the credentials; with
--output json the status document is printed in that case too.`,
	Args: exactArgs(),
	RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		st := platformStatus{CLIVersion: rootCmd.Version, Profile: cfg.Profile(), Environment: cfg.Env, APIURL: cfg.APIURL}
		failure := func() error {
			if err := cfg.RequireAuth(); err != nil {
				return err
			}
			client, err := api.NewClientFromConfig(cfg)
			if err != nil {
				return err
			}
			start := time.Now()
			id, err := client.Identity(cmd.Context())
			st.LatencyMS = time.Since(start).Milliseconds()
			var apiErr *api.APIError
			st.APIReachable = err == nil || errors.As(err, &apiErr)
			if err != nil {
				return err
			}
			st.Authenticated, st.Identity = true, briefIdentity(id, cfg)
			return nil
		}()
		if errs.KindOf(failure) == errs.Interrupted && failure != nil {
			return failure
		}
		if output.IsJSON() {
			if err := output.JSON(st); err != nil {
				return err
			}
			return failure
		}
		connection := "not checked"
		switch {
		case st.APIReachable:
			connection = fmt.Sprintf("reachable (%d ms)", st.LatencyMS)
		case st.LatencyMS > 0 || failure != nil && errs.KindOf(failure) != errs.Unauthenticated && errs.KindOf(failure) != errs.InvalidArgument:
			connection = "unreachable"
		}
		pairs := []output.Pair{{Label: "Profile", Value: st.Profile}, {Label: "Environment", Value: st.Environment},
			{Label: "API", Value: st.APIURL + ", " + connection}}
		if id := st.Identity; id != nil {
			scopes := "all that the role allows"
			if id.Scopes != nil {
				scopes = cmpOr(strings.Join(id.Scopes, ", "), "none")
			}
			pairs = append(pairs, output.Pair{Label: "Account", Value: id.Email}, output.Pair{Label: "Workspace", Value: id.Workspace},
				output.Pair{Label: "Role", Value: id.Role}, output.Pair{Label: "Login", Value: strings.ReplaceAll(id.AuthType, "_", " ")},
				output.Pair{Label: "Scopes", Value: scopes})
		}
		output.Pairs(append(pairs, output.Pair{Label: "CLI", Value: st.CLIVersion})...)
		return failure
	},
}

// ── doctor ───────────────────────────────────────────────────────────────────

type checkStatus string

const (
	checkOK          checkStatus = "ok"
	checkWarning     checkStatus = "warning"
	checkFailed      checkStatus = "failed"
	checkSkipped     checkStatus = "skipped"     // does not apply, or could not run because of another check
	checkUnavailable checkStatus = "unavailable" // an optional dependency is not there
)

type doctorCheck struct {
	Name       string      `json:"name"`
	Group      string      `json:"group"`
	Required   bool        `json:"required"`
	Status     checkStatus `json:"status"`
	Message    string      `json:"message,omitempty"`
	DurationMS int64       `json:"duration_ms"`
}

type doctorReport struct {
	// Status is ok, degraded (something optional is wrong) or failed.
	Status  string        `json:"status"`
	Profile string        `json:"profile"`
	Checks  []doctorCheck `json:"checks"`
}

const doctorTimeout = 30 * time.Second

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Diagnose configuration and connectivity",
	Long: `Diagnose configuration and connectivity. Only reads, never repairs.

By default checks the CLI configuration, the platform and the integrations.
Kubernetes is checked only with --cluster: nothing else needs a kubeconfig or
Helm. Exits 12 when a required check fails. Problems of optional parts, such
as an integration, give the status "degraded" and exit 0.`,
	Example: `  incidentflow doctor
  incidentflow doctor --cluster prod-eks --kube-context prod`,
	Args: exactArgs(),
	RunE: runDoctor,
}

func init() {
	annotate(statusCmd, effectAnnotation, effectRead)
	annotate(statusCmd, operationAnnotation, "getIdentity")
	annotate(statusCmd, outputAnnotation, "cli_version,profile,environment,api_url,api_reachable,latency_ms,authenticated,identity")
	annotate(doctorCmd, effectAnnotation, effectRead)
	annotate(doctorCmd, outputAnnotation, "status,profile,checks")
	f := doctorCmd.Flags()
	f.Bool("local", false, "Check only the configuration on this computer")
	f.Bool("platform", false, "Check only the API, login and integrations")
	f.String("cluster", "", "Check the agent of this cluster as well")
	addKubeContextFlag(doctorCmd)
	f.String("namespace", config.DefaultNamespace, "Agent namespace, with --cluster")
	f.String("release", config.DefaultRelease, "Agent Helm release, with --cluster")
	doctorCmd.MarkFlagsMutuallyExclusive("local", "platform")
	doctorCmd.MarkFlagsMutuallyExclusive("local", "cluster")
}

func runDoctor(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	local, _ := f.GetBool("local")
	platform, _ := f.GetBool("platform")
	cluster, _ := f.GetString("cluster")
	if f.Changed("cluster") && cluster == "" {
		return errs.Usage("--cluster must not be empty")
	}
	ctx := cmd.Context()
	if !f.Changed("timeout") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, doctorTimeout)
		defer cancel()
	}

	d := &doctor{}
	profile, _, _ := config.ActiveProfile()
	cfg, err := config.Load()
	if !platform {
		d.add(newCheck("configuration", "local", true, err, "profile "+profile))
	}
	var authErr error
	if err == nil {
		authErr = cfg.RequireAuth()
		if authErr == nil {
			authErr = cfg.CheckTokenBinding()
		}
		if !platform {
			d.add(newCheck("credentials", "local", true, authErr, "stored for "+cfg.APIURL))
		}
	}
	if !local {
		if err != nil || authErr != nil {
			why := "needs working credentials"
			d.add(doctorCheck{Name: "api", Group: "platform", Required: true, Status: checkSkipped, Message: why},
				doctorCheck{Name: "integrations", Group: "platform", Status: checkSkipped, Message: why})
			if platform && authErr != nil {
				d.add(newCheck("credentials", "local", true, authErr, ""))
			}
		} else {
			client, err := api.NewClientFromConfig(cfg)
			if err != nil {
				return err
			}
			tasks := []func() []doctorCheck{
				func() []doctorCheck { return checkPlatform(ctx, client) },
				func() []doctorCheck { return checkIntegrations(ctx, client) },
			}
			if cluster != "" {
				ns, _ := f.GetString("namespace")
				release, _ := f.GetString("release")
				kubeContext := kubeContextFlag(cmd)
				tasks = append(tasks, func() []doctorCheck {
					return checkCluster(ctx, cfg, kubeContext, install.DiagnosticsOptions{ClusterName: cluster, Namespace: ns, ReleaseName: release})
				})
			}
			d.run(tasks)
		}
	}
	if errors.Is(cmd.Context().Err(), context.Canceled) {
		return context.Canceled
	}

	report := doctorReport{Status: "ok", Profile: profile, Checks: d.checks}
	for _, c := range d.checks {
		switch {
		case c.Status == checkFailed && c.Required:
			report.Status = "failed"
		case report.Status == "ok" && (c.Status == checkFailed || c.Status == checkWarning || c.Status == checkUnavailable):
			report.Status = "degraded"
		}
	}
	if output.IsJSON() {
		if err := output.JSON(report); err != nil {
			return err
		}
	} else {
		rows := [][]string{}
		for _, c := range d.checks {
			rows = append(rows, []string{string(c.Status), c.Group, c.Name, c.Message})
		}
		if err := output.Table([]string{"STATUS", "GROUP", "CHECK", "DETAILS"}, rows); err != nil {
			return err
		}
	}
	if report.Status == "failed" {
		return errs.New(errs.Unhealthy, "doctor_failed", "a required check failed")
	}
	return nil
}

type doctor struct{ checks []doctorCheck }

func (d *doctor) add(c ...doctorCheck) { d.checks = append(d.checks, c...) }

// run executes independent groups of checks at the same time (there are at
// most three) and keeps their order in the report.
func (d *doctor) run(tasks []func() []doctorCheck) {
	results := make([][]doctorCheck, len(tasks))
	var wg sync.WaitGroup
	for i, task := range tasks {
		wg.Go(func() { results[i] = task() })
	}
	wg.Wait()
	for _, r := range results {
		d.add(r...)
	}
}

func newCheck(name, group string, required bool, err error, ok string) doctorCheck {
	c := doctorCheck{Name: name, Group: group, Required: required, Status: checkOK, Message: ok}
	if err != nil {
		c.Status, c.Message = checkFailed, oneLine(err)
	}
	return c
}

func oneLine(err error) string { return output.RedactSecrets(output.Line(err.Error())) }

func checkPlatform(ctx context.Context, client *api.Client) []doctorCheck {
	start := time.Now()
	resp, err := client.Get(ctx, "/api/v1/me", nil)
	ms := time.Since(start).Milliseconds()
	connectivity := doctorCheck{Name: "api", Group: "platform", Required: true, Status: checkOK, Message: "reachable", DurationMS: ms}
	auth := doctorCheck{Name: "authentication", Group: "platform", Required: true, Status: checkOK, DurationMS: ms}
	contract := doctorCheck{Name: "api_version", Group: "platform", Status: checkOK, Message: "supports Public API " + openapi.Version()}
	var apiErr *api.APIError
	switch {
	case err == nil:
		var id api.Identity
		if json.Unmarshal(resp.Body, &id) == nil {
			auth.Message = joinNonEmpty(", ", strings.ReplaceAll(id.AuthType, "_", " "), id.User.Email, id.Role)
		}
	case !errors.As(err, &apiErr):
		connectivity.Status, connectivity.Message = checkFailed, oneLine(err)
		auth.Status, auth.Message = checkSkipped, "the API is unreachable"
		contract.Status, contract.Message = checkSkipped, "the API is unreachable"
	case apiErr.StatusCode == http.StatusNotFound:
		contract.Status = checkWarning
		contract.Message = "the server is older than this CLI; new commands and filters may be refused"
		if _, err := client.WhoAmI(ctx); err != nil {
			auth.Status, auth.Message = checkWarning, "an older server cannot confirm an API key"
		}
	case apiErr.StatusCode >= 500:
		connectivity.Status, connectivity.Message = checkFailed, oneLine(err)
		auth.Status = checkSkipped
		contract.Status = checkSkipped
	default:
		auth.Status, auth.Message = checkFailed, oneLine(err)
	}
	return []doctorCheck{connectivity, auth, contract}
}

func checkIntegrations(ctx context.Context, client *api.Client) []doctorCheck {
	start := time.Now()
	resp, err := client.Get(ctx, openapi.MustFind("getIntegrationStatus").Path, nil)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		c := doctorCheck{Name: "integrations", Group: "integrations", Status: checkUnavailable, Message: oneLine(err), DurationMS: ms}
		switch errs.KindOf(err) {
		case errs.PermissionDenied:
			c.Status, c.Message = checkSkipped, "the API key has no integrations:read scope"
		case errs.Unauthenticated:
			c.Status, c.Message = checkSkipped, "not authenticated"
		case errs.NotFound:
			c.Status, c.Message = checkSkipped, "the server does not report integrations"
		}
		return []doctorCheck{c}
	}
	var body struct {
		Items []struct {
			Name      string  `json:"name"`
			Connected bool    `json:"connected"`
			Status    string  `json:"status"`
			Detail    *string `json:"detail"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return []doctorCheck{{Name: "integrations", Group: "integrations", Status: checkUnavailable, Message: "unexpected response", DurationMS: ms}}
	}
	out := []doctorCheck{}
	for _, it := range body.Items {
		c := doctorCheck{Name: output.Line(it.Name), Group: "integrations", Status: checkOK, Message: output.Line(it.Status), DurationMS: ms}
		if it.Detail != nil {
			c.Message += ": " + output.Line(*it.Detail)
		}
		switch {
		case it.Connected:
		case (it.Status == "not_connected" || it.Status == "disconnected") && it.Detail == nil:
			c.Status = checkSkipped
		default:
			c.Status = checkUnavailable
		}
		out = append(out, c)
	}
	return out
}

func checkCluster(ctx context.Context, cfg *config.Config, kubeContext string, opts install.DiagnosticsOptions) []doctorCheck {
	start := time.Now()
	one := func(err error) []doctorCheck {
		return []doctorCheck{{Name: "kubernetes_context", Group: "cluster", Required: true, Status: checkFailed, Message: oneLine(err),
			DurationMS: time.Since(start).Milliseconds()}}
	}
	inst, err := newInstaller(cfg, kubeContext)
	if err != nil {
		return one(err)
	}
	if err := inst.Kube.Ping(ctx); err != nil {
		return one(err)
	}
	r, err := inst.Diagnose(ctx, opts)
	if err != nil {
		return one(err)
	}
	ms := time.Since(start).Milliseconds()
	check := func(name string, ok bool, message string) doctorCheck {
		c := doctorCheck{Name: name, Group: "cluster", Required: true, Status: checkOK, Message: output.Line(message), DurationMS: ms}
		if !ok {
			c.Status = checkFailed
		}
		return c
	}
	helm := check("helm_release", r.HelmRelease.OK || r.ManagedBy != "", cmpOr(r.HelmRelease.Error, opts.ReleaseName))
	if r.ManagedBy != "" {
		helm.Message = "managed by " + r.ManagedBy
	}
	checks := []doctorCheck{
		check("kubernetes_context", true, r.KubeContext),
		helm,
		check("agent_deployment", r.Deployment.OK, cmpOr(r.Deployment.Error, r.Deployment.Data)),
		check("agent_pods", r.Pods.OK, cmpOr(r.Pods.Error, fmt.Sprintf("%d found", len(r.Pods.Data)))),
		check("agent_heartbeat", r.Platform.OK, cmpOr(r.Platform.Error, map[bool]string{true: "stale", false: "seen by the platform"}[r.StaleHeartbeat])),
	}
	if !r.Platform.OK && r.Platform.Error == "" && !r.StaleHeartbeat {
		checks[4].Message = "the platform does not see the agent online"
	}
	if !r.Warnings.OK {
		checks = append(checks, doctorCheck{Name: "warning_events", Group: "cluster", Status: checkWarning,
			Message: cmpOr(output.Line(r.Warnings.Error), fmt.Sprintf("%d in namespace %s", len(r.Warnings.Data), r.Namespace)), DurationMS: ms})
	}
	return checks
}
