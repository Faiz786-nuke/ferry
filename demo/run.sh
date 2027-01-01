#!/bin/sh
# Starts the demo: a Node.js service under load, ready to move to Go.
#   ./demo/run.sh          start and leave the clicks to you
#   ./demo/run.sh --auto   also run the whole migration
#   ./demo/run.sh --stop   stop and delete the demo's containers and data
set -eu
cd "$(dirname "$0")/.."
if docker compose version >/dev/null 2>&1; then dc() { docker compose "$@"; }; else dc() { docker-compose "$@"; }; fi
if [ "${1:-}" = "--stop" ]; then dc --profile monitoring down -v --remove-orphans; exit; fi

dc build --quiet control orders-node
dc down -v --remove-orphans >/dev/null 2>&1 || true
dc up -d --quiet-pull --wait control worker orders-node orders-go orders-go-new-db
admin() { dc exec -T control ferry-control "$@"; }
DEMO_PROJECT=$(admin create-project -name demo -admin alex@example.com)
token() { admin create-token -project demo -name "$1" -role "$2" -owner "$3"; }
DEMO_PROXY_TOKEN=$(token proxy proxy alex@example.com)
operator=$(token alex-cli admin alex@example.com)
approver=$(token robin-cli admin robin@example.com)
cli() { t=$1; shift; dc exec -T -e FERRY_CONTROL_URL=http://127.0.0.1:8080 -e FERRY_PROJECT_ID="$DEMO_PROJECT" -e FERRY_TOKEN="$t" control ferry "$@"; }
api() { curl -fsS -H "Authorization: Bearer $operator" -H "Content-Type: application/json" "$@"; }
api -X PUT "http://localhost:8081/v1/projects/$DEMO_PROJECT/members" -d '{"email":"robin@example.com","role":"approver"}'
DEMO_MIGRATION=$(api "http://localhost:8081/v1/projects/$DEMO_PROJECT/migrations" -d "{\"name\":\"orders-to-go\",\"spec\":$(cat demo/migration.json)}" | sed -E 's/^\{"id":"([^"]+)".*/\1/')
api -X PUT "http://localhost:8081/v1/projects/$DEMO_PROJECT/migrations/$DEMO_MIGRATION/code" --data-binary @examples/orders-converted/code.json
export DEMO_PROJECT DEMO_PROXY_TOKEN DEMO_MIGRATION
dc up -d --wait proxy
dc up -d load

cat <<TEXT

The old Node.js service is live behind Ferry and under load.

  Dashboard  http://localhost:8081   sign in as alex@example.com, password: password
  Service    http://localhost:8080/orders?customer=user-1

TEXT
if [ "${1:-}" != "--auto" ]; then
  echo "Open the migration and choose \"Start comparing\". Robin (robin@example.com) must approve the database switch."
  exit
fi
cli "$operator" do "$DEMO_MIGRATION" start
cli "$operator" watch "$DEMO_MIGRATION" -until ready
cli "$operator" do "$DEMO_MIGRATION" request_cutover
cli "$approver" do "$DEMO_MIGRATION" approve_cutover
cli "$operator" watch "$DEMO_MIGRATION" -until observing
sleep 6
echo
echo "What users noticed:"
dc logs --no-log-prefix --tail 2 load
echo
echo "One request, and why it went where it did:"
cli "$operator" trace "$DEMO_MIGRATION" "$(cli "$operator" requests "$DEMO_MIGRATION" | sed -n '1s/^[^ ]* [^ ]*  \([^ ]*\).*/\1/p')"
echo "Before and after:"
cli "$operator" report "$DEMO_MIGRATION"
