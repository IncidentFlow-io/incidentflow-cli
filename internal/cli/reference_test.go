package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/spf13/pflag"
)

// docs/commands.json describes every command for the documentation site, which
// renders its command reference from it. This test fails when it is stale;
// `make docs` updates it.
func TestCommandReferenceIsCurrent(t *testing.T) {
	type command struct {
		commandSchema
		Group    string `json:"group"`
		Long     string `json:"long,omitempty"`
		Examples string `json:"examples,omitempty"`
	}
	titles := map[string]string{}
	groups := []string{}
	for _, g := range rootCmd.Groups() {
		titles[g.ID] = g.Title[:len(g.Title)-1]
		groups = append(groups, titles[g.ID])
	}
	doc := struct {
		APIVersion  string                `json:"api_version"`
		Groups      []string              `json:"groups"`
		GlobalFlags map[string]flagSchema `json:"global_flags"`
		Commands    []command             `json:"commands"`
	}{openapi.Version(), groups, map[string]flagSchema{}, nil}
	rootCmd.PersistentFlags().VisitAll(func(f *pflag.Flag) { doc.GlobalFlags[f.Name] = describeFlag(f, nil, false, false) })
	for _, c := range leafCommands(rootCmd) {
		top := c
		for top.Parent() != rootCmd {
			top = top.Parent()
		}
		s := describe(c, false)
		s.Output = nil // the API reference and `schema` describe the fields
		doc.Commands = append(doc.Commands, command{s, titles[top.GroupID], c.Long, c.Example})
	}
	var want bytes.Buffer
	enc := json.NewEncoder(&want)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		t.Fatal(err)
	}
	const path = "../../docs/commands.json"
	if os.Getenv("UPDATE_DOCS") != "" {
		if err := os.WriteFile(path, want.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Errorf("docs/commands.json is stale (%v): run `make docs` and commit the result", err)
	}
}
