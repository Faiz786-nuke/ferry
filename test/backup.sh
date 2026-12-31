#!/bin/bash
# Restore drill: back up, restore into a new database, and compare every table.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p test/results
docker build -q -t ferry-backup:test deploy/backup >/dev/null
work=$(mktemp -d "$PWD/test/results/backup.XXXX"); chmod 777 "$work"
pg() { docker exec ferry-test-pg-old-1 psql -U postgres -v ON_ERROR_STOP=1 -At "$@"; }
trap 'pg -c "DROP DATABASE IF EXISTS drill_a WITH (FORCE)" -c "DROP DATABASE IF EXISTS drill_b WITH (FORCE)" >/dev/null; rm -rf "$work"' EXIT
pg -c "DROP DATABASE IF EXISTS drill_a WITH (FORCE)" -c "DROP DATABASE IF EXISTS drill_b WITH (FORCE)" -c "CREATE DATABASE drill_a" -c "CREATE DATABASE drill_b" >/dev/null
export FERRY_DATABASE_URL="postgres://postgres:test-only@127.0.0.1:55432/drill_a?sslmode=disable"
bin/ferry-control migrate
bin/ferry-control create-project -name drill -admin a@example.com >/dev/null
bin/ferry-control create-token -project drill -name t -role viewer >/dev/null
run() { docker run --rm --network container:ferry-test-pg-old-1 -v "$work:/backups" "$@"; }
docker run --rm --entrypoint age-keygen ferry-backup:test > "$work/key.txt" 2>/dev/null; chmod 644 "$work/key.txt"
recipient=$(sed -n 's/^# public key: //p' "$work/key.txt")
file=$(run -e FERRY_DATABASE_URL=postgres://postgres:test-only@127.0.0.1/drill_a -e AGE_RECIPIENT="$recipient" ferry-backup:test backup)
if grep -qa "drill" "$work/$(basename "$file")"; then echo "FAIL: the backup is not encrypted"; exit 1; fi
restore() { run -e FERRY_DATABASE_URL=postgres://postgres:test-only@127.0.0.1/drill_b -e AGE_KEY_FILE=/backups/key.txt ferry-backup:test restore "$file"; }
restore
sum="SELECT string_agg(t, E'\n') FROM (SELECT tablename||' '||(xpath('/row/h/text()', query_to_xml(format('SELECT count(*)||md5(coalesce(string_agg(x::text, chr(10) ORDER BY x::text), '''')) AS h FROM %I x', tablename), false, true, '')))[1] AS t FROM pg_tables WHERE schemaname='public' ORDER BY 1) s"
a=$(pg -d drill_a -c "$sum"); b=$(pg -d drill_b -c "$sum")
[ "$a" = "$b" ] || { diff <(echo "$a") <(echo "$b"); echo "FAIL: the restored data differs"; exit 1; }
if restore 2>/dev/null; then echo "FAIL: restored over existing data"; exit 1; fi
echo "PASS: $(echo "$a" | wc -l | tr -d ' ') tables restored and identical"
