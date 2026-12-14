# Investigations

Reading needs `investigations:read`. Starting a pass needs `investigations:run`.

## Read

```bash
incidentflow investigation list --incident <incident-id> --compact -o json
incidentflow investigation summary <investigation-id> --compact -o json
incidentflow investigation get <investigation-id> --compact -o json
incidentflow investigation evidence <investigation-id> --compact -o json
incidentflow investigation evidence <investigation-id> <evidence-id> -o json
```

Start with `investigation summary`. List evidence compactly, then open the one or two items that matter: a single item can hold raw logs or metrics.

Other views: `incidentflow investigation timeline <investigation-id> --compact -o json` for events, and `incidentflow investigation graph <investigation-id> --mermaid` for a diagram of how events are connected.

## How sure is it?

- `causes.confirmed`: a person reviewed it, or the evidence was verified.
- `causes.suspected`: a hypothesis. Say "suspected" and give its evidence ids.
- `causes.ruled_out`: contradicted. Do not bring it up as a possibility.
- Evidence with status `failed` was not collected. It proves nothing either way.

## Wait for an answer

```bash
incidentflow investigation wait <investigation-id> --timeout 10m -o json
```

Returns when an assessment exists and no pass is running. Exit 9 means the time ran out, not that the investigation failed; exit 1 with `investigation_failed` means it failed.

## Start a new pass

Only when the user asks. It reads live cluster state in the background and updates the investigation.

```bash
incidentflow investigation recheck <investigation-id> --yes -o json
incidentflow investigation continue <investigation-id> --reason "look at DNS" --yes -o json
```

`recheck` asks whether the problem is still there; `continue` collects more evidence. Exit 6 means a pass is already running: wait for it. Never repeat these after a network error without checking `investigation get` first, the pass may have started.
