#!/bin/bash
# runner-image.sh [TARGET...]: turns a new Debian 12 into a machine for NSGo Cloud builds, as root. deploy/build-runner.Dockerfile and deploy/gcp-runner-image.sh both run it, so what CI tests in a container is what Compute Engine gets. The build runner itself is not part of it.
# The caches of the machine get the modules, compiled packages and downloads of new apps for these targets. Without targets, that is one of every system that Linux builds for.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/versions.env"
# The user of the builds may have no access to the directory that this starts in.
cd /
arch=$(dpkg --print-architecture)
case $arch in
  amd64) go_sum=$GO_SHA256_LINUX_AMD64 nsgo_sum=$NSGO_SHA256_LINUX_AMD64 lfs_sum=$GIT_LFS_SHA256_LINUX_AMD64 ;;
  arm64) go_sum=$GO_SHA256_LINUX_ARM64 nsgo_sum=$NSGO_SHA256_LINUX_ARM64 lfs_sum=$GIT_LFS_SHA256_LINUX_ARM64 ;;
  *) echo "unsupported architecture $arch" >&2; exit 1 ;;
esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

export DEBIAN_FRONTEND=noninteractive
apt-get update
# iptables and iproute2 are for the startup script of the launcher, the compilers for apps with cgo, and nsis for Windows installers.
apt-get install -y --no-install-recommends ca-certificates curl g++ gcc git iproute2 iptables libc6-dev make nsis pkg-config unzip xz-utils
rm -rf /var/lib/apt/lists/*

# unpack URL SHA256 DIRECTORY
unpack() {
  curl -fsSL --retry 3 -o "$work/archive" "$1"
  echo "$2  $work/archive" | sha256sum -c -
  mkdir -p "$3"
  tar -xzf "$work/archive" --no-same-owner -C "$3"
}
unpack "https://go.dev/dl/go$GO_VERSION.linux-$arch.tar.gz" "$go_sum" /usr/local
ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/
unpack "https://github.com/nsgo-dev/nsgo/releases/download/v$NSGO_VERSION/nsgo_${NSGO_VERSION}_linux_$arch.tar.gz" "$nsgo_sum" "$work/nsgo"
install -m 0755 "$(find "$work/nsgo" -type f -name nsgo)" /usr/local/bin/nsgo
unpack "https://github.com/git-lfs/git-lfs/releases/download/v$GIT_LFS_VERSION/git-lfs-linux-$arch-v$GIT_LFS_VERSION.tar.gz" "$lfs_sum" "$work/git-lfs"
install -m 0755 "$(find "$work/git-lfs" -type f -name git-lfs)" /usr/local/bin/git-lfs
"$here/install-cloud-signing.sh" "$here/versions.env" "$arch"

install -D -m 0644 "$here/versions.env" /usr/local/share/labic/versions.env
install -D -m 0755 "$here/try-builds.sh" /usr/local/share/labic/try-builds.sh
useradd --create-home --shell /bin/bash builder
# A machine runs one build, so the build may write into these.
install -d -o builder -g builder /opt/labic/cache/{mod,build,nsgo}
[ $# -gt 0 ] || set -- linux_x64 windows_x64 android_arm64 web
for version in "$NSGO_EARLIER_VERSION" "$NSGO_VERSION"; do
  runuser -u builder -- /usr/local/share/labic/try-builds.sh "$version" "$@"
done
du -sh /opt/labic/cache/*
