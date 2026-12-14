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
	tokenReq    api.CreateTokenRequest
	tokenErr    error
	token       *api.CreateTokenResponse
	statusCalls int
	status      *api.AgentStatus
	statusErr   error
	revoked     []string

	// unknownUntilRegistered makes GetAgentStatus report "not found" until
	// RegisterAgent runs, like a brand-new cluster.
	unknownUntilRegistered bool
	registerErr            error
	registeredWith         []string // registration tokens passed to RegisterAgent
	deregistered           []string
}

func (f *fakeAPI) RegisterAgent(_ context.Context, token, clusterName, _ string) (*api.RegisteredAgent, error) {
	f.registeredWith = append(f.registeredWith, token)
	if f.registerErr != nil {
		return nil, f.registerErr
	}
	f.unknownUntilRegistered = false
	return &api.RegisteredAgent{AgentID: "agent-1", ClusterID: "cl_123", AgentToken: "agent-secret"}, nil
}

func (f *fakeAPI) DeregisterCluster(_ context.Context, name string) (*api.RemoveClusterResponse, error) {
	f.deregistered = append(f.deregistered, name)
	return &api.RemoveClusterResponse{Removed: true}, nil
}

func (f *fakeAPI) CreateRegistrationToken(_ context.Context, req api.CreateTokenRequest) (*api.CreateTokenResponse, error) {
	f.tokenCalled = true
	f.tokenReq = req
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
	if f.unknownUntilRegistered {
		return nil, api.ErrClusterNotFound
	}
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
	writeErr       error
	contextName    string
	pods           []kube.PodInfo
	existing       kube.ExistingInstall
	notReady       bool
	noDeployment   bool
	permsChecked   []kube.Permission
	written        map[string]string // agent_id/agent_token written to the Secret
	restarts       int
	api            *kube.KubernetesAPI
	apiErr         error
	apiCalls       int
}

func (f *fakeKube) InspectAgentInstall(_ context.Context, _, _, _ string) (kube.ExistingInstall, error) {
	return f.existing, nil
}
func (f *fakeKube) KubernetesAPI(_ context.Context) (kube.KubernetesAPI, error) {
	f.apiCalls++
	if f.apiErr != nil {
		return kube.KubernetesAPI{}, f.apiErr
	}
	if f.api != nil {
		return *f.api, nil
	}
	// A kubeadm/kind cluster: Service 10.96.0.1:443 -> API server 172.19.0.5:6443.
	return kube.KubernetesAPI{CIDRs: []string{"10.96.0.1/32", "172.19.0.5/32"}, Ports: []int{443, 6443}}, nil
}
func (f *fakeKube) WriteAgentCredentials(_ context.Context, _, _, id, token string) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written = map[string]string{kube.AgentIDKey: id, kube.AgentTokenKey: token}
	return nil
}
func (f *fakeKube) RestartDeployment(_ context.Context, _, _ string) error {
	f.restarts++
	return nil
}

func (f *fakeKube) ContextName() string {
	if f.contextName == "" {
		return "test-context"
	}
	return f.contextName
}
func (f *fakeKube) Server() string { return "https://k8s.example.test" }

