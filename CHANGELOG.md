# Changelog

## 0.2.0 (unreleased)

Needs a platform-api with Public API 1.1 for the new commands.

### Added

- `incident`, `investigation`, `knowledge` (alias `kb`), `integration`, `logs`, `status`, `doctor`, `api`, `schema`, `profile` and `skill`.
- `incident context`: everything stored about an incident in one request, with confirmed and suspected causes apart and a size limit.
- `cluster list`, `get`, `upgrade` and `wait`; `cluster status [cluster]`.
- `-o jsonl`, `--compact`, `--fields`, `--count`, `-q`, `--all`, `--since`, `--from`, `--to`.
- `--profile`, `--timeout`, `--no-color`, `--non-interactive`, `--debug`.
- Automatic retries of reads, within the limits the server sends.

### Changed

- Errors have their own exit codes. Before, every error was 1; scripts that check for non-zero keep working, scripts that check for exactly 1 do not.
- `--kube-context` replaces `--context` in `cluster`. `--context` still works.
- `completion` is hidden from the help. It still works.
- `logout` ends only the saved login and says when a token is still set in the environment.
- With `INCIDENTFLOW_API_URL` the environment follows the URL (`prod`, `dev`, `local` or `custom`). It used to stay `prod`, so `cluster install` could point a new agent at the production gateway.
- `cluster install` names the agent's resources after `--release`.
- `INCIDENTFLOW_API_TOKEN` is not sent when the profile in use points away from production and the command names no target: it stops with `ambiguous_environment`.

### Fixed

- API keys work: the CLI checked them with a route that accepts only browser sessions.
- `error.code` is no longer shown as `[REDACTED]`.
- Wrong flags with `-o json` are reported as JSON.
- Processes running at the same time no longer break the session when the token expires.
- `incident slack` lists say how many records there are and can be read page by page. The server used to cut them at 100 or 200 without a word.
- `cluster install --release <other name>` no longer waits for a Deployment that does not exist.
- Ctrl+C cancels the request and exits with 130.
