#!/usr/bin/env bash
# Local end-to-end regression gate: telemetry -> API -> queue -> worker -> metrics -> incidents.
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
# The archive of this run only, removed with the rest of tmp.
export ARCHIVE_DIR="$tmp/archive" ARCHIVE_BUCKET=""
# The built-in rules, whatever a local .env says.
export ALERT_RULES="" INCIDENT_COOLDOWN=30m
# Events stay on the local queue: never a real bus.
export EVENT_BUS_NAME=""
export SIM_DAILY_CAP=3000
export ANALYTICS_DAILY_CAP=500
api_pid=""
worker_pid=""
result=FAIL

cleanup() {
  local rc=$?
  local pid log
  for pid in $api_pid $worker_pid; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ $rc -ne 0 ]; then
    for log in api worker evaluator simulator-evaluator simschedule; do
      echo "--- $log log"
      tail -n 15 "$tmp/$log.log" 2>/dev/null || true
    done
  fi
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
  # Built before the stack starts: linking takes enough memory to push the
  # containers into swap on a small machine, and they then miss their deadlines.
  go build -o "$tmp/" ./cmd/...
  # The stack is removed with its volumes at the end, so every run starts clean.
  docker compose up -d --wait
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
  local try code
  for try in $(seq 15); do
    code="$(http_code "$base/readyz")" || code=000
    [ "$code" != 200 ] || break
    sleep 1
  done
  [ "$code" = 200 ] || fail "/readyz: expected 200, got $code after $try tries"
  pass "/readyz (200, try $try)"
}

step_emit() {
  local out
  out="$("$tmp/emittelemetry" -url "$base" -n 5)" || fail "emit 5 events: $out"
  [ "$out" = '202 {"accepted":5}' ] || fail "emit 5 events: unexpected reply: $out"
  pass "emit 5 events (202)"
}

# Messages waiting plus messages received but not yet deleted.
queue_depth() {
  curl -fs --max-time 10 "${SQS_ENDPOINT%/}/000000000000/$TELEMETRY_QUEUE_NAME?Action=GetQueueAttributes&AttributeName.1=ApproximateNumberOfMessages&AttributeName.2=ApproximateNumberOfMessagesNotVisible" |
    tr -d ' \n' |
    grep -o '<Value>[0-9]*</Value>' |
    awk -F'[<>]' '{sum += $3; n++} END {if (n != 2) exit 1; print sum}'
}

step_queue_depth() { # want
  local depth
  depth="$(queue_depth)" || fail "queue depth: request failed"
  [ "$depth" = "$1" ] || fail "queue depth: expected $1, got '$depth'"
  pass "queue depth == $1"
}

start_worker() {
  "$tmp/worker" >"$tmp/worker.log" 2>&1 &
  worker_pid=$!
}

wait_queue_empty() {
  local depth=""
  for _ in $(seq 30); do
    kill -0 "$worker_pid" 2>/dev/null || fail "worker exited early"
    depth="$(queue_depth)" || fail "queue depth: request failed"
    if [ "$depth" = 0 ]; then
      pass "worker drained the queue"
      return
    fi
    sleep 1
  done
  fail "queue not empty after 30s (depth $depth)"
}

step_duplicates() {
  local out peek total seen
  account="acct-e2e-$(date +%s)" # global: step_archive reads it
  out="$("$tmp/emittelemetry" -url "$base" -account "$account" -n 5 -dup)" || fail "emit duplicates: $out"
  [ "$out" = $'202 {"accepted":5}\n202 {"accepted":5}' ] || fail "emit duplicates: unexpected reply: $out"
  pass "emit 5 events twice (202, 202)"
  wait_queue_empty
  peek="$("$tmp/metricspeek" -account "$account")" || fail "metricspeek failed"
  total="$(sed -n 's/.*"kind":"minute".*"total":\([0-9]*\).*/\1/p' <<<"$peek" | awk '{sum += $1} END {print sum + 0}')"
  seen="$(sed -n 's/.*"kind":"meta".*"events_total":\([0-9]*\).*/\1/p' <<<"$peek")"
  [ "$total" = 5 ] && [ "$seen" = 5 ] ||
    fail "duplicates: minute totals $total, events_total $seen, want 5 and 5"
  pass "duplicates counted once (10 messages, 5 events)"
}

