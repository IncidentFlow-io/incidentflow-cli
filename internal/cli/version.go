package cli

import (
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
)

// Set at build time with -ldflags "-X .../internal/cli.Version=v1.2.3".
var (
	Version = "dev"
	Commit  = ""
	BuiltAt = ""
)

// buildInfo reads the module and VCS metadata the Go toolchain embeds in every
// binary. It is a variable so tests can replace it.
var buildInfo = debug.ReadBuildInfo

// resolveVersion returns the version to report. A version injected with
// -ldflags wins. Otherwise it falls back to what the Go toolchain recorded:
// the module version for `go install …@v0.1.1`, or the commit for a build
// from a local checkout. That way `--version` never prints a bare "dev".
func resolveVersion() string {
	if Version != "" && Version != "dev" {
		return Version
	}
	info, ok := buildInfo()
	if !ok {
		return "dev"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	rev := vcsSetting(info, "vcs.revision")
	if rev == "" {
		return "dev"
	}
	v := "dev+" + shortCommit(rev)
	if vcsSetting(info, "vcs.modified") == "true" {
		v += "-dirty"
	}
	return v
}

func vcsSetting(info *debug.BuildInfo, key string) string {
	for _, s := range info.Settings {
		if s.Key == key {
			return s.Value
		}
	}
	return ""
}

func shortCommit(rev string) string { return rev[:min(len(rev), 7)] }

// buildMetadata returns the commit and build time. Without ldflags the commit
// comes from the toolchain; the build time is then unknown and left empty.
func buildMetadata() (commit, builtAt string) {
	commit = Commit
	if info, ok := buildInfo(); ok && commit == "" {
		commit = vcsSetting(info, "vcs.revision")
	}
	return shortCommit(commit), BuiltAt
}

// versionInfo is the result of `version --output json`. go_version and
// platform predate commit, built_at, os and arch and are kept for scripts.
type versionInfo struct {
	Version   string  `json:"version"`
	Commit    *string `json:"commit"`
	BuiltAt   *string `json:"built_at"`
	OS        string  `json:"os"`
	Arch      string  `json:"arch"`
	GoVersion string  `json:"go_version"`
	Platform  string  `json:"platform"`
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Show CLI version",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		v := rootCmd.Version
		if output.IsJSON() {
			commit, builtAt := buildMetadata()
			return output.JSON(versionInfo{
				Version: v, Commit: nullable(commit), BuiltAt: nullable(builtAt),
				OS: runtime.GOOS, Arch: runtime.GOARCH,
				GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
			})
		}
		fmt.Fprintf(output.Out(), "incidentflow %s\n", v)
		return nil
	},
}

func init() {
	annotate(versionCmd, effectAnnotation, effectLocal)
}
