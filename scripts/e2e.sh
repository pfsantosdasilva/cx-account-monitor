#!/usr/bin/env bash
# Local end-to-end regression gate: telemetry -> API -> queue.
# Usage: make e2e   (E2E_KEEP=1 keeps the compose stack running afterwards)
set -euo pipefail
cd "$(dirname "$0")/.."

export GOFLAGS="${GOFLAGS:--p=1}"
# Defaults from .env.example, overridden by a local .env if there is one.
unset AWS_PROFILE AWS_SESSION_TOKEN
set -a
. ./.env.example
# shellcheck disable=SC1091
[ -f .env ] && . ./.env
set +a

addr="${HTTP_ADDR:-127.0.0.1:8080}"
[[ "$addr" != :* ]] || addr="127.0.0.1$addr"
base="http://$addr"

# Checked before the cleanup trap exists, so a running `make dev` is left alone.
if curl -s -o /dev/null --max-time 2 "$base/healthz"; then
  echo "e2e FAIL: something already listens on $addr (stop 'make dev' first)" >&2
  exit 1
fi

tmp="$(mktemp -d)"
api_pid=""
result=FAIL

cleanup() {
  local rc=$?
  if [ -n "$api_pid" ]; then
    kill "$api_pid" 2>/dev/null || true
    wait "$api_pid" 2>/dev/null || true
  fi
  [ $rc -eq 0 ] || { echo "--- api log"; tail -n 15 "$tmp/api.log" 2>/dev/null || true; }
  rm -rf "$tmp"
  [ "${E2E_KEEP:-}" = 1 ] || docker compose down -v >/dev/null 2>&1 || true
  echo "e2e: $result"
  exit $rc
}
trap cleanup EXIT

pass() { echo "e2e PASS: $*"; }
fail() { echo "e2e FAIL: $*" >&2; exit 1; }

http_code() { curl -s -o /dev/null --max-time 10 -w '%{http_code}' "$@"; }

expect_code() { # name want curl-args...
  local name="$1" want="$2" code
  shift 2
  code="$(http_code "$@")" || fail "$name: request failed"
  [ "$code" = "$want" ] || fail "$name: expected $want, got $code"
  pass "$name ($code)"
}

start_stack() {
  # The stack is removed with its volumes at the end, so every run starts clean.
  docker compose up -d --wait
  go build -o "$tmp/localsetup" ./cmd/localsetup
  go build -o "$tmp/api" ./cmd/api
  go build -o "$tmp/emittelemetry" ./cmd/emittelemetry
  "$tmp/localsetup" >/dev/null
}

start_api() {
  "$tmp/api" >"$tmp/api.log" 2>&1 &
  api_pid=$!
  for _ in $(seq 30); do
    curl -fs -o /dev/null --max-time 2 "$base/healthz" && return
    kill -0 "$api_pid" 2>/dev/null || fail "api exited early"
    sleep 1
  done
  fail "/healthz not ready after 30s"
}

step_health() {
  expect_code "/healthz" 200 "$base/healthz"
  expect_code "/readyz" 200 "$base/readyz"
}

step_emit() {
  local out
  out="$("$tmp/emittelemetry" -url "$base" -n 5)" || fail "emit 5 events: $out"
  [ "$out" = '202 {"accepted":5}' ] || fail "emit 5 events: unexpected reply: $out"
  pass "emit 5 events (202)"
}

queue_depth() {
  curl -fs --max-time 10 "${SQS_ENDPOINT%/}/000000000000/$TELEMETRY_QUEUE_NAME?Action=GetQueueAttributes&AttributeName.1=ApproximateNumberOfMessages" |
    tr -d ' \n' |
    sed -n 's|.*<Name>ApproximateNumberOfMessages</Name><Value>\([0-9]*\)</Value>.*|\1|p'
}

step_queue_depth() { # want
  local depth
  depth="$(queue_depth)" || fail "queue depth: request failed"
  [ "$depth" = "$1" ] || fail "queue depth: expected $1, got '$depth'"
  pass "queue depth == $1"
}

step_unauthorized() {
  expect_code "POST without token" 401 -X POST -H 'Content-Type: application/json' -d '{}' "$base/v1/events"
}

start_stack
start_api
step_health
step_emit
step_queue_depth 5
step_unauthorized

result=PASS
