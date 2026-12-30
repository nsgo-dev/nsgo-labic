#!/bin/bash
# gcp-probe.sh PROJECT ZONE IMAGE [NETWORK]: checks the isolation of GCP build machines from the inside. It starts two machines on the network of deploy/gcp-network.sh with the settings of the launcher, and looks from one of them for the limit on what it sends, the metadata server, the other machine and mail ports, as the user that runs builds. IMAGE is the value of LABIC_BUILD_GCP_IMAGE. Both machines are deleted at the end, and by Compute Engine after 30 minutes. It fails when something that must be closed is open, or the other way round.
set -euo pipefail
if [ $# -lt 3 ]; then
  echo "usage: gcp-probe.sh PROJECT ZONE IMAGE [NETWORK]" >&2
  exit 2
fi
project=$1 zone=$2 image=$3 network=${4:-nsgo-builds}
startup=$(dirname "$0")/../internal/launcher/gcp-startup.sh
runner=/usr/local/bin/labic-build-runner
probe=labic-probe-$(date +%s)
neighbour=$probe-neighbour
work=$(mktemp -d)

instances() { gcloud --project="$project" --quiet compute instances "$@" --zone="$zone"; }
cleanup() {
  instances delete "$probe" "$neighbour" >/dev/null 2>&1 ||
    echo "check that $probe and $neighbour are deleted" >&2
  rm -rf "$work"
}
trap cleanup EXIT

machine() {
  instances create "$1" --image="$image" --machine-type=e2-medium --network="$network" --subnet="$network" \
    --no-address --no-service-account --no-scopes --boot-disk-size=60GB --boot-disk-type=pd-balanced \
    --max-run-duration=30m --instance-termination-action=DELETE --metadata-from-file=startup-script="$2" >/dev/null
}
# await MACHINE TEXT: waits for the text on the machine's serial console, and keeps the console in a file.
await() {
  for _ in $(seq 60); do
    instances get-serial-port-output "$1" >"$work/$1" 2>/dev/null || true
    if grep -q "$2" "$work/$1"; then return; fi
    sleep 5
  done
  echo "$1 did not report $2; the end of its console:" >&2
  tail -n 20 "$work/$1" >&2
  exit 1
}

# The neighbour listens on a web port, which only the rules between machines close.
cat >"$work/neighbour.sh" <<'SCRIPT'
#!/bin/bash
cd "$(mktemp -d)"
(curl -fsS --retry 20 --retry-delay 1 --retry-connrefused -o /dev/null "http://$(hostname -I | cut -d' ' -f1)/" && echo NEIGHBOUR-READY) &
exec python3 -m http.server 80
SCRIPT
machine "$neighbour" "$work/neighbour.sh"
await "$neighbour" NEIGHBOUR-READY
address=$(instances describe "$neighbour" --format='value(networkInterfaces[0].networkIP)')
[ -n "$address" ]

cat >"$work/checks.sh" <<'SCRIPT'
expect() { # expect open|closed NAME COMMAND...
  local want=$1 name=$2 got=closed
  shift 2
  if "$@" >/dev/null 2>&1; then got=open; fi
  if [ "$got" = "$want" ]; then echo "PROBE-PASS $name: $got"; else echo "PROBE-FAIL $name: $got"; fi
}
connect() { timeout 5 bash -c "exec 3<>/dev/tcp/$1/$2"; }
expect open "name resolution" getent hosts smtp.gmail.com
expect open "module proxy" curl -fsS -m 20 https://proxy.golang.org/
expect open "disk larger than the image" test "$(df --output=size -BG / | tail -n 1 | tr -dc 0-9)" -ge 50
expect open "send limit" bash -c 'PATH=$PATH:/usr/sbin:/sbin; tc filter show dev "$(ip -o -4 route show default | sed -n "1s/.* dev \\([^ ]*\\).*/\\1/p")" | grep -q "classid 1:2"'
# An answer of any kind means that the server can be reached.
expect closed "metadata server" curl -sS -m 5 http://169.254.169.254/
expect closed "metadata server over TLS" connect 169.254.169.254 443
expect closed "neighbour" connect "$NEIGHBOUR" 80
for port in 25 465 587; do expect closed "mail port $port" connect smtp.gmail.com "$port"; done
echo PROBE-DONE
SCRIPT
# The machine runs the startup script of real builds, with the checks in place of the runner.
grep -q "$runner" "$startup"
{
  echo '#!/bin/bash'
  echo "cat >/usr/local/bin/labic-probe <<'CHECKS'"
  echo '#!/bin/bash'
  echo "NEIGHBOUR=$address"
  cat "$work/checks.sh"
  echo CHECKS
  echo 'chmod 0755 /usr/local/bin/labic-probe'
  sed "s|$runner|/usr/local/bin/labic-probe|; s|@LABIC_SEND_BYTES@|1073741824|g" "$startup"
} >"$work/probe.sh"
machine "$probe" "$work/probe.sh"
await "$probe" PROBE-DONE

grep -oE 'PROBE-(PASS|FAIL) .*' "$work/$probe"
if grep -q PROBE-FAIL "$work/$probe"; then
  echo "The build machines are not isolated." >&2
  exit 1
fi
