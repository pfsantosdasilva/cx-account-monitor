#!/usr/bin/env bash
# Local load test: backlog, drain, false silence and evaluator scaling.
# Throughput is reported, never asserted; a broken invariant fails the run.
# Usage: make load
set -euo pipefail
cd "$(dirname "$0")/.."

export GOFLAGS="${GOFLAGS:--p=1}"
export LC_ALL=C # decimal points in the awk and printf results
# Defaults from .env.example, overridden by a local .env if there is one.
set -a
# shellcheck disable=SC1091
. ./.env.example
# shellcheck disable=SC1091
[ -f .env ] && . ./.env
set +a
# Local stack only: placeholder keys, and no AWS profile or credential file.
unset AWS_PROFILE AWS_SESSION_TOKEN
export AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=local
export AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null

addr="${HTTP_ADDR:-127.0.0.1:8080}"
[[ "$addr" != :* ]] || addr="127.0.0.1$addr"
base="http://$addr"

rate=200 duration=10s accounts=20 # phase 1
fleet=300                         # phase 4

# Both checked before the cleanup trap exists, so that a running `make dev` or
# stack is left alone. Leftover data would also break the counts.
if curl -s -o /dev/null --max-time 2 "$base/healthz"; then
  echo "load FAIL: something already listens on $addr (stop 'make dev' first)" >&2
  exit 1
fi
running="$(docker compose ps -aq)"
if [ -n "$running" ]; then
  echo "load FAIL: the compose stack already exists (run 'make down' first)" >&2
  exit 1
fi

tmp="$(mktemp -d)"
export ARCHIVE_DIR="$tmp/archive" ARCHIVE_BUCKET=""
export ALERT_RULES="" INCIDENT_COOLDOWN=30m EVENT_BUS_NAME=""
api_pid=""
worker_pid=""
result=FAIL
rows=()

