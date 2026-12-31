#!/bin/bash
# Backs up and restores Ferry's own database.
#   ferry-backup backup               writes /backups/ferry-<time>.dump.age
#   ferry-backup restore FILE         restores into an empty FERRY_DATABASE_URL
# Backups are encrypted for AGE_RECIPIENT. Restoring needs AGE_KEY_FILE.
set -euo pipefail
umask 077
case "${1:-}" in
backup)
  : "${FERRY_DATABASE_URL:?}" "${AGE_RECIPIENT:?}"
  out="/backups/ferry-$(date -u +%Y%m%dT%H%M%SZ).dump.age"
  # The name appears only once the backup is complete.
  trap 'rm -f "$out.partial"' EXIT
  pg_dump --format=custom --no-owner --dbname="$FERRY_DATABASE_URL" | age -r "$AGE_RECIPIENT" -o "$out.partial"
  [ -s "$out.partial" ]
  mv "$out.partial" "$out"
  find /backups -name 'ferry-*.dump.age' -mtime "+${KEEP_DAYS:-30}" -delete
  echo "$out"
  ;;
restore)
  : "${FERRY_DATABASE_URL:?}" "${AGE_KEY_FILE:?}" "${2:?a backup file is required}"
  if [ "$(psql "$FERRY_DATABASE_URL" -Atc "SELECT count(*) FROM pg_tables WHERE schemaname='public'")" != 0 ]; then
    echo "The target database is not empty. Restore into a new one." >&2
    exit 1
  fi
  age -d -i "$AGE_KEY_FILE" "$2" | pg_restore --no-owner --exit-on-error --single-transaction --dbname="$FERRY_DATABASE_URL"
  echo "restored"
  ;;
*) sed -n '2,6p' "$0"; exit 2 ;;
esac
