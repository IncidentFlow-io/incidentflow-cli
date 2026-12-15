package cli

import (
	"strings"
	"testing"
)

func TestRootHelpListsCommandsAndFlagsInOrder(t *testing.T) {
	env(t)
	want := `Authentication:
  login         Authenticate with IncidentFlow
  logout        Revoke the current session
  whoami        Show current authenticated user
  profile       Manage IncidentFlow targets and their credentials

Platform:
  status        Show the connection, account and workspace in use
  integration   Inspect integrations
  doctor        Diagnose configuration and connectivity

Operations:
  incident      Explore incidents and evidence
  investigation Inspect and manage investigations
  knowledge     Search and manage knowledge
  logs          Query logs through connected sources
  cluster       Manage Kubernetes clusters

Automation:
  api           Read any published API operation
  schema        Describe commands for scripts and AI agents
  skill         Install the IncidentFlow skill for AI agents
  version       Show CLI version

Flags:
  -h, --help                Show help
  -v, --version             Show version
  -o, --output string       Output format: text, json; lists also jsonl (default "text")
      --profile string      IncidentFlow profile for this command
      --timeout duration    Limit for the whole command, e.g. 30s
      --log-format string   Log format: text, json
      --no-color            Disable colors
      --non-interactive     Never prompt or open a browser
      --debug               Log HTTP requests to stderr
`
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {}} {
		r := run(t, args...)
		if r.err != nil || !strings.Contains(r.all(), want) {
			t.Errorf("%v: err=%v output:\n%s", args, r.err, r.all())
		}
	}
}

func TestHelpForSubcommandStillWorks(t *testing.T) {
	env(t)
	for _, args := range [][]string{{"help", "cluster"}, {"cluster", "--help"}} {
		r := run(t, args...)
		if r.err != nil || !strings.Contains(r.all(), "incidentflow cluster [command]") {
			t.Errorf("%v: err=%v output:\n%s", args, r.err, r.all())
		}
	}
}

func TestCompletionWorksButIsNotListed(t *testing.T) {
	env(t)
	r := run(t, "completion", "zsh")
	if r.err != nil {
		t.Errorf("err=%v", r.err)
	}
	if r := run(t, "--help"); strings.Contains(r.all(), "completion") {
		t.Errorf("completion is listed:\n%s", r.all())
	}
}
