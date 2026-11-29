# incidentflow-cli

Official CLI for [IncidentFlow](https://incidentflow.io) — install and manage Kubernetes Agents, check cluster status, and run diagnostics, all from your terminal or through an AI assistant.

---

## Overview

`incidentflow` is a single binary that:

- Authenticates with the IncidentFlow platform
- Detects your Kubernetes context and checks connectivity
- Creates a registration token via the platform API
- Installs the IncidentFlow Agent using Helm
- Waits for the deployment to roll out
- Confirms the cluster is **Online** in IncidentFlow

Every command can print machine-readable JSON (`--output json`) and write its logs as JSON Lines in the IncidentFlow platform log format (`--log-format json`), so scripts, CI and AI agents can use it the same way people do.

---

## Requirements

| Tool | Version | Notes |
|---|---|---|
| Go | 1.22+ | For building from source |
| Helm | 3.x | Must be in `$PATH` |
| kubectl | any | Kubeconfig must point to a target cluster |
| Kubernetes | 1.24+ | Cluster admin or equivalent permissions |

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

## Quick start

### 1. Verify the binary works

```bash
incidentflow --help
```

```
incidentflow is the official CLI for IncidentFlow.

Install and manage IncidentFlow Agents in Kubernetes clusters,
monitor cluster status, and interact with the IncidentFlow platform.

Usage:
  incidentflow [command]

Available Commands:
  cluster     Manage Kubernetes clusters
  login       Authenticate with IncidentFlow
  logout      Remove local credentials
  whoami      Show current authenticated user

Flags:
  -h, --help   help for incidentflow
```

### 2. Log in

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

For CI and scripts, use a Personal API Key (`if_pat_...`). Read it from stdin so
it never lands in shell history or the process list:

```bash
incidentflow login --workspace myworkspace --token-stdin < "$TOKEN_FILE"
```

Or skip `login` entirely with environment variables:

```bash
export INCIDENTFLOW_TOKEN=if_pat_xxx
export INCIDENTFLOW_WORKSPACE=myworkspace
```

`incidentflow logout` revokes the browser session on the server and removes
local credentials.

### 3. Verify authentication

```bash
incidentflow whoami
```

```
Email:       you@example.com
Workspace:   myworkspace
Environment: prod
App URL:     https://app.incidentflow.io
API URL:     https://api.incidentflow.io
```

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
| exit code | non-zero on error | non-zero on error |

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

Choose the target cluster explicitly with `--context` (a kubeconfig context).
Without it the CLI uses the current context. The plan always shows the context
and API server before anything changes:

```bash
incidentflow cluster install --name production-eu-west-1 --context prod-eu-west-1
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
  --context prod-eu-west-1 \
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
| `--context` | current context | Kubeconfig context to install into (also passed to Helm as `--kube-context`) |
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
incidentflow cluster status
incidentflow cluster status -o json | jq '.items[] | {cluster_name, agent_status, connected}'
```

Check a specific cluster:

```bash
incidentflow cluster status --name production-eu-west-1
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
incidentflow cluster diagnose --name production-eu-west-1 --context prod-eu-west-1
```

Each check names where its data comes from:

- `local_helm` — Helm release status in the selected kubeconfig context
- `local_kubernetes` — Deployment readiness, pods (ready, restarts, reason), Warning events
- `platform_api` — what IncidentFlow reports: agent status, last heartbeat, version

The report flags a likely wrong context — for example, when the platform sees
the cluster online but the selected context has no agent release. The command
exits non-zero when the agent is not healthy; `-o json` returns the full report.

---

## Uninstall and deregister

These are two separate actions:

| Command | Changes | Leaves |
|---|---|---|
| `cluster uninstall` | removes the Helm release from the selected context | the cluster registered in IncidentFlow |
| `cluster deregister` | removes the cluster from IncidentFlow and revokes its agent credentials | anything running in Kubernetes |

```bash
incidentflow cluster uninstall --name production-eu-west-1 --context prod-eu-west-1
incidentflow cluster deregister --name production-eu-west-1
```

`cluster uninstall --revoke-credentials` does both. If the Helm release is
removed but deregistration fails, the command reports it and exits non-zero.
`deregister` asks for confirmation on a terminal; elsewhere pass `--yes`.

---

## Configuration file

Stored at `~/.incidentflow/config.yaml` (mode `0600`):

```yaml
env: prod
app_url: https://app.incidentflow.io
api_url: https://api.incidentflow.io
workspace: myworkspace
token: <access token or if_pat_ key>
refresh_token: <browser logins only>
```

Environment variables override the config file (prefix `INCIDENTFLOW_`):
`INCIDENTFLOW_TOKEN`, `INCIDENTFLOW_WORKSPACE`, `INCIDENTFLOW_API_URL`,
`INCIDENTFLOW_ENV`. `INCIDENTFLOW_LOG_FORMAT=json` enables JSON logs.

---

## Help for any command

Every command and subcommand accepts `--help`:

```bash
incidentflow --help
incidentflow cluster --help
incidentflow cluster install --help
incidentflow cluster status --help
incidentflow cluster diagnose --help
incidentflow cluster uninstall --help
incidentflow cluster deregister --help
```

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

## Repository structure

```
incidentflow-cli/
  cmd/incidentflow/       main.go entry point
  internal/
    api/                  Platform API client (auth, tokens, agents)
    cli/                  Cobra commands (login, cluster install/status/...)
    config/               ~/.incidentflow/config.yaml
    helm/                 Helm client (upgrade, uninstall, status)
    install/              Core installer — single source of truth
    kube/                 Kubernetes client (context, RBAC check, rollout wait)
    output/               stdout/stderr contract, JSON output, platform-format JSON logs
  pkg/mcp/                MCP tool handlers (library, no server yet)
  Makefile
```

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