step_archive() {
  local files lines ranking
  files="$(find "$ARCHIVE_DIR" -type f -name '*.jsonl.gz' 2>/dev/null | wc -l)"
  [ "$files" -ge 1 ] || fail "archive: no .jsonl.gz under $ARCHIVE_DIR"
  # At least once: the 5 events and their 5 redeliveries.
  lines="$(find "$ARCHIVE_DIR" -type f -name '*.jsonl.gz' -exec zcat {} + | grep -c "\"account_id\":\"$account\"")" ||
    fail "archive: no events of $account"
  [ "$lines" -ge 10 ] || fail "archive: $lines lines of $account, want at least 10"
  pass "raw archive holds the events ($lines lines, $files files)"
  ranking="$("$tmp/metricspeek" -top-errors 1d)" || fail "metricspeek -top-errors failed"
  grep -q "\"account_id\":\"$account\"" <<<"$ranking" || fail "top errors: $account not listed: $ranking"
  pass "top errors lists the account"
}

# A spike of errors, two minutes ago so that its minute is complete, is one
# incident however often it is evaluated.
step_incident() {
  local spike out run opened
  spike="acct-e2e-spike-$(date +%s)"
  out="$("$tmp/emittelemetry" -url "$base" -account "$spike" -n 20 -status error -ago 2m)" ||
    fail "emit spike: $out"
  [ "$out" = '202 {"accepted":20}' ] || fail "emit spike: unexpected reply: $out"
  pass "emit a spike of 20 errors (202)"
  wait_queue_empty
  : >"$tmp/evaluator.log"
  for run in 1 2; do
    "$tmp/evaluator" -once >>"$tmp/evaluator.log" 2>&1 || fail "evaluator run $run failed"
  done
  opened="$(grep '"msg":"incident opened"' "$tmp/evaluator.log" |
    grep "\"account_id\":\"$spike\"" | grep -c '"rule_id":"error-rate"')" || true
  [ "$opened" = 1 ] || fail "incidents: $opened error-rate incidents opened over two runs, want 1"
  pass "two evaluator runs over one spike opened one incident"
  step_announced "$spike"
  step_analytics "$spike"
}

step_analytics() { # account
  local day today reply url="$base/v1/analytics/top-errors"
  today="$(date -u +%F)"
  day="$(date -u -d '2 minutes ago' +%F)" # the spike's day, today except just after midnight
  reply="$(curl -fs --max-time 10 "$url?from=$day&to=$today")" || fail "analytics: request failed"
  jq -e --arg a "$1" 'any(.accounts[]; .account_id == $a)' <<<"$reply" >/dev/null ||
    fail "analytics: $1 not listed: $reply"
  pass "analytics lists the spike account"
  expect_code "analytics with reversed dates" 400 \
    "$url?from=$today&to=$(date -u -d yesterday +%F)"
}

# Takes every message off the local bus queue, one envelope per line.
bus_messages() {
  local reply bodies url="${SQS_ENDPOINT%/}/000000000000/$BUS_OUT_QUEUE_NAME"
  while :; do
    reply="$(curl -fs --max-time 10 "${SQS_ENDPOINT%/}/" \
      -H 'Content-Type: application/x-amz-json-1.0' -H 'X-Amz-Target: AmazonSQS.ReceiveMessage' \
      -d "{\"QueueUrl\":\"$url\",\"MaxNumberOfMessages\":10,\"WaitTimeSeconds\":1}")" || return 1
    bodies="$(jq -r '.Messages[]?.Body' <<<"$reply")" || return 1
    [ -n "$bodies" ] || return 0
    printf '%s\n' "$bodies"
  done
}

step_announced() { # account
  local id events opened total matching
  id="$(grep '"msg":"incident opened"' "$tmp/evaluator.log" | grep "\"account_id\":\"$1\"" |
    grep '"rule_id":"error-rate"' | sed -n 's/.*"incident_id":"\([^"]*\)".*/\1/p')"
  [ -n "$id" ] || fail "announcement: no incident_id in the evaluator log"
  opened="$(grep '"msg":"incident opened"' "$tmp/evaluator.log" | grep -c "\"account_id\":\"$1\"")"
  events="$(bus_messages)" || fail "announcement: cannot read the local bus queue"
  # The spike opens other incidents too (latency), each with its own event.
  total="$(jq -s --arg a "$1" '[.[] | select(.detail.account_ids == [$a])] | length' <<<"$events")"
  [ "$total" = "$opened" ] || fail "announcement: $total events for $opened incidents of $1"
  matching="$(jq -s --arg id "$id" '[.[] | select(.detail.incident_id == $id and
    .source == "cx.incident-service" and ."detail-type" == "incident.detected")] | length' <<<"$events")"
  [ "$matching" = 1 ] || fail "announcement: $matching incident.detected events of $id, want 1"
  pass "the incident was announced once on the local bus"
}

