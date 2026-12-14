package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/incidentflow/incidentflow-cli/skills"
	"github.com/spf13/cobra"
)

// skillTargets are the documented directories agents load skills from:
// https://code.claude.com/docs/en/skills and
// https://developers.openai.com/codex/skills. Both exist in the home
// directory and in a project.
var skillTargets = map[string]string{
	"claude": ".claude/skills",
	"codex":  ".agents/skills",
}

// skillManifest records what was installed, to tell an old version from a
// copy the user has edited.
const skillManifest = ".incidentflow-cli.json"

const (
	skillMissing  = "not_installed"
	skillCurrent  = "current"
	skillOutdated = "outdated"
	skillModified = "modified"
)

type skillState struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	State  string `json:"state"`
	// Modified lists files that differ from what the CLI installed.
	Modified []string `json:"modified_files,omitempty"`
}

func newSkillCmd() *cobra.Command {
	cmd := group("skill", "Install the IncidentFlow skill for AI agents")
	cmd.Long = `Install the IncidentFlow skill for AI agents.

The skill teaches Claude Code and Codex to use this CLI. Nothing is installed
unless you run "skill install". Only the skill's own directory is written; the
settings of the agent are never touched.`

	list := &cobra.Command{
		Use: "list", Short: "List the skills in this CLI and where they go", Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			files, err := skillFiles()
			if err != nil {
				return err
			}
			names := slices.Sorted(maps.Keys(files))
			targets := slices.Sorted(maps.Keys(skillTargets))
			if output.IsJSON() {
				return output.JSON(map[string]any{"items": []any{map[string]any{"name": skills.Name, "files": names, "targets": targets}}})
			}
			return output.Table([]string{"NAME", "FILES", "TARGETS"}, [][]string{{skills.Name, fmt.Sprint(len(names)), strings.Join(targets, ", ")}})
		},
	}

	status := &cobra.Command{
		Use: "status", Short: "Show where the skill is installed", Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var items []skillState
			for _, target := range slices.Sorted(maps.Keys(skillTargets)) {
				dir, err := skillDir(cmd, target)
				if err != nil {
					return err
				}
				st, err := inspectSkill(target, dir)
				if err != nil {
					return err
				}
				items = append(items, *st)
			}
			if output.IsJSON() {
				return output.JSON(map[string]any{"items": items})
			}
			rows := [][]string{}
			for _, it := range items {
				rows = append(rows, []string{it.Target, strings.ReplaceAll(it.State, "_", " "), it.Path})
			}
			return output.Table([]string{"TARGET", "STATE", "PATH"}, rows)
		},
	}

	install := &cobra.Command{
		Use: "install", Short: "Install or update the skill for one agent", Args: exactArgs(),
		Long: `Install or update the skill for one agent.

  claude   ~/.claude/skills/incidentflow
  codex    ~/.agents/skills/incidentflow

With --project, the same directory below the current one. Files that you have
changed are replaced only after a confirmation.`,
		Example: `  incidentflow skill install --target claude
  incidentflow skill install --target codex --project`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			target, _ := cmd.Flags().GetString("target")
			if _, ok := skillTargets[target]; !ok {
				return errs.Usage("--target must be claude or codex")
			}
			dir, err := skillDir(cmd, target)
			if err != nil {
				return err
			}
			st, err := inspectSkill(target, dir)
			if err != nil {
				return err
			}
			changed := st.State != skillCurrent
			if st.State == skillModified {
				if err := confirm(cmd, fmt.Sprintf("Replace your changes in %s (%s)?", dir, strings.Join(st.Modified, ", "))); err != nil {
					return err
				}
			}
			if changed {
				if err := writeSkill(dir); err != nil {
					return err
				}
			}
			if output.IsJSON() {
				return output.JSON(map[string]any{"target": target, "path": dir, "state": skillCurrent, "changed": changed})
			}
			if !changed {
				output.Info("Already up to date: " + dir)
				return nil
			}
			output.Info("Skill installed: " + dir)
			return nil
		},
	}
	install.Flags().String("target", "", "Agent to install for: claude, codex")
	_ = install.MarkFlagRequired("target")
	addYesFlag(install)
	for _, c := range []*cobra.Command{status, install} {
		c.Flags().Bool("project", false, "Use the current directory instead of the home directory")
	}

	annotate(list, effectAnnotation, effectLocal)
	annotate(list, outputAnnotation, "items")
	annotate(status, effectAnnotation, effectLocal)
	annotate(status, outputAnnotation, "items")
	annotate(install, effectAnnotation, effectWrite)
	annotate(install, sideEffects, "writes the skill files into the agent's skill directory on this computer")
	annotate(install, outputAnnotation, "target,path,state,changed")
	cmd.AddCommand(list, status, install)
	return cmd
}

func skillDir(cmd *cobra.Command, target string) (string, error) {
	base, err := os.UserHomeDir()
	if project, _ := cmd.Flags().GetBool("project"); project {
		base, err = os.Getwd()
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.FromSlash(skillTargets[target]), skills.Name), nil
}

// skillFiles returns the shipped files by their path inside the skill.
func skillFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(skills.Files, skills.Name, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := skills.Files.ReadFile(path)
		out[strings.TrimPrefix(path, skills.Name+"/")] = b
		return err
	})
	return out, err
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func inspectSkill(target, dir string) (*skillState, error) {
	st := &skillState{Target: target, Path: dir, State: skillMissing}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return st, nil
	} else if err != nil {
		return nil, err
	}
	shipped, err := skillFiles()
	if err != nil {
		return nil, err
	}
	installed := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(dir, skillManifest)); err == nil {
		// A damaged manifest counts as none: every difference needs a yes.
		_ = json.Unmarshal(b, &installed)
	}
	outdated := false
	for _, name := range slices.Sorted(maps.Keys(shipped)) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			outdated = true
			continue
		}
		if err != nil {
			return nil, err
		}
		switch digest(b) {
		case digest(shipped[name]):
		case installed[name]:
			outdated = true
		default:
			st.Modified = append(st.Modified, name)
		}
	}
	switch {
	case len(st.Modified) > 0:
		st.State = skillModified
	case outdated:
		st.State = skillOutdated
	default:
		st.State = skillCurrent
	}
	return st, nil
}

// writeSkill writes the shipped files. Other files in the directory stay.
func writeSkill(dir string) error {
	files, err := skillFiles()
	if err != nil {
		return err
	}
	manifest := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, files[name], 0o644); err != nil {
			return err
		}
		manifest[name] = digest(files[name])
	}
	b, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, skillManifest), append(b, '\n'), 0o644)
}
