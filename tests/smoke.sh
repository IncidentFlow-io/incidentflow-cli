#!/bin/sh
# Checks a built binary on a clean machine: no Go, no network, no IncidentFlow.
# Usage: tests/smoke.sh path/to/incidentflow
set -eu
bin=$1
HOME=$(mktemp -d)
export HOME
if command -v cygpath >/dev/null; then # Windows looks for the home elsewhere
	USERPROFILE=$(cygpath -w "$HOME")
	export USERPROFILE
fi
unset INCIDENTFLOW_TOKEN INCIDENTFLOW_API_TOKEN INCIDENTFLOW_API_URL INCIDENTFLOW_PROFILE 2>/dev/null || true
cd "$HOME"
trap 'rm -rf "$HOME"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
# expect CODE ARGS...: run the binary and check its exit code.
expect() {
	want=$1; shift
	code=0
	"$bin" "$@" >out 2>err </dev/null || code=$?
	[ "$code" = "$want" ] || fail "'$*' exited $code, want $want: $(cat err)"
}

expect 0 version -o json
grep -q '"os"' out || fail "version has no os"
[ ! -s err ] || fail "version wrote to stderr"
expect 0 --help
expect 0 schema --compact -o json
expect 0 completion bash
expect 2 incident list --limit 0
expect 2 no-such-command -o json
[ ! -s out ] || fail "an error wrote to stdout"
grep -q '"error"' err || fail "the error is not JSON"
! grep -q "$(printf '\033')" out err || fail "ANSI codes without a terminal"
expect 3 incident list -o json

# Nothing listens on port 9: a network error, no token in the message.
INCIDENTFLOW_API_URL=http://127.0.0.1:9
INCIDENTFLOW_API_TOKEN=if_pat_smoke-secret
export INCIDENTFLOW_API_URL INCIDENTFLOW_API_TOKEN
code=0
"$bin" whoami --timeout 5s -o json --debug >out 2>err </dev/null || code=$?
[ "$code" != 0 ] || fail "whoami succeeded without a server"
! grep -q smoke-secret out err || fail "the token was printed"
[ ! -e "$HOME/.incidentflow/config.yaml" ] || fail "a token from the environment was saved"
echo "smoke test passed: $("$bin" version | head -n 1)"
