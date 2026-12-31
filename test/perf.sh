#!/bin/bash
# Starts a service, Ferry and k6, and checks the 5 ms limit.
set -euo pipefail
cd "$(dirname "$0")/.."
pg() { docker exec ferry-test-pg-old-1 psql -U postgres -qAt "$@"; }
pg -c "DROP DATABASE IF EXISTS perf WITH (FORCE)" -c "CREATE DATABASE perf"
export FERRY_DATABASE_URL="postgres://postgres:test-only@127.0.0.1:55432/perf?sslmode=disable"
pids=(); trap 'kill "${pids[@]}" 2>/dev/null; wait 2>/dev/null; pg -c "DROP DATABASE IF EXISTS perf WITH (FORCE)"' EXIT
mkdir -p test/results
bin/ferry-control migrate
project=$(bin/ferry-control create-project -name perf -admin a@example.com)
operator=$(bin/ferry-control create-token -project perf -name op -role operator)
proxy=$(bin/ferry-control create-token -project perf -name px -role proxy)
PORT=18081 DATABASE_URL=$FERRY_DATABASE_URL bin/orders-go & pids+=($!)
FERRY_LISTEN=127.0.0.1:18082 FERRY_ADMIN_LISTEN=127.0.0.1:18092 FERRY_BASE_URL=http://localhost FERRY_UPSTREAM_ALLOW='127.0.0.1:*' bin/ferry-control > test/results/perf-control.log & pids+=($!)
until curl -fs http://127.0.0.1:18092/readyz >/dev/null; do sleep 0.1; done
id=$(curl -fsS -H "Authorization: Bearer $operator" -H 'Content-Type: application/json' "http://127.0.0.1:18082/v1/projects/$project/migrations" \
  -d '{"name":"perf","spec":{"legacy":{"url":"http://127.0.0.1:18081"},"candidate":{"url":"http://127.0.0.1:18083"},"routes":[{"method":"GET","path":"/healthz","read_only":true}]}}' | sed -E 's/^\{"id":"([^"]+)".*/\1/')
FERRY_LISTEN=127.0.0.1:18084 FERRY_ADMIN_LISTEN=127.0.0.1:18094 FERRY_CONTROL_URL=http://127.0.0.1:18082 FERRY_TOKEN=$proxy FERRY_PROJECT_ID=$project FERRY_MIGRATION_ID=$id bin/ferry-proxy > test/results/perf-proxy.log & pids+=($!)
until curl -fs http://127.0.0.1:18094/readyz >/dev/null; do sleep 0.1; done
# Other work on the computer can only add time, so a measurement that is too slow is repeated,
# at most twice. A proxy that is too slow fails every time. A lost request fails at once.
for _ in 1 2 3; do
  DIRECT=http://127.0.0.1:18081 PROXY=http://127.0.0.1:18084 k6 run --quiet --no-usage-report test/perf/overhead.js | tee test/results/perf.txt
  if grep -q '^PASS' test/results/perf.txt; then exit 0; fi
  grep -q 'Failed: 0. Not sent: 0.' test/results/perf.txt || exit 1
done
exit 1
