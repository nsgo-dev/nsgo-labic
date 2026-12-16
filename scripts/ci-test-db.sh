#!/bin/sh
# Runs store migration and Postgres tests against a temporary local cluster.
set -eu

# Ubuntu installs PostgreSQL server tools under /usr/lib/postgresql/<ver>/bin without adding them to PATH.
if ! command -v initdb >/dev/null 2>&1; then
  for dir in $(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -Vr); do
    if [ -x "$dir/initdb" ]; then
      PATH="$dir:$PATH"
      export PATH
      break
    fi
  done
fi

for tool in initdb pg_ctl createdb; do
  command -v "$tool" >/dev/null 2>&1 || {
    printf 'error: %s is required for the Postgres tests\n' "$tool" >&2
    exit 1
  }
done

dir=$(mktemp -d /tmp/labic-ci-pg.XXXXXX)
cleanup() {
  pg_ctl -D "$dir/data" -m immediate stop >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT INT TERM

initdb -D "$dir/data" --auth=trust --no-locale --encoding=UTF8 >"$dir/initdb.log"
if ! pg_ctl -D "$dir/data" -o "-k $dir -c listen_addresses='' -c fsync=off" -l "$dir/server.log" start >/dev/null; then
  cat "$dir/server.log" >&2
  exit 1
fi
createdb -h "$dir" labic_test
LABIC_TEST_DATABASE_URL="postgres:///labic_test?host=$dir&sslmode=disable" make test-db
