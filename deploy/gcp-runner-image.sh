#!/bin/bash
# Turns a new Debian 12 machine into the disk of the build runner image, with the same contents as build-runner.Dockerfile, and iptables and iproute2 for the startup script of the launcher. docs/builds.md explains how to use it as a startup script. It powers the machine off when it is done, and prints IMAGE-BUILD-OK or IMAGE-BUILD-FAILED on the serial console.
exec > >(tee /dev/ttyS0) 2>&1
set -euxo pipefail
trap 'echo IMAGE-BUILD-FAILED' ERR
export DEBIAN_FRONTEND=noninteractive HOME=/root
apt-get update
apt-get install -y --no-install-recommends nsis iptables iproute2 git curl ca-certificates gcc g++ libc6-dev make pkg-config unzip xz-utils
git clone --depth 1 https://github.com/nsgo-dev/nsgo-labic /tmp/src
. /tmp/src/deploy/versions.env
curl -fsSL -o /tmp/go.tgz https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz
want=$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' | python3 -c "import json,sys;print([f['sha256'] for r in json.load(sys.stdin) if r['version']=='go$GO_VERSION' for f in r['files'] if f['filename']=='go$GO_VERSION.linux-amd64.tar.gz'][0])")
echo "$want  /tmp/go.tgz" | sha256sum -c -
tar -C /usr/local -xzf /tmp/go.tgz
ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/
curl -fsSL -o /tmp/nsgo.tgz https://github.com/nsgo-dev/nsgo/releases/download/v$NSGO_VERSION/nsgo_${NSGO_VERSION}_linux_amd64.tar.gz
echo "$NSGO_SHA256_LINUX_AMD64  /tmp/nsgo.tgz" | sha256sum -c -
mkdir /tmp/nsgo && tar -xzf /tmp/nsgo.tgz -C /tmp/nsgo
install -m 0755 "$(find /tmp/nsgo -type f -name nsgo)" /usr/local/bin/nsgo
/tmp/src/deploy/install-cloud-signing.sh /tmp/src/deploy/versions.env amd64
(cd /tmp/src && git rev-parse HEAD && CGO_ENABLED=0 go build -trimpath -o /usr/local/bin/labic-build-runner ./cmd/build-runner)
useradd --create-home --shell /bin/bash builder
rm -rf /tmp/* /root/go /root/.cache /var/lib/apt/lists/*
rm -f /etc/ssh/ssh_host_* ; truncate -s 0 /etc/machine-id
echo IMAGE-BUILD-OK
sync; shutdown -h now
