package helm

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Helm prints the chart of a release in `get metadata`, not in `status`.
func TestStatusReportsTheChartVersion(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "helm")
	run := func(script string) *ReleaseStatus {
		t.Helper()
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
		rs, err := (&Client{helmBin: bin}).Status(context.Background(), "agent", "ns")
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	const status = `{"name":"agent","info":{"status":"deployed"},"version":4,"namespace":"ns"}`
	rs := run(`case "$*" in *"get metadata"*) echo '{"chart":"c","version":"1.0.22","appVersion":"v1"}';; *) echo '` + status + `';; esac`)
	if rs.ChartVersion != "1.0.22" || rs.Chart != "c" || rs.Revision != 4 || rs.Status != "deployed" {
		t.Errorf("%+v", rs)
	}
	rs = run(`case "$*" in *metadata*) exit 1;; *) echo '` + status + `';; esac`)
	if rs.ChartVersion != "" || rs.Revision != 4 {
		t.Errorf("older helm: %+v", rs)
	}
}
