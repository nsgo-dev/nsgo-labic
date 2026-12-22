#!/bin/sh
# Builds a new NSGo app through the control plane in disposable containers.
# Needs Docker, Go and nsgo on PATH. Packages and pages go to $1.
set -eu
out=${1:?usage: ci-e2e.sh OUTPUT_DIR}
mkdir -p "$out"
out=$(cd "$out" && pwd)
app=$(mktemp -d)
pg=labic-e2e-pg-$$
cleanup() {
  docker rm -f "$pg" >/dev/null 2>&1 || true
  rm -rf "$app"
}
trap cleanup EXIT INT TERM

docker run -d --name "$pg" -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=labic -p 127.0.0.1::5432 postgres:17-alpine >/dev/null
nsgo init -name PrivateApp -module example.com/private-app "$app/src"
# The build needs a complete go.sum, as a committed repository has.
(cd "$app/src" && go mod tidy)

tries=0
until docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -d labic >/dev/null 2>&1; do
  tries=$((tries + 1))
  [ "$tries" -lt 60 ] || { docker logs "$pg" >&2; exit 1; }
  sleep 1
done
port=$(docker port "$pg" 5432/tcp | head -n 1 | sed 's/.*://')
LABIC_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:$port/labic?sslmode=disable" \
E2E_TARGETS="linux_x64 windows_x64 android_arm64" E2E_APP_DIR="$app/src" E2E_OUT_DIR="$out" E2E_RUNNER_IMAGE="${E2E_RUNNER_IMAGE:-labic-build-runner}" \
  go test -tags e2e -count=1 -timeout 25m -v ./internal/e2e