cleanup() {
  local rc=$?
  local pid log
  for pid in $api_pid $worker_pid; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ $rc -ne 0 ]; then
    for log in api worker evaluator; do
      echo "--- $log log"
      tail -n 15 "$tmp/$log.log" 2>/dev/null || true
    done
  fi
  rm -rf "$tmp"
  # Nothing to save: a kill spares the wait for containers slow to stop.
  docker compose kill >/dev/null 2>&1 || true
  docker compose down -v >/dev/null 2>&1 || true
  if [ ${#rows[@]} -gt 0 ]; then
    printf '\n%-16s %s\n' phase result
    printf '%s\n' "${rows[@]}"
  fi
  echo "load: $result"
  exit $rc
}
trap cleanup EXIT

fail() { echo "load FAIL: $*" >&2; exit 1; }
row() { rows+=("$(printf '%-16s %s' "$1" "$2")"); echo "load: $1: $2"; }
now_ms() { echo $(($(date +%s%N) / 1000000)); }
seconds() { awk -v ms="$1" 'BEGIN {printf "%.1f", ms / 1000}'; }

# Messages waiting plus messages received but not yet deleted.
queue_depth() { # [queue]
  curl -fs --max-time 10 "${SQS_ENDPOINT%/}/000000000000/${1:-$TELEMETRY_QUEUE_NAME}?Action=GetQueueAttributes&AttributeName.1=ApproximateNumberOfMessages&AttributeName.2=ApproximateNumberOfMessagesNotVisible" |
    tr -d ' \n' |
    grep -o '<Value>[0-9]*</Value>' |
    awk -F'[<>]' '{sum += $3; n++} END {if (n != 2) exit 1; print sum}'
}

expect_depth() { # want
  local depth
  depth="$(queue_depth)" || fail "queue depth: request failed"
  [ "$depth" = "$1" ] || fail "queue depth: expected $1, got $depth"
}

start_worker() {
  "$tmp/worker" >>"$tmp/worker.log" 2>&1 &
  worker_pid=$!
}

stop_worker() {
  kill "$worker_pid" 2>/dev/null || true
  wait "$worker_pid" 2>/dev/null || true
  worker_pid=""
}

wait_queue_empty() {
  local depth deadline=$((SECONDS + 180))
  while :; do
    kill -0 "$worker_pid" 2>/dev/null || fail "worker exited early"
    depth="$(queue_depth)" || fail "queue depth: request failed"
    [ "$depth" != 0 ] || return 0
    [ $SECONDS -lt $deadline ] || fail "queue not empty after 180s (depth $depth)"
    sleep 0.2
  done
}

# Sends with the simulator and sets `accepted`; nothing may fail.
simulate() { # simulator-args...
  sim="$("$tmp/simulator" -url "$base" "$@")" || fail "simulator: $sim"
  local sent failed
  sent="$(sed -n 's/.* sent=\([0-9]*\) .*/\1/p' <<<"$sim")"
  accepted="$(sed -n 's/.* accepted=\([0-9]*\) .*/\1/p' <<<"$sim")"
  failed="$(sed -n 's/.* failed=\([0-9]*\) .*/\1/p' <<<"$sim")"
  if [ "$failed" != 0 ] || [ "${accepted:-0}" = 0 ] || [ "$sent" != "$accepted" ]; then
    fail "simulator: $sim"
  fi
}

evaluate() { # sets `elapsed_ms`; the log holds this run only
  local start rc=0
  start="$(now_ms)"
  "$tmp/evaluator" -once >"$tmp/evaluator.log" 2>&1 || rc=$?
  elapsed_ms=$(($(now_ms) - start))
  return $rc
}

# Lines of the last evaluation that say msg about the account's inactivity.
inactivity_logged() { # msg account
  grep "\"msg\":\"$1\"" "$tmp/evaluator.log" | grep "\"account_id\":\"$2\"" |
    grep -c '"rule_id":"inactivity"' || true
}

phase_backlog() {
  prefix="load-$(date +%s)-"
  simulate -scenario load -rate "$rate" -duration "$duration" -accounts "$accounts" -prefix "$prefix"
  backlog=$accepted
  expect_depth "$backlog"
  row "1 backlog" "$backlog accepted, 0 failed, $(sed -n 's/.* rate=\([^ ]*\).*/\1/p' <<<"$sim") (asked $rate/s), queue depth $backlog"
}

phase_drain() {
  local start ms n account peek meta minutes total=0 dead
  start="$(now_ms)"
  start_worker
  wait_queue_empty
  ms=$(($(now_ms) - start))
  for n in $(seq "$accounts"); do
    account="$(printf '%s%03d' "$prefix" "$n")"
    peek="$("$tmp/metricspeek" -account "$account")" || fail "metricspeek failed"
    meta="$(sed -n 's/.*"kind":"meta".*"events_total":\([0-9]*\).*/\1/p' <<<"$peek")"
    minutes="$(sed -n 's/.*"kind":"minute".*"total":\([0-9]*\).*/\1/p' <<<"$peek" | awk '{sum += $1} END {print sum + 0}')"
    [ "${meta:-0}" = "$minutes" ] || fail "$account: events_total ${meta:-0}, minute totals $minutes"
    total=$((total + minutes))
  done
  [ "$total" = "$backlog" ] || fail "stored $total events, accepted $backlog"
  dead="$(queue_depth "$TELEMETRY_QUEUE_NAME-dlq")" || fail "dead-letter depth: request failed"
  [ "$dead" = 0 ] || fail "dead-letter queue holds $dead messages"
  row "2 drain" "$backlog events in $(seconds $ms) s, $((backlog * 1000 / ms)) events/s; stored $total, dead letters 0"
}

# A known limitation: last-seen moves only when the worker processes an event,
# so an account whose new events are still queued looks silent.
phase_false_silence() {
  local account out
  account="${prefix}quiet"
  out="$("$tmp/emittelemetry" -url "$base" -account "$account" -n 20 -status ok -ago 20m)" || fail "emit: $out"
  wait_queue_empty
  stop_worker
  # The stopped worker's long poll (10 s) can still be open in ElasticMQ, and
  # would take the next messages and hide them for 30 s.
  sleep 11
  out="$("$tmp/emittelemetry" -url "$base" -account "$account" -n 10 -status ok)" || fail "emit: $out"
  expect_depth 10
  evaluate || fail "evaluator failed"
  [ "$(inactivity_logged "incident opened" "$account")" = 1 ] ||
    fail "false silence: no inactivity incident opened while the events were queued"
  start_worker
  wait_queue_empty
  evaluate || fail "evaluator failed"
  [ "$(inactivity_logged "incident resolved" "$account")" = 1 ] ||
    fail "false silence: the inactivity incident was not resolved after the drain"
  row "3 false silence" "10 events queued: inactivity incident opened; resolved after the drain"
}

phase_evaluator() {
  local want done_line seen
  simulate -scenario normal -accounts "$fleet" -per-minute 1 -minutes 5 -prefix "${prefix}f-"
  wait_queue_empty
  stop_worker
  want=$((accounts + 1 + fleet))
  if ! evaluate; then
    # Running out of time is a result to report, not a broken invariant.
    seen="$(grep -o 'stopped after [0-9]* of [0-9]* accounts' "$tmp/evaluator.log" | head -n 1)" ||
      fail "evaluator failed"
    row "4 evaluator" "hit its time limit: $seen"
    return
  fi
  done_line="$(grep '"msg":"evaluation done"' "$tmp/evaluator.log")" || fail "evaluator: no summary"
  seen="$(sed -n 's/.*"accounts":\([0-9]*\).*/\1/p' <<<"$done_line")"
  if [ "$seen" != "$want" ] || ! grep -q '"failed":0' <<<"$done_line"; then
    fail "evaluator: want $want accounts and none failed: $done_line"
  fi
  row "4 evaluator" "$seen accounts in $(seconds $elapsed_ms) s, $(awk -v ms=$elapsed_ms -v n="$seen" 'BEGIN {printf "%.1f", ms / n}') ms/account"
}

# Built before the stack starts: linking takes enough memory to push the
# containers into swap on a small machine.
go build -o "$tmp/" ./cmd/...
# The stack is removed with its volumes at the end, so every run starts clean.
docker compose up -d --wait
"$tmp/localsetup" >/dev/null
"$tmp/api" >"$tmp/api.log" 2>&1 &
api_pid=$!
for try in $(seq 30); do
  curl -fs -o /dev/null --max-time 2 "$base/readyz" && break
  kill -0 "$api_pid" 2>/dev/null || fail "api exited early"
  [ "$try" != 30 ] || fail "/readyz not ready after 30 tries"
  sleep 1
done

phase_backlog
phase_drain
phase_false_silence
phase_evaluator

result=PASS
