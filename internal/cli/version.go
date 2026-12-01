package cli

import (
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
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
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	v := "dev+" + rev
	if dirty {
		v += "-dirty"
	}
	return v
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the CLI version",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		v := rootCmd.Version
		if output.IsJSON() {
			return output.JSON(map[string]string{
				"version":    v,
				"go_version": runtime.Version(),
				"platform":   runtime.GOOS + "/" + runtime.GOARCH,
			})
		}
		fmt.Fprintf(output.Out(), "incidentflow %s\n", v)
		return nil
	},
}
