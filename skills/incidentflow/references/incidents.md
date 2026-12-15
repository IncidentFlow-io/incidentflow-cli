# Incidents

Scope `incidents:read`. All commands here only read.

## Find

```bash
incidentflow incident list --status active --compact -o json
incidentflow incident list --severity sev1 --since 24h --compact -o json
incidentflow incident list --service payments --range 7d --fields id,title,severity,opened_at -o json
incidentflow incident list --status active --count
```

- `--severity` is `sev1`, `sev2`, `sev3` or `unknown`. `sev1` is the most severe.
- `--status active` means not resolved. `--status attention` means someone should look.
- Time filters use the time the incident opened: `--since 7d`, or `--from` and `--to` in RFC 3339. The start is included, the end is not.
- `pagination.total` is the number of matches, `pagination.returned` is what you got.

## Understand

| Question | Command |
| --- | --- |
| What is going on and what to do next? | `incidentflow incident summary <incident-id> --compact -o json` |
| Everything needed to act, within a size limit | `incidentflow incident context <incident-id> --compact -o json` |
| What happened in order? | `incidentflow incident timeline <incident-id> --limit 50 --compact -o json` |
| What did a person confirm? | `incidentflow incident review <incident-id> -o json` |
| What did the team agree on in Slack? | `incidentflow incident slack decisions <incident-id> -o json` |
| What evidence can support a decision? | `incidentflow incident slack evidence <incident-id> -o json` |
| What was saved for next time? | `incidentflow incident memory <incident-id> -o json` |

## Write a report

1. `incidentflow incident context <incident-id> --max-bytes 32768 -o json`
2. Add `incident timeline` or a single evidence item only if a claim needs it.
3. Keep confirmed causes, hypotheses and open questions in separate sections. Cite ids.

## Export for local analysis

```bash
incidentflow incident list --range 30d --all -o jsonl > incidents.jsonl
jq -r '[.severity, .primary_service_ref] | @tsv' incidents.jsonl | sort | uniq -c
```

`--all` reads page by page. Tell the user where the file is: it holds private operational data.
