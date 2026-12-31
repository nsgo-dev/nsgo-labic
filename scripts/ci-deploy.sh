#!/bin/sh
# Validates the Kubernetes manifests, then builds the server image and starts it under the restrictions of the cluster. Needs kustomize, promtool, Go, Docker and openssl. "ci-deploy.sh manifests" skips the image.
set -eu
cd "$(dirname "$0")/.."

schemas='https://raw.githubusercontent.com/datreeio/CRDs-catalog/b2fda0af6c83ddb67f0f3190d0170c5daac622e6/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM
for overlay in base example; do
  kustomize build "deploy/k8s/$overlay" >"$work/$overlay.yaml"
  go run github.com/yannh/kubeconform/cmd/kubeconform@v0.8.0 -strict -summary \
    -schema-location default -schema-location "$schemas" "$work/$overlay.yaml"
done
(cd deploy/prometheus && promtool check config prometheus.yml && promtool test rules rules_test.yaml)
[ "${1:-}" != manifests ] || exit 0

docker build --build-arg VERSION=ci -f deploy/Dockerfile -t labic-server .
openssl genrsa -out "$work/app.pem" 2048 2>/dev/null
chmod 755 "$work"
chmod 644 "$work/app.pem"
# No database listens, so the server must get past its settings and the package directory, a new volume, and stop there.
if docker run --rm --read-only --cap-drop ALL -v /var/lib/labic/packages -v "$work/app.pem:/app.pem:ro" \
  -e LABIC_DATABASE_URL='postgres://labic@127.0.0.1:1/labic' -e LABIC_SECRET_KEY=session-key-session-key-session-key \
  -e LABIC_GITHUB_APP_ID=1 -e LABIC_GITHUB_CLIENT_ID=id -e LABIC_GITHUB_CLIENT_SECRET=secret -e LABIC_GITHUB_APP_SLUG=app \
  -e LABIC_GITHUB_PRIVATE_KEY_FILE=/app.pem -e LABIC_BUILDS_ENABLED=true -e LABIC_BUILD_LAUNCHER=hosts \
  -e LABIC_BUILD_SECRETS_KEY=secrets-key-secrets-key-secrets-key -e LABIC_BUILD_ARTIFACT_DIR=/var/lib/labic/packages \
  labic-server >"$work/output" 2>&1; then
  echo 'the server ended without an error' >&2
  exit 1
fi
cat "$work/output"
grep -q 'failed to connect to' "$work/output"
