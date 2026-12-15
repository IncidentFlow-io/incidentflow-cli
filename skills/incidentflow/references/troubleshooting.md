# Troubleshooting

Start with `incidentflow doctor -o json`. It only reads. Each check has a status and, if something is wrong, what to do about it.

| Symptom | Next step |
| --- | --- |
| Exit 3, `not_logged_in` | The user runs `incidentflow login`, or sets an API key in their shell |
| Exit 2, `ambiguous_environment` | An API key is set but the environment is not clear. Add `--profile <name>` |
| Exit 4 | `incidentflow whoami -o json` shows role and scopes. The user decides whether to issue another key |
| Exit 5 for an id you know | Wrong workspace or environment: `incidentflow status -o json` |
| Exit 7 | Wait `retry_after` seconds, then ask for less |
| Exit 10 | `incidentflow integration list -o json` shows what is down |
| `unsupported_by_server` | Leave the filter out, and tell the user the result is not filtered |
| Agent offline | `incidentflow cluster diagnose --name <cluster> --kube-context <context> -o json` |

When you report a problem, include the command, the exit code, `code` and `request_id`. Never include tokens or the contents of `~/.incidentflow`.
