#!/bin/sh
# The startup script of a GCP build machine, run as root. The launcher fills in the two settings. scripts/gcp-probe.sh runs this file with its own program in place of the runner.
set -eu
# Firewall rules of the network do not apply to the metadata server, which has this script, so the machine keeps every user but root away from it. Port 53 stays open, because the same address resolves names.
iptables -I OUTPUT -d 169.254.169.254 -p tcp ! --dport 53 -m owner ! --uid-owner 0 -j REJECT
export LABIC_URL='@LABIC_URL@' LABIC_LAUNCH_TOKEN='@LABIC_LAUNCH_TOKEN@'
runuser -u builder --preserve-environment -- /usr/local/bin/labic-build-runner || true
# The machine must not shut itself down: Compute Engine forgets the time limit of a stopped instance, and its disk would stay. What the build left running ends here, and the control plane deletes the machine.
pkill -KILL -u builder || true
