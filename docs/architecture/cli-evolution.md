# CLI architecture

How the CLI is built since 0.2.0, why, and what is left. User documentation is on
<https://incidentflow.io/docs/cli>.

## Shape

```
person, script, AI agent
        │
   incidentflow (Go, one binary)
        │  HTTPS, Public API v1
   platform-api ── shared services ── PostgreSQL, Qdrant, integrations
        │
   incidentflow-mcp (a separate client of the same services)
```

The CLI never calls the MCP server, internal routes or a database.

| Decision | Reason |
|---|---|
| The public OpenAPI document is embedded (`internal/openapi/v1.json`) | One source for paths, parameters, allowed values, scopes and fields. No generated client to maintain. |
| Response JSON is passed through, only text tables know fields | New API fields appear without a release. |
| Lists and details share `internal/cli/resource.go` | Paging, `--fields`, `--compact`, `--count`, `-q` and formats behave the same everywhere. |
| Commands are described by annotations, checked by `contract_test.go` | `schema`, the reference on the site and the AI skill cannot drift from the commands. |
| Profiles are files with the format of the old `config.yaml` | No migration; older versions still read `default`. |

## Rules that must hold

- **Output.** With `-o json` stdout has exactly one document and errors go to stderr. Exit codes are listed in the README.
- **Credentials.** A stored login goes only to the API that issued it. `internal/config/matrix_test.go` checks 1200 combinations of profile, environment, URL and token.
- **Refresh.** Refresh tokens work once, so one process refreshes under a file lock and the others read its result.
- **Filters.** The server lists the filters it applied in `X-IncidentFlow-Applied-Filters`. When a requested filter is not confirmed the command fails with `unsupported_by_server`. Filters of the first API version (`status`, `limit`, `offset`) need no confirmation.
- **Retries.** Only reads: 429, 502, 503, 504 and network errors, up to three attempts.
- **Writes.** `investigation recheck` and `continue` ask first and are never retried. Knowledge is always private to the workspace.

## Coverage of the MCP tools

| MCP tool | CLI | Status |
|---|---|---|
| `incidentflow_capabilities` | `schema` | done |
| `incidentflow_status` | `status` | done |
| `incidentflow_integrations_status` | `integration list`, `integration status` | done |
| `private_knowledge_search` | `knowledge search` | done |
| `knowledge_get` | `knowledge get` | done |
| `knowledge_upsert` | `knowledge create`, `knowledge update` | done, private scope only |
| `investigation_list` | `investigation list` | done |
| `investigation_get` | `investigation get`, `summary`, `evidence` | done |
| `investigation_continue` | `investigation continue` | done |
| `investigation_recheck` | `investigation recheck` | done |
| `incident_summary` | `incident summary`, `incident context` | done, own contract |
| `logs_list_sources` | `logs sources` | done, browser login only |
| `logs_query` | `logs query` | done, browser login only |
| `k8s_connection_health` | `integration status kubernetes`, `doctor` | state only |
| `argocd_connection_health` | `integration status argocd`, `doctor` | state only |
| `grafana_connection_health` | `integration status grafana`, `doctor` | state only |
| `k8s_list_namespaces`, `k8s_list_pods`, `k8s_get_pod_logs`, `k8s_list_events`, `k8s_list_deployments`, `k8s_list_services`, `k8s_inspect_pod`, `k8s_overview`, `k8s_workload` | – | not planned: repeats `kubectl`; no public API |
| `argocd_list_applications`, `argocd_get_application`, `argocd_get_application_resources`, `argocd_find_recent_deployments`, `argocd_analyze_application` | – | not planned: repeats `argocd`; no public API |
| `grafana_list_dashboards`, `grafana_get_dashboard`, `grafana_metrics_query`, `grafana_get_panel_view`, `analyze_dashboard_health` | – | backlog: no public API |
| `slack_alerts_list`, `slack_alert_thread`, `correlate_alerts` | `incident slack threads` covers linked threads | backlog: no public API |
| `external_status_check`, `public_knowledge_search`, `integration_guide` | – | backlog: no public API |

## Release order

1. Deploy platform-api. Old CLIs keep working: every change there is additive.
2. Deploy the web app, so that keys with the new scopes can be created.
3. Release the CLI.
4. Publish the documentation, which describes 0.2.0.

Against an older API the new commands answer with "not found" or `unsupported_by_server`, never with unfiltered data.

## Known limits

- API keys are accepted for incidents, investigations, knowledge and integrations. `cluster` and `logs` need a browser login.
- Only personal keys work. Workspace keys are refused by the Public API.
- Keys that already had `integrations:read` (reserved before) can now read the integration status.
- The lists of Slack threads and decisions are capped by the server at 100 and 200 without saying so.
- Windows is not released. CI is set up to smoke-test the binary there (`tests/smoke.sh`), but that job has not run yet.
