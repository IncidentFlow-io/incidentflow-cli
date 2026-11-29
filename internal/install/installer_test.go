package install

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/api"
	"github.com/incidentflow/incidentflow-cli/internal/helm"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
	"github.com/incidentflow/incidentflow-cli/internal/output"
)

// ── fakes ────────────────────────────────────────────────────────────────────

type fakeAPI struct {
	tokenCalled bool
	tokenErr    error
	token       *api.CreateTokenResponse
	statusCalls int
	status      *api.AgentStatus
	statusErr   error
	revoked     []string
}

func (f *fakeAPI) CreateRegistrationToken(_ context.Context, _ api.CreateTokenRequest) (*api.CreateTokenResponse, error) {
	f.tokenCalled = true
	if f.tokenErr != nil {
		return nil, f.tokenErr
	}
	if f.token != nil {
		return f.token, nil
	}
	return &api.CreateTokenResponse{
		RegistrationToken: "tok-secret",
		TokenItem:         api.TokenItem{ID: "tok-id"},
	}, nil
}

func (f *fakeAPI) RevokeRegistrationToken(_ context.Context, id string) error {
	f.revoked = append(f.revoked, id)
	return nil
}

func (f *fakeAPI) GetAgentStatus(_ context.Context, _ string) (*api.AgentStatus, error) {
	f.statusCalls++
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if f.status != nil {
		return f.status, nil
	}
	return &api.AgentStatus{
		ClusterID:     "cl_123",
		ClusterName:   "test",
		Status:        "online",
		Connected:     true,
		LastHeartbeat: time.Now(),
	}, nil
}

type fakeKube struct {
	pingErr        error
	permissionsErr error
	waitErr        error
	contextName    string
	pods           []kube.PodInfo
}

func (f *fakeKube) ContextName() string {
	if f.contextName == "" {
		return "test-context"
	}
	return f.contextName
}
func (f *fakeKube) Server() string { return "https://k8s.example.test" }

func (f *fakeKube) Ping(_ context.Context) error             { return f.pingErr }
func (f *fakeKube) CheckPermissions(_ context.Context) error { return f.permissionsErr }
func (f *fakeKube) WaitForDeployment(_ context.Context, _, _ string, _ time.Duration) error {
	return f.waitErr
}
func (f *fakeKube) GetDeploymentStatus(_ context.Context, _, _ string) (string, error) {
	return "available", nil
}
func (f *fakeKube) GetPodStatus(_ context.Context, _, _ string) ([]kube.PodInfo, error) {
	return f.pods, nil
}
func (f *fakeKube) GetEvents(_ context.Context, _ string) ([]kube.EventInfo, error) { return nil, nil }

type fakeHelm struct {
	versionErr   error
	showChartErr error
	upgradeErr   error
	diffOut      string
	diffErr      error
	hasDiff      bool
	statusErr    error
	upgrades     []helm.InstallOptions
}

func (f *fakeHelm) Version() (string, error) {
	if f.versionErr != nil {
		return "", f.versionErr
	}
	return "v3.99.0", nil
}
func (f *fakeHelm) ShowChart(_ context.Context, _, _ string) error { return f.showChartErr }
func (f *fakeHelm) HasDiffPlugin() bool                            { return f.hasDiff }
func (f *fakeHelm) Diff(_ context.Context, _ helm.InstallOptions) (string, error) {
	return f.diffOut, f.diffErr
}
func (f *fakeHelm) Upgrade(_ context.Context, opts helm.InstallOptions) error {
	f.upgrades = append(f.upgrades, opts)
	return f.upgradeErr
}
func (f *fakeHelm) Uninstall(_ context.Context, _, _ string) error { return nil }
func (f *fakeHelm) Status(_ context.Context, _, _ string) (*helm.ReleaseStatus, error) {
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	return &helm.ReleaseStatus{Status: "deployed"}, nil
}

func baseOpts() Options {
	return Options{
		ClusterName:    "test-cluster",
		Namespace:      "test-ns",
		PlatformURL:    "http://localhost:8000",
		GatewayURL:     "ws://localhost:8001/ws",
		ChartRef:       "oci://example.com/chart",
		ChartVersion:   "1.0.0",
		ReleaseName:    "test-release",
		TimeoutSeconds: 30,
		Yes:            true, // skip confirmation in most tests
		NoDiff:         true,
		ConfigEnv:      "local",
		ConfigAppURL:   "http://localhost:3001",
	}
}

// newTestInstaller builds an Installer from fakes; no kubeconfig is read.
func newTestInstaller(a *fakeAPI, k *fakeKube, h *fakeHelm) *Installer {
	return &Installer{API: a, Kube: k, Helm: h}
}

// ── helpers ──────────────────────────────────────────────────────────────────

func silentJSON() func() {
	output.SetJSON(true)
	return func() { output.SetJSON(false) }
}

// ── tests ────────────────────────────────────────────────────────────────────

