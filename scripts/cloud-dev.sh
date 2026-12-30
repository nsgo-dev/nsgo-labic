#!/bin/sh
# Runs NSGo Cloud on the local network, for a phone with a development build of the app: a temporary PostgreSQL, a stand-in for GitHub that signs everyone in as Alice, and the control plane. All of it is gone when the script ends.
# usage: cloud-dev.sh [ADDRESS [APP_DIR]]. ADDRESS is a private IPv4 address of this computer, and APP_DIR an NSGo app to build. The default, the phone app of this repository, is there to look at: it does not build without the rest of the repository. Builds run when Docker has the image of deploy/build-runner.Dockerfile, named labic-build-runner.
set -eu

refuse() {
  printf 'error: %s is not a private IPv4 address. This server lets everyone sign in, so it stays on the local network.\n' "$1" >&2
  exit 1
}

# private accepts loopback and the networks of RFC 1918, written as four plain numbers.
private() {
  case "$1" in '' | *[!0-9.]* | .* | *. | *..*) return 1 ;; esac
  old=$IFS
  IFS=.
  # shellcheck disable=SC2086
  set -- $1
  IFS=$old
  [ "$#" -eq 4 ] || return 1
  for part; do
    case "$part" in 0?* | ????*) return 1 ;; esac
    [ "$part" -le 255 ] || return 1
  done
  case "$1" in
    10 | 127) return 0 ;;
    172) [ "$2" -ge 16 ] && [ "$2" -le 31 ] ;;
    192) [ "$2" -eq 168 ] ;;
    *) return 1 ;;
  esac
}

address=${1:-$(ipconfig getifaddr en0 2>/dev/null || hostname -I 2>/dev/null | cut -d ' ' -f 1)}
private "$address" || refuse "${address:-an unknown address}"

for tool in go git openssl; do
  command -v "$tool" >/dev/null 2>&1 || {
    printf 'error: %s is required\n' "$tool" >&2
    exit 1
  }
done
cd "$(dirname "$0")/.."
app=$(cd "${2:-app}" && pwd)
base="http://$address:8080"
github="http://$address:8081"

dir=$(mktemp -d /tmp/labic-cloud-dev.XXXXXX)
server='' stub='' container=''
cleanup() {
  trap - EXIT INT TERM
  [ -z "$server" ] || kill "$server" 2>/dev/null || true
  [ -z "$stub" ] || kill "$stub" 2>/dev/null || true
  [ -z "$server" ] || wait "$server" 2>/dev/null || true
  [ -z "$container" ] || docker rm -f "$container" >/dev/null 2>&1 || true
  [ ! -d "$dir/data" ] || pg_ctl -D "$dir/data" -m immediate stop >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

go build -o "$dir/labic-server" ./cmd/server
go build -o "$dir/github-stub" ./cmd/github-stub

# An initdb without postgres beside it comes with the client library alone.
if initdb=$(command -v initdb) && initdb=$(realpath "$initdb") && [ -x "$(dirname "$initdb")/postgres" ]; then
  initdb -D "$dir/data" --auth=trust --no-locale --encoding=UTF8 >"$dir/initdb.log"
  pg_ctl -w -D "$dir/data" -o "-k $dir -c listen_addresses=''" -l "$dir/postgres.log" start >/dev/null
  createdb -h "$dir" labic
  database="postgres:///labic?host=$dir&sslmode=disable"
else
  command -v docker >/dev/null 2>&1 || {
    printf 'error: PostgreSQL (initdb) or Docker is required\n' >&2
    exit 1
  }
  container=labic-cloud-dev-$$
  docker run -d --name "$container" -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=labic -p 127.0.0.1::5432 postgres:17-alpine >/dev/null
  tries=0
  until docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d labic >/dev/null 2>&1; do
    tries=$((tries + 1))
    [ "$tries" -lt 60 ] || { docker logs "$container" >&2; exit 1; }
    sleep 1
  done
  database="postgres://postgres@$(docker port "$container" 5432/tcp | head -n 1)/labic?sslmode=disable"
fi

launcher=hosts
if docker image inspect labic-build-runner >/dev/null 2>&1; then
  launcher=docker
fi

openssl genrsa -out "$dir/github.pem" 2048 2>/dev/null
"$dir/github-stub" -listen "$address:8081" -app "$base" -dir "$app" &
stub=$!
LABIC_BASE_URL="$base" LABIC_LISTEN="$address:8080" LABIC_DATABASE_URL="$database" LABIC_SECRET_KEY=$(openssl rand -hex 32) \
LABIC_GITHUB_CLIENT_ID=dev LABIC_GITHUB_CLIENT_SECRET=dev LABIC_GITHUB_APP_SLUG=dev LABIC_GITHUB_APP_ID=1 LABIC_GITHUB_PRIVATE_KEY_FILE="$dir/github.pem" \
LABIC_GITHUB_API_BASE_URL="$github" LABIC_GITHUB_OAUTH_BASE_URL="$github/login/oauth" \
LABIC_BUILDS_ENABLED=true LABIC_BUILD_SECRETS_KEY=$(openssl rand -hex 32) LABIC_BUILD_ARTIFACT_DIR="$dir/packages" \
LABIC_BUILD_LAUNCHER="$launcher" LABIC_BUILD_DOCKER_IMAGE=labic-build-runner \
  "$dir/labic-server" &
server=$!

printf '\nNSGo Cloud is at %s. Sign in there, install the GitHub app under Repositories, and open Devices to connect a phone.\n' "$base"
[ "$launcher" = docker ] || printf 'Builds wait, because Docker has no image named labic-build-runner.\n'
printf 'Stop it with Ctrl+C.\n\n'
wait "$server"
