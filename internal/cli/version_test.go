package cli

import (
	"encoding/json"
	"runtime/debug"
	"strings"
	"testing"
)

func withBuildInfo(t *testing.T, version string, info *debug.BuildInfo) {
	t.Helper()
	oldVersion, oldInfo := Version, buildInfo
	Version = version
	buildInfo = func() (*debug.BuildInfo, bool) { return info, info != nil }
	t.Cleanup(func() { Version, buildInfo = oldVersion, oldInfo })
}

func TestResolveVersion(t *testing.T) {
	vcs := func(rev, modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}
	}
	cases := []struct {
		name    string
		version string
		info    *debug.BuildInfo
		want    string
	}{
		{"ldflags wins", "v1.2.3", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.1"}}, "v1.2.3"},
		{"go install @version", "dev", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.1"}}, "v0.1.1"},
		{"local checkout", "dev", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs("a884c7e1234567", "false")}, "dev+a884c7e"},
		{"local dirty checkout", "dev", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs("a884c7e1234567", "true")}, "dev+a884c7e-dirty"},
		{"no vcs info", "dev", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "dev"},
		{"no build info", "dev", nil, "dev"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withBuildInfo(t, tc.version, tc.info)
			if got := resolveVersion(); got != tc.want {
				t.Errorf("resolveVersion() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVersionCommand(t *testing.T) {
	env(t)
	old := rootCmd.Version
	rootCmd.Version = "v9.9.9"
	t.Cleanup(func() { rootCmd.Version = old })

	for _, args := range [][]string{{"--version"}, {"-v"}} {
		r := run(t, args...)
		if r.err != nil || !strings.Contains(r.all(), "incidentflow v9.9.9") {
			t.Errorf("%v: err=%v output=%q", args, r.err, r.all())
		}
	}

	r := run(t, "version")
	if r.err != nil || r.stdout != "incidentflow v9.9.9\n" {
		t.Errorf("version: err=%v stdout=%q", r.err, r.stdout)
	}

	r = run(t, "version", "-o", "json")
	var got map[string]string
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got["version"] != "v9.9.9" {
		t.Errorf("version -o json: err=%v stdout=%q", err, r.stdout)
	}
}
