# incidentflow-cli

Official CLI for [IncidentFlow](https://incidentflow.io): read incidents, investigations, evidence and knowledge, automate them in scripts and CI, give AI agents safe and compact access, and install the Kubernetes Agent.

Documentation: <https://incidentflow.io/docs/cli>

---

## Install

```bash
brew install incidentflow-io/tap/incidentflow-cli
```

Every [release](https://github.com/IncidentFlow-io/incidentflow-cli/releases) also has archives for macOS and Linux (arm64, amd64) with checksums and build provenance.

## First steps

```bash
incidentflow login                               # opens the browser
incidentflow incident list --status active
incidentflow incident summary <incident-id>
incidentflow investigation list --incident <incident-id>
incidentflow knowledge search "coredns timeouts"
incidentflow doctor
```

For scripts, CI and AI agents:

```bash
export INCIDENTFLOW_API_TOKEN=...                # a personal API key, no login needed
incidentflow schema incident list --compact -o json
incidentflow incident context <incident-id> --compact -o json
incidentflow skill install --target claude       # or codex
```

---

## Requirements

| Tool | Version | Notes |
|---|---|---|
| Go | see `go.mod` | Only to build from source |
| Helm | 3.x | Only for `cluster install`, `upgrade`, `uninstall`, `diagnose` |
| Kubernetes | 1.24+ | Same commands; kubeconfig with cluster admin or equivalent permissions |

---

## Build from source

```bash
git clone https://github.com/incidentflow/incidentflow-cli.git
cd incidentflow-cli
make install
```

`make install` runs `GOWORK=off go install ./cmd/incidentflow` and places the binary in your `$GOPATH/bin` (usually `~/go/bin`). Make sure that directory is in your `$PATH`.

To build a binary without installing:

```bash
make build
# binary is at ./bin/incidentflow
```

To build manually:

```bash
GOWORK=off go build -o ./bin/incidentflow ./cmd/incidentflow
```

---

## Log in and choose a target

### Browser login

```bash
incidentflow login              # production  → https://api.incidentflow.io
incidentflow login --env dev    # dev         → https://dev-api.incidentflow.io
incidentflow login --env local  # localhost   → http://localhost:8000
```

The CLI opens your browser and shows a confirmation code. Approve the request
there; the CLI saves an access token and a refresh token to
`~/.incidentflow/config.yaml` (mode `0600`). The access token is refreshed
automatically when it expires; when the refresh token expires too, run
`incidentflow login` again.

`incidentflow logout` revokes the browser session on the server and removes
local credentials.

### API keys

Set a personal API key (`if_pat_...`) in the environment. Nothing is written to
disk, and no login is needed:

```bash
export INCIDENTFLOW_API_TOKEN="$KEY_FROM_YOUR_SECRET_STORE"
incidentflow whoami        # shows role and scopes
```

To save a key on a machine, pass it on stdin: `incidentflow login --token-stdin < "$TOKEN_FILE"`.

| Scope | Commands |
|---|---|
| `incidents:read` | `incident` |
| `investigations:read` / `investigations:run` | `investigation` / `investigation recheck`, `continue` |
| `knowledge:read` / `knowledge:write` | `knowledge` / `knowledge create`, `update` |
| `integrations:read` | `integration` |

`cluster` and `logs` need a browser login.

### Profiles

A profile is one IncidentFlow target with the credentials it issued. It is not a
Kubernetes context; that is always `--kube-context`.

```bash
incidentflow profile add dev --env dev
incidentflow login --profile dev
incidentflow incident list --profile dev
```

Credentials only go where they belong:

- A saved login goes only to the API that issued it.
- `INCIDENTFLOW_TOKEN` goes to the API of the profile in use, or to `INCIDENTFLOW_API_URL`. It wins over a saved login.
- `INCIDENTFLOW_API_TOKEN` goes to production, or to a target you named with `--profile`, `INCIDENTFLOW_PROFILE`, `INCIDENTFLOW_ENV` or `INCIDENTFLOW_API_URL`. If the profile in use points somewhere else and you named nothing, the command stops with `ambiguous_environment`. A saved login for the same API is used first.

---

## Output and logs

Every command follows the same contract, so it is safe to pipe into `jq` or
call from an AI agent:

| | `--output text` (default) | `--output json` / `-o json` |
|---|---|---|
| stdout | human-readable result | exactly one JSON document |
| stderr | progress, warnings, errors | errors only, as `{"error": {...}}` |
| prompts | yes, on a terminal | never — mutating commands need `--yes` |
| colors | on a terminal, unless `NO_COLOR` | never |
| exit code | see below | see below |

Lists also have `-o jsonl`, `--compact`, `--fields a,b.c`, `-q` (ids only) and
`--count`.

| Exit code | Meaning | Exit code | Meaning |
|---|---|---|---|
| 0 | success | 7 | rate limited |
| 1 | other error | 8 | network error |
| 2 | invalid arguments | 9 | timeout |
| 3 | not logged in | 10 | integration unavailable |
| 4 | no permission | 11 | plan limit |
| 5 | not found | 12 | `doctor` found a failure |
| 6 | conflict | 130 | interrupted |

`--log-format json` (or `INCIDENTFLOW_LOG_FORMAT=json`, the same variable the
platform services read) turns everything on stderr into JSON Lines in the
platform log format from `incidentflow-logging`:

```json
{"timestamp":"2026-11-29T10:00:00.123456Z","level":"info","event":"helm_release_installed","logger":"incidentflow.cli","service":"incidentflow-cli","command":"incidentflow cluster install","message":"Helm release installed","release":"incidentflow-k8s-agent","namespace":"incidentflow-agent","kube_context":"prod-eu-west-1"}
```

- `level` is `debug`, `info`, `warning` or `error`;
- `event` is a stable snake_case id (`login_succeeded`, `install_plan_ready`,
  `registration_token_created`, `cluster_online`, `cluster_deregistered`,
  `command_failed`, …); `message` is the human text;
- tokens, passwords, `Authorization` headers and `if_pat_` keys are redacted
  with the same rules as the platform.

Both flags combine: `-o json --log-format json` gives a JSON result on stdout
and JSON Lines on stderr.

---

## Installing an Agent into a cluster

Choose the target cluster explicitly with `--kube-context` (a kubeconfig context).
Without it the CLI uses the current context. The plan always shows the context
and API server before anything changes:

```bash
incidentflow cluster install --name production-eu-west-1 --kube-context prod-eu-west-1
```

```
Installing IncidentFlow Agent

✓ Kubernetes context: prod-eu-west-1
✓ Kubernetes API reachable
✓ Helm detected: v3.15.0
✓ Permissions verified
✓ Helm chart found

Installation Plan
  ...
  Kubernetes
    Context:         prod-eu-west-1
    Server:          https://k8s.prod.example.com
  ...

Install into context "prod-eu-west-1"? [y/N]: y

✓ Registration token created
✓ Helm release installed
✓ Deployment available
✓ Agent registered, heartbeat received

Cluster production-eu-west-1 is Online.
```

Without a terminal (CI, AI agents, `--output json`) the CLI never prompts:
review the plan with `--dry-run`, then re-run with `--yes`.

### Full install options

```bash
incidentflow cluster install \
  --name production-eu-west-1 \
  --kube-context prod-eu-west-1 \
  --display-name "Production EU West 1" \
  --namespace incidentflow-agent \
  --platform-url https://api.incidentflow.io \
  --gateway-url wss://gateway.incidentflow.io/agent-gateway/agents/ws \
  --chart oci://ghcr.io/incidentflow-io/charts/incidentflow-k8s-agent \
  --yes
```

| Flag | Default | Description |
|---|---|---|
| `--name` | *(required)* | Unique cluster identifier used in IncidentFlow |
| `--kube-context` | current context | Kubeconfig context to install into (also passed to Helm). `--context` is the deprecated spelling |
| `--display-name` | same as `--name` | Human-readable label shown in the UI |
| `--namespace` | `incidentflow-agent` | Kubernetes namespace to install into |
| `--release` | `incidentflow-k8s-agent` | Helm release name |
| `--platform-url` | API of the logged-in environment | IncidentFlow platform API URL |
| `--gateway-url` | gateway of the logged-in environment | Agent WebSocket gateway (`gateway.incidentflow.io` for prod, `gateway-dev.incidentflow.io` for dev; required for `--env local`) |
| `--chart` | `oci://ghcr.io/...` | Helm chart OCI reference |
| `--chart-version` | latest | Helm chart version |
| `--yes`, `-y` | `false` | Skip the confirmation (required without a terminal) |
| `--dry-run` | `false` | Show the plan and exit; no token is created, nothing changes |
| `--diff` / `--no-diff` | auto | Force or skip `helm diff` |
| `--print-command` | `false` | Print the equivalent Helm command (token masked) |

---

## Cluster status

List all registered clusters:

```bash
incidentflow cluster list
incidentflow cluster list -o json | jq '.items[] | {cluster_name, agent_status, connected}'
```

Check a specific cluster:

```bash
incidentflow cluster get production-eu-west-1
```

```
Cluster:        production-eu-west-1
Cluster ID:     cl_8f2c...
Agent status:   online
Last heartbeat: 12s ago
Agent version:  v0.1.0
Environment:    production
```

---

## Diagnostics

If an agent is not connecting or behaving unexpectedly:

```bash
incidentflow cluster diagnose --name production-eu-west-1 --kube-context prod-eu-west-1
```

Each check names where its data comes from:

- `local_helm` — Helm release status in the selected kubeconfig context
- `local_kubernetes` — Deployment readiness, pods (ready, restarts, reason), Warning events
- `platform_api` — what IncidentFlow reports: agent status, last heartbeat, version

The report flags a likely wrong context — for example, when the platform sees
the cluster online but the selected context has no agent release. The command
exits non-zero when the agent is not healthy; `-o json` returns the full report.

---

## Upgrade

```bash
incidentflow cluster upgrade production-eu-west-1 --kube-context prod-eu-west-1 --dry-run
incidentflow cluster upgrade production-eu-west-1 --kube-context prod-eu-west-1
```

Keeps the values and credentials of the Helm release.

---

## Uninstall and deregister

These are two separate actions:

| Command | Changes | Leaves |
|---|---|---|
| `cluster uninstall` | removes the Helm release from the selected context | the cluster registered in IncidentFlow |
| `cluster deregister` | removes the cluster from IncidentFlow and revokes its agent credentials | anything running in Kubernetes |

```bash
incidentflow cluster uninstall --name production-eu-west-1 --kube-context prod-eu-west-1
incidentflow cluster deregister --name production-eu-west-1
```

`cluster uninstall --revoke-credentials` does both. If the Helm release is
removed but deregistration fails, the command reports it and exits non-zero.
`deregister` asks for confirmation on a terminal; elsewhere pass `--yes`.

---

## Configuration files

| File | Content |
|---|---|
| `~/.incidentflow/config.yaml` | profile `default`, the same file as in every earlier version |
| `~/.incidentflow/profiles/<name>.yaml` | other profiles, same format |
| `~/.incidentflow/current-profile` | the name saved with `profile use` |

All have mode `0600`.

---

## MCP tool handlers (not a server yet)

`pkg/mcp` contains tool handlers that reuse the same installer code as the CLI.
**Nothing in this repository runs them as an MCP server yet**, so AI clients
cannot call them today. A local stdio MCP server would wrap `mcp.Registry`;
handlers already keep stdout clean for that.

| Handler | Equivalent CLI command |
|---|---|
| `incidentflow.install_cluster` | `cluster install --yes` |
| `incidentflow.cluster_status` | `cluster status --name` |
| `incidentflow.list_clusters` | `cluster status` |
| `incidentflow.uninstall_cluster` | `cluster uninstall` |
| `incidentflow.deregister_cluster` | `cluster deregister --yes` |
| `incidentflow.diagnose_cluster` | `cluster diagnose` |
| `incidentflow.upgrade_agent` | `helm upgrade --reuse-values` |

Mutating handlers do not prompt: the MCP client must get the user's approval
first. They all take an optional `kube_context`.

The hosted IncidentFlow MCP server (`mcp.incidentflow.io`) is a separate
service: it can read clusters through the platform, but it has no access to
your local kubeconfig and cannot install agents.

---

## Development

```bash
make check     # what CI runs: gofmt, vet, tests with the race detector
make docs      # regenerate docs/commands.json after changing a command
make bench     # measure the built binary against a local API
```

```
cmd/incidentflow/     entry point
internal/
  api/                HTTP client: auth, refresh, retries, errors
  cli/                commands; resource.go is the shared list and detail logic
  config/             profiles, credential binding, locking
  errs/               error kinds and exit codes
  helm/ kube/ install/  agent installation
  openapi/            embedded Public API document: paths, parameters, scopes, fields
  output/             stdout/stderr contract, tables, field selection, redaction
skills/incidentflow/  skill for AI agents, embedded in the binary
pkg/mcp/              tool handlers (library, no server)
tests/e2e/            tests that run the real binary
tests/bench/          benchmarks
docs/                 architecture and the generated command reference
```

`internal/openapi/v1.json` is a copy of the document exported by platform-api.
Commands take their parameters, allowed values and scopes from it. See
[docs/architecture/cli-evolution.md](docs/architecture/cli-evolution.md).

---

## Error messages

The CLI returns clear, actionable errors.

**Helm not installed:**
```
Helm is not installed.

Install Helm 3 and run again:
  https://helm.sh/docs/intro/install/
```

**No Kubernetes context:**
```
No Kubernetes context found.

Run:
  kubectl config get-contexts
  kubectl config use-context <context>
```

**Insufficient permissions:**
```
IncidentFlow could not create resources in the cluster.

Required permissions:
  - create namespaces
  - create deployments
  - create secrets
  - create serviceaccounts
  - create clusterroles
  - create clusterrolebindings
```

**Wrong or missing kubeconfig context:**
```
Kubernetes context "prod" not found in kubeconfig.

Run:
  kubectl config get-contexts
```

**Agent did not come Online:**
```
Agent was installed but did not become Online.

Run:
  incidentflow cluster diagnose --name production-eu-west-1
```
