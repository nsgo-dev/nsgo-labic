#!/bin/bash
# try-builds.sh [-cold] VERSION TARGET...: makes a new app with this version of NSGo and builds it for the targets, as the user that runs builds. deploy/runner-image.sh fills the caches of the machine with it, and an image is published only when it works on a machine from that image. -cold does not use these caches, for a comparison.
set -euo pipefail
caches=/opt/labic/cache how='with the caches'
if [ "${1:-}" = -cold ]; then
  shift
  caches='' how='without the caches'
fi
if [ $# -lt 2 ]; then
  echo "usage: try-builds.sh [-cold] VERSION TARGET..." >&2
  exit 2
fi
version=v$1
shift
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
[ -n "$caches" ] || caches=$work/caches
export HOME=$work/home GOMODCACHE=$caches/mod GOCACHE=$caches/build NSGO_DOWNLOADS_DIR=$caches/nsgo GOFLAGS=-modcacherw CI=true
mkdir -p "$HOME"
# Otherwise the first go command starts a process that writes into the home directory while it is removed.
go telemetry off

# A container shows the numbers of its machine as its own.
since_boot() { [ -e /sys/fs/cgroup/memory.events ] || echo ", $(cut -d. -f1 /proc/uptime) s after the machine started"; }
started=$SECONDS
nsgo=(nsgo)
[ "$(NSGO_NO_DELEGATE=1 nsgo version)" = "nsgo $version" ] || nsgo=(go run "github.com/nsgo-dev/nsgo/cmd/nsgo@$version")
"${nsgo[@]}" init -name Trial -module example.com/trial "$work/app"
cd "$work/app"
go mod tidy
for target; do
  "${nsgo[@]}" build -target "$target" -output "$work/$target" .
  # An empty directory is a failure too.
  if [ -z "$(find "$work/$target/releases" -type f -size +100k)" ]; then
    echo "TRIAL-FAILED $target: nsgo $version made no package" >&2
    exit 1
  fi
  echo "TRIAL-BUILT $target with NSGo $version $how: $((SECONDS - started)) s$(since_boot)"
  started=$SECONDS
done