func (f *fakeKube) Ping(_ context.Context) error { return f.pingErr }
func (f *fakeKube) CheckPermissions(_ context.Context, perms []kube.Permission) error {
	f.permsChecked = perms
	return f.permissionsErr
}
func (f *fakeKube) WaitForDeployment(_ context.Context, _, _ string, _ time.Duration) error {
	return f.waitErr
}
func (f *fakeKube) GetDeploymentStatus(_ context.Context, _, _ string) (string, bool, error) {
	if f.noDeployment {
		return "", false, errors.New(`deployments.apps "incidentflow-k8s-agent" not found`)
	}
	if f.notReady {
		return "0/1 ready", false, nil
	}
	return "1/1 ready", true, nil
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
		GatewayURL:     "wss://gateway.example.test:8443/agents/ws",
		ChartRef:       "oci://example.com/chart",
		ChartVersion:   "1.0.0",
		ReleaseName:    "test-release",
		TimeoutSeconds: 30,
		Yes:            true, // skip confirmation in most tests
		NoDiff:         true,
		Namespaces:     []string{"default"},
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

func TestPlanResourcesPerNamespaceAndExisting(t *testing.T) {
	opts := baseOpts()
	opts.Namespaces = []string{"default", "payments"}
	rs := planResources(opts, kube.ExistingInstall{NamespaceExists: true}, true)
	want := map[string]string{
		"Namespace test-ns":                     "~",
		"Role default/test-release":             "+",
		"Role payments/test-release":            "+",
		"RoleBinding payments/test-release":     "+",
		"Secret incidentflow-agent-credentials": "+",
		"NetworkPolicy test-release":            "+",
		"Deployment test-release":               "+",
	}
	got := map[string]string{}
	for _, r := range rs {
		got[r.Kind+" "+r.Name] = r.Action
	}
	for k, act := range want {
		if got[k] != act {
			t.Errorf("%s: action %q, want %q (all: %v)", k, got[k], act, got)
		}
	}
	if _, ok := got["ClusterRole test-release"]; ok {
		t.Error("the chart no longer creates a ClusterRole")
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
	installer := newTestInstaller(&fakeAPI{}, &fakeKube{contextName: "staging", noDeployment: true},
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

func TestInstallRegistersAgentAndWritesCredentials(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{unknownUntilRegistered: true}
	fKube := &fakeKube{}
	fHelm := &fakeHelm{}
	res, err := newTestInstaller(fAPI, fKube, fHelm).InstallCluster(context.Background(), baseOpts())
	if err != nil {
		t.Fatal(err)
	}
	if len(fAPI.registeredWith) != 1 || fAPI.registeredWith[0] != "tok-secret" {
		t.Fatalf("agent not registered with the one-time token: %v", fAPI.registeredWith)
	}
	if fKube.written[kube.AgentIDKey] != "agent-1" || fKube.written[kube.AgentTokenKey] != "agent-secret" {
		t.Errorf("credentials not written to the Secret: %v", fKube.written)
	}
	if fKube.restarts != 1 {
		t.Errorf("deployment restarts = %d, want 1", fKube.restarts)
	}
	if !res.Registered {
		t.Error("result should report a new registration")
	}
}

func TestNoSecretsInHelmValues(t *testing.T) {
	defer silentJSON()()
	fHelm := &fakeHelm{}
	if _, err := newTestInstaller(&fakeAPI{unknownUntilRegistered: true}, &fakeKube{}, fHelm).
		InstallCluster(context.Background(), baseOpts()); err != nil {
		t.Fatal(err)
	}
	if len(fHelm.upgrades) != 1 {
		t.Fatalf("got %d upgrades", len(fHelm.upgrades))
	}
	u := fHelm.upgrades[0]
	dump := fmt.Sprintf("%v %v %v", u.Set, u.SecretSet, u.Values)
	for _, secret := range []string{"tok-secret", "agent-secret"} {
		if strings.Contains(dump, secret) {
			t.Errorf("%s reached Helm (args, values or release history): %s", secret, dump)
		}
	}
	if _, ok := u.Values["registrationToken"]; ok {
		t.Error("the chart rejects registrationToken; it must not be set")
	}
	if got := u.Values["fullnameOverride"]; got != u.ReleaseName {
		t.Errorf("the Deployment must be named after the release, got %v for %s", got, u.ReleaseName)
	}
	if got := u.Values["namespaceAllowlist"]; fmt.Sprint(got) != "[default]" {
		t.Errorf("namespaceAllowlist = %v", got)
	}
}

func TestInstallUsesSelectedNamespacesForRegistrationAndHelm(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.ConfigEnv = "dev"
	opts.Namespaces = []string{"default,demo", "default"}
	fAPI := &fakeAPI{unknownUntilRegistered: true}
	fHelm := &fakeHelm{}
	if _, err := newTestInstaller(fAPI, &fakeKube{}, fHelm).InstallCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(fAPI.tokenReq.Namespaces); got != "[default demo]" {
		t.Fatalf("registration namespaces = %s", got)
	}
	if got := fAPI.tokenReq.Environment; got != "development" {
		t.Errorf("registration environment = %s", got)
	}
	values := fHelm.upgrades[0].Values
	if got := fmt.Sprint(values["namespaceAllowlist"]); got != "[default demo]" {
		t.Errorf("namespaceAllowlist = %s", got)
	}
}

func TestInstallRejectsSystemNamespacesBeforeRegistration(t *testing.T) {
	defer silentJSON()()
	for _, namespace := range []string{"kube-system", "kube-public", "kube-node-lease"} {
		for _, flag := range []string{"--namespace", "--namespaces"} {
			t.Run(flag+"/"+namespace, func(t *testing.T) {
				opts := baseOpts()
				if flag == "--namespace" {
					opts.Namespace = namespace
				} else {
					opts.Namespaces = []string{"default," + namespace}
				}
				installer := &Installer{}
				_, err := installer.InstallCluster(context.Background(), opts)
				if err == nil || !strings.Contains(err.Error(), flag+" cannot") {
					t.Fatalf("expected validation error for %s, got %v", flag, err)
				}
			})
		}
	}
}

func TestNamespacesRequired(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.Namespaces = nil
	fAPI := &fakeAPI{}
	_, err := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{}).InstallCluster(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "--namespaces") {
		t.Fatalf("expected a --namespaces error, got %v", err)
	}
	if fAPI.tokenCalled {
		t.Error("no token may be created without an allowlist")
	}
}

func TestPermissionsCoverAllowlistedNamespaces(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.Namespaces = []string{"default,payments"}
	opts.DryRun = true
	k := &fakeKube{}
	if _, err := newTestInstaller(&fakeAPI{}, k, &fakeHelm{}).InstallCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range k.permsChecked {
		if p.Resource == "roles" && p.Namespace == "payments" {
			found = true
		}
	}
	if !found {
		t.Errorf("no Role permission checked in payments: %+v", k.permsChecked)
	}
}

func TestHelmFailureRollsBackNewRegistration(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{unknownUntilRegistered: true}
	_, err := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{upgradeErr: errors.New("boom")}).
		InstallCluster(context.Background(), baseOpts())
	if err == nil {
		t.Fatal("expected the helm error")
	}
	if len(fAPI.deregistered) != 1 || fAPI.deregistered[0] != "test-cluster" {
		t.Errorf("new registration not rolled back: %v", fAPI.deregistered)
	}
}

func TestHelmFailureKeepsPreexistingCluster(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{} // cluster already registered
	_, err := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{upgradeErr: errors.New("boom")}).
		InstallCluster(context.Background(), baseOpts())
	if err == nil {
		t.Fatal("expected the helm error")
	}
	if len(fAPI.deregistered) != 0 {
		t.Errorf("a cluster registered before the run must not be deregistered: %v", fAPI.deregistered)
	}
}

func TestRegisterFailureRevokesToken(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{unknownUntilRegistered: true, registerErr: errors.New("401")}
	fHelm := &fakeHelm{}
	if _, err := newTestInstaller(fAPI, &fakeKube{}, fHelm).InstallCluster(context.Background(), baseOpts()); err == nil {
		t.Fatal("expected the register error")
	}
	if len(fAPI.revoked) != 1 || fAPI.revoked[0] != "tok-id" {
		t.Errorf("unused token not revoked: %v", fAPI.revoked)
	}
	if len(fHelm.upgrades) != 0 {
		t.Error("helm must not run without credentials")
	}
}

func TestExistingCredentialsAreKept(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{}
	fKube := &fakeKube{existing: kube.ExistingInstall{
		NamespaceExists: true, DeploymentExists: true, HelmRelease: "test-release", HasCredentials: true,
	}}
	res, err := newTestInstaller(fAPI, fKube, &fakeHelm{}).InstallCluster(context.Background(), baseOpts())
	if err != nil {
		t.Fatal(err)
	}
	if fAPI.tokenCalled || len(fAPI.registeredWith) != 0 || fKube.written != nil {
		t.Error("an upgrade with working credentials must not issue a token or re-register")
	}
	if res.Registered {
		t.Error("result must report that credentials were kept")
	}
}

func TestArgoCDManagedInstallIsRefused(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{}
	fHelm := &fakeHelm{}
	fKube := &fakeKube{existing: kube.ExistingInstall{
		NamespaceExists: true, DeploymentExists: true, HelmRelease: "test-release", ArgoCDInstance: "agent-app",
	}}
	_, err := newTestInstaller(fAPI, fKube, fHelm).InstallCluster(context.Background(), baseOpts())
	if err == nil || !strings.Contains(err.Error(), "Argo CD application agent-app") {
		t.Fatalf("expected a refusal naming the Argo CD application, got %v", err)
	}
	if fAPI.tokenCalled || len(fHelm.upgrades) != 0 {
		t.Error("nothing may change when another tool owns the agent")
	}
}

func TestNetworkPolicyRejectsNon443Gateway(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.NetworkPolicy = true // gateway is on :8443
	fAPI := &fakeAPI{}
	_, err := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{}).InstallCluster(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "port 443") {
		t.Fatalf("expected a port 443 error, got %v", err)
	}
	if fAPI.tokenCalled {
		t.Error("no token may be created")
	}
}

