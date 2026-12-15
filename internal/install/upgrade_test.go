package install

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/kube"
)

func upgradeOpts() UpgradeOptions {
	return UpgradeOptions{ClusterName: "test", ChartVersion: "2.0.0"}
}

func TestUpgradeKeepsValuesAndNeverRegisters(t *testing.T) {
	defer silentJSON()()
	a, k, h := &fakeAPI{}, &fakeKube{}, &fakeHelm{}
	res, err := newTestInstaller(a, k, h).UpgradeAgent(context.Background(), upgradeOpts())
	if err != nil || !res.Connected {
		t.Fatalf("%+v %v", res, err)
	}
	if len(h.upgrades) != 1 || !h.upgrades[0].ReuseValues || h.upgrades[0].Version != "2.0.0" || len(h.upgrades[0].SecretSet) != 0 {
		t.Errorf("%+v", h.upgrades)
	}
	if a.tokenCalled || len(a.registeredWith) != 0 || k.written != nil {
		t.Error("an upgrade must not issue credentials")
	}
}

func TestUpgradeChangesNothingWhenRefused(t *testing.T) {
	defer silentJSON()()
	declined := errors.New("declined")
	for name, c := range map[string]struct {
		api  fakeAPI
		kube fakeKube
		helm fakeHelm
		opts func(*UpgradeOptions)
		kind errs.Kind
	}{
		"dry run":       {opts: func(o *UpgradeOptions) { o.DryRun = true }},
		"declined":      {opts: func(o *UpgradeOptions) { o.Confirm = func(string) error { return declined } }},
		"not installed": {helm: fakeHelm{statusErr: errors.New("no release")}, kind: errs.NotFound},
		"argo cd":       {kube: fakeKube{existing: kube.ExistingInstall{ArgoCDInstance: "agent"}}, kind: errs.Conflict},
		"unknown name":  {api: fakeAPI{statusErr: errors.New("no cluster")}},
		"no rights":     {kube: fakeKube{permissionsErr: errors.New("rbac")}},
		"no chart":      {helm: fakeHelm{showChartErr: errors.New("chart")}},
	} {
		opts := upgradeOpts()
		if c.opts != nil {
			c.opts(&opts)
		}
		_, err := newTestInstaller(&c.api, &c.kube, &c.helm).UpgradeAgent(context.Background(), opts)
		if len(c.helm.upgrades) != 0 {
			t.Errorf("%s: helm upgrade ran", name)
		}
		if (err == nil) != (name == "dry run") || c.kind != "" && errs.KindOf(err) != c.kind {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFailedUpgradeSaysHowToGoBack(t *testing.T) {
	defer silentJSON()()
	for name, c := range map[string]struct {
		kube fakeKube
		helm fakeHelm
	}{
		"helm":    {helm: fakeHelm{upgradeErr: errors.New("boom")}},
		"rollout": {kube: fakeKube{waitErr: errors.New("boom")}},
	} {
		_, err := newTestInstaller(&fakeAPI{}, &c.kube, &c.helm).UpgradeAgent(context.Background(), upgradeOpts())
		if err == nil || !strings.Contains(err.Error(), "rollback incidentflow-k8s-agent") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
