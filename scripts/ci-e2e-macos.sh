#!/bin/sh
# Builds a new NSGo app for Apple targets through the control plane and a build
# host on this Mac. The process driver does not isolate builds, so run this only
# on a disposable machine. Needs Xcode, Go and nsgo on PATH. Packages and pages
# go to $1.
set -eu
. ./deploy/versions.env
out=${1:?usage: ci-e2e-macos.sh OUTPUT_DIR}
mkdir -p "$out"
out=$(cd "$out" && pwd)
app=$(mktemp -d)
trap 'rm -rf "$app"' EXIT INT TERM

nsgo init -name PrivateApp -module example.com/private-app "$app/src"
# The build needs a complete go.sum, as a committed repository has.
(cd "$app/src" && go mod tidy)
# Settings of the developer's own keychain must not stop a build without a certificate.
printf '\nsign:\n  identity: "Developer ID Application: Example (ABCDE12345)"\n  notarize: example\n' >>"$app/src/nsgo.yaml"
go build -o "$app/labic-build-runner" ./cmd/build-runner
# A read-only module cache would stop the runner from deleting its workspace.
export GOFLAGS=-modcacherw
E2E_TARGETS="macos_arm64 ios" E2E_RUNNER="$app/labic-build-runner" E2E_APP_DIR="$app/src" E2E_NSGO_VERSION="v$NSGO_VERSION" E2E_OUT_DIR="$out" \
  go test -tags e2e -count=1 -timeout 40m -v ./internal/e2e