func TestNetworkPolicyCIDRsDetected(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.NetworkPolicy = true
	opts.GatewayURL = "wss://gateway.example.test/agent-gateway/agents/ws"
	fHelm := &fakeHelm{}
	in := newTestInstaller(&fakeAPI{unknownUntilRegistered: true}, &fakeKube{}, fHelm)
	in.HostCIDRs = func(_ context.Context, host string) ([]string, error) {
		if host != "gateway.example.test" {
			t.Errorf("resolved %q", host)
		}
		return []string{"203.0.113.7/32"}, nil
	}
	if _, err := in.InstallCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	np := fHelm.upgrades[0].Values["networkPolicy"].(map[string]any)
	if np["enabled"] != true || fmt.Sprint(np["gatewayCIDRs"]) != "[203.0.113.7/32]" ||
		fmt.Sprint(np["kubernetesAPICIDRs"]) != "[10.96.0.1/32 172.19.0.5/32]" ||
		fmt.Sprint(np["kubernetesAPIPorts"]) != "[443 6443]" {
		t.Errorf("networkPolicy values = %v", np)
	}
}

// The API server behind the kubernetes Service often listens on 6443, and most
// CNIs check policy after DNAT. The detected ports must reach the chart, or the
// agent times out on every API call (seen on kind with kindnet).
func TestNetworkPolicyAPIPorts(t *testing.T) {
	cases := []struct {
		name      string
		kube      *fakeKube
		cidrs     []string
		ports     []int
		wantCIDRs string
		wantPorts string
		wantCalls int
	}{
		{"detected", &fakeKube{}, nil, nil, "[10.96.0.1/32 172.19.0.5/32]", "[443 6443]", 1},
		{"managed control plane on 443", &fakeKube{api: &kube.KubernetesAPI{CIDRs: []string{"10.0.0.1/32"}, Ports: []int{443}}}, nil, nil, "[10.0.0.1/32]", "[443]", 1},
		{"explicit ports win", &fakeKube{}, nil, []int{8443}, "[10.96.0.1/32 172.19.0.5/32]", "[8443]", 1},
		{"explicit cidrs, ports detected", &fakeKube{}, []string{"192.0.2.1/32"}, nil, "[192.0.2.1/32]", "[443 6443]", 1},
		{"explicit cidrs, detection fails", &fakeKube{apiErr: errors.New("forbidden")}, []string{"192.0.2.1/32"}, nil, "[192.0.2.1/32]", "[443 6443]", 1},
		{"both explicit, no detection", &fakeKube{}, []string{"192.0.2.1/32"}, []int{443}, "[192.0.2.1/32]", "[443]", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer silentJSON()()
			opts := baseOpts()
			opts.NetworkPolicy = true
			opts.GatewayURL = "wss://gateway.example.test/agent-gateway/agents/ws"
			opts.GatewayCIDRs = []string{"203.0.113.7/32"}
			opts.KubernetesAPICIDRs = tc.cidrs
			opts.KubernetesAPIPorts = tc.ports
			fHelm := &fakeHelm{}
			in := newTestInstaller(&fakeAPI{unknownUntilRegistered: true}, tc.kube, fHelm)
			if _, err := in.InstallCluster(context.Background(), opts); err != nil {
				t.Fatal(err)
			}
			np := fHelm.upgrades[0].Values["networkPolicy"].(map[string]any)
			if got := fmt.Sprint(np["kubernetesAPICIDRs"]); got != tc.wantCIDRs {
				t.Errorf("kubernetesAPICIDRs = %s, want %s", got, tc.wantCIDRs)
			}
			if got := fmt.Sprint(np["kubernetesAPIPorts"]); got != tc.wantPorts {
				t.Errorf("kubernetesAPIPorts = %s, want %s", got, tc.wantPorts)
			}
			if tc.kube.apiCalls != tc.wantCalls {
				t.Errorf("KubernetesAPI called %d times, want %d", tc.kube.apiCalls, tc.wantCalls)
			}
		})
	}
}

