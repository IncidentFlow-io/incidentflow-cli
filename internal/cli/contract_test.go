package cli

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Every visible command says what it does to data, and its metadata matches
// the published API document.
func TestCommandMetadataIsComplete(t *testing.T) {
	used := map[string]bool{}
	for _, c := range leafCommands(rootCmd) {
		name := commandName(c)
		switch c.Annotations[effectAnnotation] {
		case effectLocal, effectRead:
		case effectWrite:
			if c.Annotations[sideEffects] == "" {
				t.Errorf("%s changes data but does not say what", name)
			}
		default:
			t.Errorf("%s has no effect annotation", name)
		}
		if c.Short == "" {
			t.Errorf("%s has no description", name)
		}
		for _, id := range splitList(c.Annotations[operationAnnotation]) {
			op := openapi.MustFind(id)
			used[id] = true
			if !op.ReadOnly() && readOnly(c) {
				t.Errorf("%s is marked read-only but calls %s", name, id)
			}
		}
		// The fields of --compact must exist in the response.
		if fields := splitList(c.Annotations[compactAnnotation]); len(fields) > 0 {
			op := openapi.MustFind(splitList(c.Annotations[operationAnnotation])[0])
			schema := op.Response()
			if key := c.Annotations[itemsAnnotation]; key != "" {
				schema = op.Item(key)
			}
			for _, f := range fields {
				if err := schema.CheckField(f); err != nil {
					t.Errorf("%s --compact: %v", name, err)
				}
			}
		}
		describe(c, false) // must not panic
	}
	for _, op := range openapi.Operations() {
		if !used[op.ID] {
			t.Errorf("published operation %s has no command", op.ID)
		}
	}
}

// Help and examples must only mention flags and commands that exist.
func TestHelpMentionsOnlyRealCommands(t *testing.T) {
	flags := map[string]bool{"help": true, "version": true}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		add := func(f *pflag.Flag) { flags[f.Name] = true }
		c.Flags().VisitAll(add)
		c.PersistentFlags().VisitAll(add)
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(rootCmd)
	for _, c := range leafCommands(rootCmd) {
		for _, m := range regexp.MustCompile(`--([a-z][a-z-]+)`).FindAllStringSubmatch(c.Long+c.Example, -1) {
			if !flags[m[1]] {
				t.Errorf("%s mentions unknown flag --%s", commandName(c), m[1])
			}
		}
		for _, line := range strings.Split(c.Example, "\n") {
			if words := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "cat runbook.md | ")); len(words) > 1 && words[0] == "incidentflow" {
				if found, _, err := rootCmd.Find(words[1:]); err != nil || found == rootCmd {
					t.Errorf("%s: example %q is not a command", commandName(c), line)
				}
			}
		}
	}
}

// The Skill must only use commands, flags and fields that exist.
func TestSkillUsesRealCommands(t *testing.T) {
	root := "../../skills/incidentflow"
	files := []string{root + "/SKILL.md"}
	entries, err := os.ReadDir(root + "/references")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		files = append(files, root+"/references/"+e.Name())
	}
	command := regexp.MustCompile("incidentflow ((?:[a-z]+ ?)+)([^`|\n]*)")
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range command.FindAllStringSubmatch(string(b), -1) {
			words := strings.Fields(m[1])
			found, rest, _ := rootCmd.Find(words)
			if found == rootCmd || found.HasSubCommands() && len(rest) > 0 {
				t.Errorf("%s: %q is not a command", file, m[0])
				continue
			}
			for _, f := range regexp.MustCompile(`--([a-z][a-z-]+)`).FindAllStringSubmatch(m[2], -1) {
				if found.Flags().Lookup(f[1]) == nil && rootCmd.PersistentFlags().Lookup(f[1]) == nil {
					t.Errorf("%s: %s has no flag --%s", file, commandName(found), f[1])
				}
			}
			if i := strings.Index(m[2], "--fields "); i >= 0 {
				op := openapi.MustFind(splitList(found.Annotations[operationAnnotation])[0])
				schema := op.Response()
				if key := found.Annotations[itemsAnnotation]; key != "" {
					schema = op.Item(key)
				}
				for _, f := range strings.Split(strings.Fields(m[2][i+9:])[0], ",") {
					if err := schema.CheckField(f); err != nil {
						t.Errorf("%s: %v", file, err)
					}
				}
			}
		}
	}
}

func TestPublishedOperationsStayReadableOrDedicated(t *testing.T) {
	for _, op := range openapi.Operations() {
		_, err := readableOperation(op.ID)
		if op.ReadOnly() != (err == nil) {
			t.Errorf("%s: readable=%v, read-only=%v", op.ID, err == nil, op.ReadOnly())
		}
		if !strings.HasPrefix(op.Path, "/api/v1/") || slices.ContainsFunc([]string{"internal", "admin", "debug"}, func(s string) bool { return strings.Contains(op.Path, s) }) {
			t.Errorf("%s is not a public path: %s", op.ID, op.Path)
		}
	}
}

func TestParseAge(t *testing.T) {
	for in, want := range map[string]string{"90m": "1h30m0s", "7d": "168h0m0s", "2w": "336h0m0s"} {
		if d, err := parseAge(in); err != nil || d.String() != want {
			t.Errorf("%s: %v %v", in, d, err)
		}
	}
	for _, in := range []string{"", "-1h", "0s", "7", "d", "999999999d"} {
		if d, err := parseAge(in); err == nil {
			t.Errorf("%q accepted as %v", in, d)
		}
	}
}

func TestFrontMatter(t *testing.T) {
	d, err := parseDocument([]byte("\xef\xbb\xbf---\r\ntitle: T\r\ntags: [a, b]\r\n---\r\n\r\n# Body\r\n"))
	if err != nil || d.Title == nil || *d.Title != "T" || len(d.Tags) != 2 || d.Text != "# Body\n" {
		t.Errorf("%+v %v", d, err)
	}
	for _, plain := range []string{"# Only text", "---\nnot front matter\n---\nrest", "---\njust a rule"} {
		if d, err := parseDocument([]byte(plain)); err != nil || d.Text != plain {
			t.Errorf("%q: %+v %v", plain, d, err)
		}
	}
	if _, err := parseDocument([]byte("---\ntitel: typo\n---\nx")); err == nil {
		t.Error("a misspelled field must be reported")
	}
	b, _ := (&document{Title: d.Title, Text: "# x\n"}).render()
	if back, err := parseDocument(b); err != nil || back.Text != "# x\n" {
		t.Errorf("round trip: %+v %v", back, err)
	}
}

func TestMermaidTextCannotBreakOut(t *testing.T) {
	got := mermaidText("a\"] --> evil[\"<script>\n%%{init}%%`")
	if regexp.MustCompile("[\"\\[\\]<>`%{}\n]").MatchString(got) {
		t.Errorf("unsafe label: %s", got)
	}
}
