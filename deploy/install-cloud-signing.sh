#!/bin/sh
# Installs what signs Windows packages in the cloud into the image of the build runner: a Java runtime, jsign and nsgo-cloud-sign, which lies next to this script. Its arguments are versions.env, amd64 or arm64, and another root directory for a test.
set -eu
. "$1"
case "$2" in
  amd64) arch=x64 sum=$JRE_SHA256_LINUX_AMD64 ;;
  arm64) arch=aarch64 sum=$JRE_SHA256_LINUX_ARM64 ;;
  *) echo "unsupported architecture $2" >&2; exit 1 ;;
esac
root=${3:-}
work=$(mktemp -d)
release=jdk-$(echo "$JRE_VERSION" | sed 's/+/%2B/')
curl -fsSL -o "$work/jre.tar.gz" "https://github.com/adoptium/temurin25-binaries/releases/download/$release/OpenJDK25U-jre_${arch}_linux_hotspot_$(echo "$JRE_VERSION" | tr + _).tar.gz"
curl -fsSL -o "$work/jsign.jar" "https://github.com/ebourg/jsign/releases/download/$JSIGN_VERSION/jsign-$JSIGN_VERSION.jar"
printf '%s  %s\n' "$sum" "$work/jre.tar.gz" "$JSIGN_SHA256" "$work/jsign.jar" | sha256sum -c -
mkdir -p "$root/opt/java"
tar -xzf "$work/jre.tar.gz" --strip-components 1 --no-same-owner -C "$root/opt/java"
install -D -m 0644 "$work/jsign.jar" "$root/opt/jsign/jsign.jar"
install -D -m 0755 "$(dirname "$0")/nsgo-cloud-sign" "$root/usr/local/bin/nsgo-cloud-sign"
rm -rf "$work"
"$root/opt/java/bin/java" -jar "$root/opt/jsign/jsign.jar" --help > /dev/null