func TestNetworkPolicyDetectionFailsWithoutCIDRs(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.NetworkPolicy = true
	opts.GatewayURL = "wss://gateway.example.test/agent-gateway/agents/ws"
	opts.GatewayCIDRs = []string{"203.0.113.7/32"}
	in := newTestInstaller(&fakeAPI{}, &fakeKube{apiErr: errors.New("forbidden")}, &fakeHelm{})
	_, err := in.InstallCluster(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "--kubernetes-api-cidr") {
		t.Fatalf("err = %v, want a hint to pass --kubernetes-api-cidr", err)
	}
}

func TestDiagnoseNotReadyDeploymentIsNotOK(t *testing.T) {
	defer silentJSON()()
	k := &fakeKube{notReady: true, pods: []kube.PodInfo{{Name: "a", Phase: "Running"}}}
	r, err := newTestInstaller(&fakeAPI{}, k, &fakeHelm{}).
		Diagnose(context.Background(), DiagnosticsOptions{ClusterName: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Deployment.OK || r.Healthy {
		t.Errorf("0/1 ready must fail the deployment check: %+v", r.Deployment)
	}
}

func TestDiagnoseArgoCDManagedIsNotWrongContext(t *testing.T) {
	defer silentJSON()()
	k := &fakeKube{
		pods:     []kube.PodInfo{{Name: "a", Phase: "Running", Ready: true}},
		existing: kube.ExistingInstall{DeploymentExists: true, HelmRelease: "incidentflow-k8s-agent", ArgoCDInstance: "agent-app"},
	}
	r, err := newTestInstaller(&fakeAPI{}, k, &fakeHelm{statusErr: errors.New("not found")}).
		Diagnose(context.Background(), DiagnosticsOptions{ClusterName: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if r.ContextMismatch {
		t.Error("an Argo CD install in this context is not a wrong context")
	}
	if r.ManagedBy != "argocd:agent-app" || !r.Healthy {
		t.Errorf("ManagedBy=%q Healthy=%t findings=%v", r.ManagedBy, r.Healthy, r.Findings)
	}
}

func TestDiagnoseStaleHeartbeat(t *testing.T) {
	defer silentJSON()()
	fAPI := &fakeAPI{status: &api.AgentStatus{
		ClusterName: "prod", Status: "online", Connected: true, LastHeartbeat: time.Now().Add(-2 * time.Hour),
	}}
	k := &fakeKube{pods: []kube.PodInfo{{Name: "a", Phase: "Running", Ready: true}}}
	r, err := newTestInstaller(fAPI, k, &fakeHelm{}).
		Diagnose(context.Background(), DiagnosticsOptions{ClusterName: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.StaleHeartbeat || r.Platform.OK || r.Healthy {
		t.Errorf("a 2h-old heartbeat must not count as online: %+v", r.Platform)
	}
}

func TestPlaintextGatewayRefusedBeforeToken(t *testing.T) {
	defer silentJSON()()
	opts := baseOpts()
	opts.GatewayURL = "ws://host.docker.internal:8002/agent-gateway/agents/ws"
	fAPI := &fakeAPI{}
	_, err := newTestInstaller(fAPI, &fakeKube{}, &fakeHelm{}).InstallCluster(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "wss://") {
		t.Fatalf("expected a wss:// error, got %v", err)
	}
	if fAPI.tokenCalled {
		t.Error("no token may be created for a gateway the agent will refuse")
	}
}