# The three scenarios, each on accounts of its own: after one evaluator run only
# the spiked and the silent account have incidents. The simulator sends whole
# minutes that are already over, so this does not depend on when it runs.
step_simulator() {
  local run scenario minutes out opened got want log="$tmp/simulator-evaluator.log"
  run="e2e$(date +%s)"
  for scenario in normal:5 spike:10 silent:18; do
    minutes="${scenario#*:}"
    scenario="${scenario%:*}"
    out="$("$tmp/simulator" -url "$base" -scenario "$scenario" -minutes "$minutes" \
      -accounts 2 -per-minute 8 -prefix "$run-$scenario-")" || fail "simulate $scenario: $out"
    grep -q ' failed=0 ' <<<"$out" || fail "simulate $scenario: $out"
    pass "simulate $scenario: $out"
  done
  wait_queue_empty
  "$tmp/evaluator" -once >"$log" 2>&1 || fail "evaluator run over the simulation failed"
  # "account rule" of every incident of a simulated account.
  opened="$(grep '"msg":"incident opened"' "$log" | grep "\"account_id\":\"$run-")" || fail "simulation: no incident"
  got="$(sed -n 's/.*"account_id":"\([^"]*\)".*"rule_id":"\([^"]*\)".*/\1 \2/p' <<<"$opened" | LC_ALL=C sort)"
  # A spike is slow as well as failing, so it breaches the latency rule too.
  want="$run-silent-001 inactivity
$run-spike-001 error-rate
$run-spike-001 latency-p95"
  [ "$got" = "$want" ] || fail "simulation: incidents opened: $got"
  pass "simulation: one error-rate incident for the spike, one inactivity for the silence, none for normal traffic"
  step_read_api "$run-spike-001"
}

# The public reads, with no token. Polled because a snapshot is cached for 10s.
step_read_api() { # alerting account
  local accounts incidents
  for _ in $(seq 15); do
    accounts="$(curl -fs --max-time 10 "$base/v1/accounts")" || fail "GET /v1/accounts failed"
    incidents="$(curl -fs --max-time 10 "$base/v1/incidents?status=open")" || fail "GET /v1/incidents failed"
    if jq -e --arg a "$1" 'any(.accounts[]; .account_id == $a and .status == "alerting")' <<<"$accounts" >/dev/null &&
      jq -e --arg a "$1" 'any(.incidents[]; .account_id == $a and .rule_id == "error-rate")' <<<"$incidents" >/dev/null; then
      pass "public reads show the spike account as alerting, with its open incident"
      return
    fi
    sleep 1
  done
  fail "read API: $1 not alerting with an open error-rate incident"
}

# The scheduled simulator sends one slot, and nothing when the day's cap is hit.
step_simschedule() {
  local log="$tmp/simschedule.log"
  "$tmp/simschedule" -once >"$log" 2>&1 || fail "simschedule failed"
  grep -q '"outcome":"sent"' "$log" || fail "simschedule: nothing sent"
  wait_queue_empty
  SIM_DAILY_CAP=1 "$tmp/simschedule" -once >"$log" 2>&1 || fail "simschedule over the cap: failed"
  grep -q '"outcome":"over_cap"' "$log" || fail "simschedule over the cap: not refused"
  step_queue_depth 0
  pass "scheduled simulator sends a slot and stops at its daily cap"
}

# The dashboard page, with its policy, and its two assets.
step_dashboard() {
  local head asset
  head="$(curl -fsS --max-time 10 -D - -o /dev/null "$base/" | tr -d '\r')" || fail "GET /: request failed"
  grep -q '^HTTP/[0-9.]* 200' <<<"$head" && grep -qi '^content-type: text/html' <<<"$head" &&
    grep -qi "^content-security-policy: .*script-src 'self'" <<<"$head" || fail "GET /: unexpected headers: $head"
  pass "dashboard page (200, text/html, CSP)"
  for asset in app.js style.css; do
    expect_code "/assets/$asset" 200 "$base/assets/$asset"
  done
}

step_unauthorized() {
  expect_code "POST without token" 401 -X POST -H 'Content-Type: application/json' -d '{}' "$base/v1/events"
}

start_stack
start_api
step_health
step_dashboard
step_emit
step_queue_depth 5 # before the worker starts, so the API's messages are all still there
start_worker
wait_queue_empty
step_duplicates
step_archive
step_incident
step_simulator
step_simschedule
step_unauthorized

result=PASS