func TestApplyDefaults(t *testing.T) {
	o := Options{ClusterName: "x"}
	o.applyDefaults()

	if o.Namespace == "" {
		t.Error("Namespace should have a default")
	}
	if o.ChartRef == "" {
		t.Error("ChartRef should have a default")
	}
	if o.ReleaseName == "" {
		t.Error("ReleaseName should have a default")
	}
	if o.TimeoutSeconds == 0 {
		t.Error("TimeoutSeconds should have a default")
	}
	if o.ChartVersion != "latest" {
		t.Errorf("ChartVersion default = %q, want %q", o.ChartVersion, "latest")
	}
	if o.DisplayName != "x" {
		t.Errorf("DisplayName should default to ClusterName, got %q", o.DisplayName)
	}
}

func TestDefaultResources(t *testing.T) {
	rs := defaultResources("my-release", "my-ns")
	if len(rs) == 0 {
		t.Fatal("expected non-empty resource list")
	}
	for _, r := range rs {
		if r.Action == "" || r.Kind == "" || r.Name == "" {
			t.Errorf("resource has empty field: %+v", r)
		}
	}
	// namespace entry must use the namespace value
	found := false
	for _, r := range rs {
		if r.Kind == "Namespace" && r.Name == "my-ns" {
			found = true
		}
	}
	if !found {
		t.Error("expected Namespace resource with name my-ns")
	}
}

func TestDryRunNeverCreatesToken(t *testing.T) {
	defer silentJSON()()

	fAPI := &fakeAPI{}
	installer := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{})
	opts := baseOpts()
	opts.DryRun = true

	ctx := context.Background()
	_, err := installer.InstallCluster(ctx, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if fAPI.tokenCalled {
		t.Error("dry-run must NOT call CreateRegistrationToken")
	}
}

func TestCancelledNeverCreatesToken(t *testing.T) {
	fAPI := &fakeAPI{}
	installer := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{})
	installer.Stdin = strings.NewReader("n\n") // user answers No

	opts := baseOpts()
	opts.Yes = false // enable prompt

	ctx := context.Background()
	_, err := installer.InstallCluster(ctx, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if fAPI.tokenCalled {
		t.Error("cancelled install must NOT call CreateRegistrationToken")
	}
}

func TestConfirmYesCreatesToken(t *testing.T) {
	fAPI := &fakeAPI{}
	installer := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{})
	installer.Stdin = strings.NewReader("y\n")

	opts := baseOpts()
	opts.Yes = false // enable prompt

	ctx := context.Background()
	result, err := installer.InstallCluster(ctx, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !fAPI.tokenCalled {
		t.Error("confirmed install MUST call CreateRegistrationToken")
	}
	if result == nil {
		t.Error("expected non-nil result after successful install")
	}
}

func TestHelmPreflightErrorStopsBeforeToken(t *testing.T) {
	fAPI := &fakeAPI{}
	fHelm := &fakeHelm{showChartErr: errors.New("chart not found")}
	installer := newTestInstaller(fAPI, &fakeKube{}, fHelm)

	opts := baseOpts()
	ctx := context.Background()
	_, err := installer.InstallCluster(ctx, opts)
	if err == nil {
		t.Fatal("expected error from ShowChart failure")
	}
	if !strings.Contains(err.Error(), "chart not found") {
		t.Errorf("unexpected error: %v", err)
	}
	if fAPI.tokenCalled {
		t.Error("preflight failure must NOT create registration token")
	}
}

func TestForceDiffFailsWhenPluginMissing(t *testing.T) {
	fAPI := &fakeAPI{}
	fHelm := &fakeHelm{hasDiff: false}
	installer := newTestInstaller(fAPI, &fakeKube{}, fHelm)

	opts := baseOpts()
	opts.ForceDiff = true

	ctx := context.Background()
	_, err := installer.InstallCluster(ctx, opts)
	if err == nil {
		t.Fatal("expected error when --diff used without helm-diff plugin")
	}
	if !strings.Contains(err.Error(), "helm-diff") {
		t.Errorf("unexpected error: %v", err)
	}
	if fAPI.tokenCalled {
		t.Error("--diff failure must NOT create registration token")
	}
}

func TestPromptConfirmAcceptsYAndYes(t *testing.T) {
	for _, input := range []string{"y\n", "Y\n", "yes\n", "YES\n", "Yes\n"} {
		r := strings.NewReader(input)
		ok, err := promptConfirm(r, "")
		if err != nil {
			t.Errorf("input %q: unexpected error: %v", input, err)
		}
		if !ok {
			t.Errorf("input %q should be confirmed", input)
		}
	}
}

func TestPromptConfirmRejectsOther(t *testing.T) {
	for _, input := range []string{"\n", "n\n", "no\n", "NO\n", "nope\n", ""} {
		r := strings.NewReader(input)
		ok, _ := promptConfirm(r, "")
		if ok {
			t.Errorf("input %q should NOT be confirmed", input)
		}
	}
}

