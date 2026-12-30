#!/bin/bash
# gcp-publish-image.sh PROJECT ZONE [NETWORK]: makes the image of the build machines from the commit that is checked out here, which GitHub must have. It starts a machine from the image as the launcher does, builds apps on it and checks its isolation. Only then does the image join its family, which LABIC_BUILD_GCP_IMAGE names, so that new builds use it. The family keeps three images.
# Every machine and an image that did not pass are deleted at the end. NETWORK is that of deploy/gcp-network.sh. The account needs roles/compute.instanceAdmin.v1.
set -euo pipefail
if [ $# -lt 2 ]; then
  echo "usage: gcp-publish-image.sh PROJECT ZONE [NETWORK]" >&2
  exit 2
fi
project=$1 zone=$2 network=${3:-nsgo-builds}
root=$(cd "$(dirname "$0")/.." && pwd)
. "$root/deploy/versions.env"
commit=$(git -C "$root" rev-parse HEAD)
protocol=$(sed -n 's/^const Protocol = //p' "$root/internal/buildrunner/protocol.go")
[ -n "$protocol" ]
# A release with another protocol reads another family, so an image never reaches a control plane that would refuse it.
family=nsgo-runner-p$protocol
name=nsgo-runner-${commit:0:12}-$(date -u +%Y%m%d%H%M%S)
builder=$name-build trial=$name-trial
work=$(mktemp -d)
machines=() image=''

compute() { gcloud --project="$project" --quiet compute "$@"; }
cleanup() {
  for machine in "${machines[@]}"; do
    compute instances delete "$machine" --zone="$zone" >/dev/null 2>&1 || echo "check that the machine $machine is deleted" >&2
  done
  if [ -n "$image" ]; then
    compute images delete "$image" >/dev/null 2>&1 || echo "check that the image $image is deleted" >&2
  fi
  rm -rf "$work"
}
trap cleanup EXIT
# machine NAME OPTION...: creates one that Compute Engine deletes after two hours, should this script be killed.
machine() {
  machines+=("$1")
  compute instances create "$1" --zone="$zone" --machine-type=e2-standard-4 --network="$network" --subnet="$network" \
    --no-address --no-service-account --no-scopes --boot-disk-type=pd-balanced \
    --max-run-duration=2h --instance-termination-action=DELETE "${@:2}" >/dev/null
}
# await MACHINE MARKER: waits until the serial console says MARKER-OK, and stops when it says MARKER-FAILED.
await() {
  local console=$work/$1 last=$((SECONDS + ${WAIT_SECONDS:-3600}))
  : >"$console"
  until [ "$SECONDS" -gt "$last" ]; do
    compute instances get-serial-port-output "$1" --zone="$zone" >"$console.new" 2>/dev/null && mv "$console.new" "$console"
    if grep -q "$2-OK" "$console"; then return; fi
    if grep -q "$2-FAILED" "$console"; then break; fi
    sleep "${POLL_SECONDS:-10}"
  done
  echo "$1 did not report $2-OK; the end of its console:" >&2
  tail -n 60 "$console" >&2
  exit 1
}

echo "Building $name from commit $commit"
machine "$builder" --image-family=debian-12 --image-project=debian-cloud --boot-disk-size=20GB \
  --metadata="labic-commit=$commit" --metadata-from-file=startup-script="$root/deploy/gcp-runner-image.sh"
await "$builder" IMAGE-BUILD
# An image of a disk in use can miss files.
last=$((SECONDS + ${WAIT_SECONDS:-600}))
until [ "$(compute instances describe "$builder" --zone="$zone" --format='value(status)')" = TERMINATED ]; do
  if [ "$SECONDS" -gt "$last" ]; then
    echo "$builder does not stop" >&2
    exit 1
  fi
  sleep "${POLL_SECONDS:-10}"
done
base=$(compute disks describe "$builder" --zone="$zone" --format='value(sourceImage.basename())')
image=$name
compute images create "$image" --source-disk="$builder" --source-disk-zone="$zone" --description="NSGo Cloud build machine" \
  --labels="commit=$commit,protocol=$protocol,go=${GO_VERSION//./-},nsgo=${NSGO_VERSION//./-},nsgo-earlier=${NSGO_EARLIER_VERSION//./-},base=$base" >/dev/null

# The machine starts like that of a real build, with this program in place of the runner.
cat >"$work/checks.sh" <<'SCRIPT'
#!/bin/bash
# The first builds use the caches of the image, and the last one shows how long it takes without them.
try=/usr/local/share/labic/try-builds.sh
. /usr/local/share/labic/versions.env
if labic-build-runner -version && $try "$NSGO_VERSION" linux_x64 windows_x64 android_arm64 && $try "$NSGO_EARLIER_VERSION" linux_x64 && $try -cold "$NSGO_VERSION" linux_x64; then
  echo TRIAL-OK
else
  echo TRIAL-FAILED
fi
SCRIPT
runner=/usr/local/bin/labic-build-runner
startup=$root/internal/launcher/gcp-startup.sh
grep -q "$runner" "$startup"
{
  echo '#!/bin/bash'
  echo "cat >/usr/local/bin/labic-trial <<'CHECKS'"
  cat "$work/checks.sh"
  echo CHECKS
  echo 'chmod 0755 /usr/local/bin/labic-trial'
  # The trial builds download everything once without the caches, and send little.
  sed "s|$runner|/usr/local/bin/labic-trial|; s|@LABIC_SEND_BYTES@|1073741824|g" "$startup"
} >"$work/trial.sh"
machine "$trial" --image="$image" --boot-disk-size=60GB --metadata-from-file=startup-script="$work/trial.sh"
await "$trial" TRIAL
grep -oE 'TRIAL-BUILT .*' "$work/$trial"
"$root/scripts/gcp-probe.sh" "$project" "$zone" "projects/$project/global/images/$image" "$network"

compute images update "$image" --family="$family" >/dev/null
image=''
echo "Published $name. New builds use it with LABIC_BUILD_GCP_IMAGE=projects/$project/global/images/family/$family"
compute images list --no-standard-images --show-deprecated --filter="family=$family" --sort-by='~creationTimestamp' --format='value(name)' | tail -n +4 >"$work/old"
while read -r old; do
  compute images delete "$old" >/dev/null </dev/null
  echo "Deleted the old image $old"
done <"$work/old"
