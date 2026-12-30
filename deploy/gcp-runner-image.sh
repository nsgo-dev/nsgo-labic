#!/bin/bash
# Turns a new Debian 12 machine into the disk of a build machine image. scripts/gcp-publish-image.sh starts a machine with this script, and with the commit to build in its metadata. It prints IMAGE-BUILD-OK or IMAGE-BUILD-FAILED on the serial console, and always powers the machine off.
exec > >(tee /dev/ttyS0) 2>&1
set -euxo pipefail
finish() {
  if [ $? -eq 0 ]; then echo IMAGE-BUILD-OK; else echo IMAGE-BUILD-FAILED; fi
  sync
  # A machine that is off may show no console, and scripts/gcp-publish-image.sh looks at it every 10 seconds.
  sleep 60
  shutdown -h now
}
trap finish EXIT
export DEBIAN_FRONTEND=noninteractive HOME=/root
commit=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/attributes/labic-commit)
[[ $commit =~ ^[0-9a-f]{40}$ ]]
# Updates in the background would hold apt's lock here, and take time from every build later.
systemctl disable --now apt-daily.timer apt-daily-upgrade.timer
systemctl stop apt-daily.service apt-daily-upgrade.service
apt-get update
apt-get install -y --no-install-recommends ca-certificates git
source=$(mktemp -d)
git init --quiet "$source"
cd "$source"
git fetch --quiet --depth 1 https://github.com/nsgo-dev/nsgo-labic "$commit"
git checkout --quiet --detach FETCH_HEAD
deploy/runner-image.sh
CGO_ENABLED=0 go build -trimpath -ldflags="-X main.version=$commit" -o /usr/local/bin/labic-build-runner ./cmd/build-runner
labic-build-runner -version
cd /
rm -rf "$source" /root/go /root/.cache /root/.config
rm -f /etc/ssh/ssh_host_*
truncate -s 0 /etc/machine-id