func TestResultTokenIDPopulated(t *testing.T) {
	fAPI := &fakeAPI{token: &api.CreateTokenResponse{
		RegistrationToken: "super-secret",
		TokenItem:         api.TokenItem{ID: "my-token-id"},
	}}
	installer := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{})

	opts := baseOpts()
	ctx := context.Background()
	result, err := installer.InstallCluster(ctx, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result.TokenID != "my-token-id" {
		t.Errorf("result.TokenID = %q, want %q", result.TokenID, "my-token-id")
	}
	// raw token must never appear in result
	if strings.Contains(result.TokenID, "super-secret") {
		t.Error("raw token must not appear in result.TokenID")
	}
}

// Ensure concrete types still satisfy the interfaces (compile-time check).
var _ APIClient = (*api.Client)(nil)
var _ KubeClient = (*kube.Client)(nil)
var _ HelmClientIface = (*helm.Client)(nil)

func TestPlanUsesKubeClientContext(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{}
	installer := newTestInstaller(fAPI, &fakeKube{contextName: "prod-eu"}, &fakeHelm{})

	result, err := installer.InstallCluster(context.Background(), baseOpts())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.KubeContext != "prod-eu" {
		t.Errorf("result.KubeContext = %q, want prod-eu", result.KubeContext)
	}
	if result.ClusterID != "cl_123" {
		t.Errorf("result.ClusterID = %q, want cl_123", result.ClusterID)
	}
}

func TestNonInteractiveWithoutYesRefuses(t *testing.T) {
	defer silentJSON()() // JSON mode is never interactive
	fAPI := &fakeAPI{}
	installer := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{})

	opts := baseOpts()
	opts.Yes = false
	_, err := installer.InstallCluster(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected a --yes error, got %v", err)
	}
	if fAPI.tokenCalled {
		t.Error("an unconfirmed install must NOT create a registration token")
	}
}

func TestDiagnoseFlagsWrongContext(t *testing.T) {
	defer silentJSON()()
	// Platform sees the cluster online, but this context has no release.
	installer := newTestInstaller(&fakeAPI{}, &fakeKube{contextName: "staging"},
		&fakeHelm{statusErr: errors.New(`helm release "x" not found`)})

	r, err := installer.Diagnose(context.Background(), DiagnosticsOptions{ClusterName: "prod"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !r.ContextMismatch {
		t.Error("expected ContextMismatch")
	}
	if r.Healthy {
		t.Error("report must not be healthy")
	}
	if r.HelmRelease.Source != SourceHelm || r.Platform.Source != SourcePlatform {
		t.Errorf("unexpected sources: %q %q", r.HelmRelease.Source, r.Platform.Source)
	}
}

func TestDiagnoseHealthy(t *testing.T) {
	defer silentJSON()()
	k := &fakeKube{pods: []kube.PodInfo{{Name: "agent-1", Phase: "Running", Ready: true}}}
	installer := newTestInstaller(&fakeAPI{}, k, &fakeHelm{})

	r, err := installer.Diagnose(context.Background(), DiagnosticsOptions{ClusterName: "prod"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !r.Healthy || r.ContextMismatch {
		t.Errorf("expected healthy report without mismatch, got %+v", r)
	}
}

func TestDiagnoseUnregisteredCluster(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{statusErr: fmt.Errorf("%w: %q", api.ErrClusterNotFound, "prod")}
	installer := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{})

	r, _ := installer.Diagnose(context.Background(), DiagnosticsOptions{ClusterName: "prod"})
	found := false
	for _, f := range r.Findings {
		if strings.Contains(f, "No cluster named") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a not-registered finding, got %v", r.Findings)
	}
}

func TestRegistrationTokenNeverInHelmSetArgs(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{}
	fHelm := &fakeHelm{}
	if _, err := newTestInstaller(fAPI, &fakeKube{}, fHelm).InstallCluster(context.Background(), baseOpts()); err != nil {
		t.Fatal(err)
	}
	if len(fHelm.upgrades) != 1 {
		t.Fatalf("got %d upgrades", len(fHelm.upgrades))
	}
	u := fHelm.upgrades[0]
	for k, v := range u.Set {
		if strings.Contains(v, "tok-secret") {
			t.Errorf("registration token passed as --set %s (visible in the process list)", k)
		}
	}
	if u.SecretSet["agent.registrationToken"] != "tok-secret" {
		t.Errorf("registration token not passed as a secret value: %+v", u.SecretSet)
	}
}

func TestHelmFailureRevokesUnusedToken(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{}
	_, err := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{upgradeErr: errors.New("boom")}).
		InstallCluster(context.Background(), baseOpts())
	if err == nil {
		t.Fatal("expected the helm error")
	}
	if len(fAPI.revoked) != 1 || fAPI.revoked[0] != "tok-id" {
		t.Errorf("unused registration token not revoked: %v", fAPI.revoked)
	}
}
