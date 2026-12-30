#!/bin/sh
# Signs a Windows program with the Java runtime and the jsign of the build machines, against a stand-in of Azure Artifact Signing. It needs Linux, Go and openssl.
set -eu
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  *) arch=arm64 ;;
esac
./deploy/install-cloud-signing.sh deploy/versions.env "$arch" "$work"
PATH="$work/opt/java/bin:$PATH" JSIGN_JAR="$work/opt/jsign/jsign.jar" go test -count=1 -run CloudSign ./internal/buildrunner
