# Output contract

- `-o json`: exactly one JSON document on stdout. On failure stdout is empty, the error is JSON on stderr and the exit code is not zero.
- `-o jsonl`: lists only, one item per line.
- `--compact`: JSON on one line with the fields most useful to a script. Needs `-o json` or `-o jsonl`.
- `--fields a,b.c`: only these fields, in this order. An unknown field is an error that names the closest match.
- `-q`: full ids, one per line. `--count`: only the number of matches.
- `--count`, `-q`, `--fields` and `--compact` cannot be combined.
- Lists: `{"items": [...], "pagination": {"limit", "offset", "returned", "total", "has_more"}}`. `total` is null when the server does not count.
- Text in JSON keeps its value; control characters are escaped.

## Errors

```json
{"error": {"code": "forbidden", "kind": "PERMISSION_DENIED", "message": "...", "request_id": "...", "retryable": false}}
```

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | Success, also when nothing matched | |
| 1 | Other error | Report `message` and `request_id` |
| 2 | Invalid arguments | Check `incidentflow schema` |
| 3 | Not logged in, or the login expired | Ask the user to log in |
| 4 | No permission or scope | Report which one; do not look for a way around |
| 5 | Not found in this workspace | Check the id and the profile |
| 6 | Conflict with the current state | Read the state again |
| 7 | Rate limited | Wait `retry_after` seconds |
| 8 | Network error | |
| 9 | Timeout | |
| 10 | A connected service is unavailable | Say that the data is missing, not empty |
| 11 | Plan limit | Tell the user |
| 12 | `doctor` found a failure | Read the failed checks |
| 130 | Interrupted | |

Reads are already retried for temporary failures. Do not add your own loop.

`unsupported_by_server` means the server is older than the CLI and did not confirm a filter. The CLI refuses to show unfiltered data as if it were filtered.
