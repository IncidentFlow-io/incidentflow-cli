package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillInstallKeepsUserChanges(t *testing.T) {
	for target, sub := range map[string]string{"claude": ".claude/skills", "codex": ".agents/skills"} {
		e := newEnv(t)
		dir := filepath.Join(e.home, sub, "incidentflow")
		state := func() string {
			for _, it := range oneJSON(t, e.run(t, "skill", "status", "-o", "json").stdout).(map[string]any)["items"].([]any) {
				if m := it.(map[string]any); m["target"] == target {
					return m["state"].(string)
				}
			}
			return ""
		}
		if state() != "not_installed" {
			t.Fatal(state())
		}
		if _, err := os.Stat(filepath.Join(e.home, ".claude")); err == nil {
			t.Fatal("status must not write")
		}
		install := func(more ...string) result {
			return e.run(t, append([]string{"skill", "install", "--target", target, "-o", "json"}, more...)...)
		}
		if r := install(); r.code != 0 || state() != "current" {
			t.Fatalf("%+v", r)
		}
		file := filepath.Join(dir, "SKILL.md")
		original, _ := os.ReadFile(file)
		if err := os.WriteFile(file, append(original, "my note\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
		if r := install(); r.code != 2 || errorOf(t, r)["code"] != "confirmation_required" || state() != "modified" {
			t.Errorf("%+v", r)
		}
		if b, _ := os.ReadFile(file); !strings.HasSuffix(string(b), "my note\n") {
			t.Error("user changes were lost")
		}
		extra := filepath.Join(dir, "mine.md")
		_ = os.WriteFile(extra, []byte("x"), 0o644)
		if r := install("--yes"); r.code != 0 || state() != "current" {
			t.Errorf("%+v", r)
		}
		if _, err := os.Stat(extra); err != nil {
			t.Error("a file of the user was removed")
		}
		// A file from an older CLI is replaced without a question.
		_ = os.Remove(filepath.Join(dir, "references", "knowledge.md"))
		if state() != "outdated" {
			t.Error(state())
		}
		if r := install(); r.code != 0 || state() != "current" {
			t.Errorf("%+v", r)
		}
	}
	if r := newEnv(t).run(t, "skill", "install", "--target", "cursor", "-o", "json"); r.code != 2 {
		t.Errorf("%+v", r)
	}
}
