#!/bin/sh
# The startup script of a GCP build machine, run as root. The launcher fills in the three settings. scripts/gcp-probe.sh runs this file with its own program in place of the runner.
set -eu
# Firewall rules of the network do not apply to the metadata server, which has this script, so the machine keeps every user but root away from it. Port 53 stays open, because the same address resolves names.
iptables -I OUTPUT -d 169.254.169.254 -p tcp ! --dport 53 -m owner ! --uid-owner 0 -j REJECT
# What a machine sends costs money. It sends at up to 200 Mbit/s, and after @LABIC_SEND_BYTES@ bytes at 1 Mbit/s, which is enough to report the end of the build. The build's user can change neither.
device=$(ip -o -4 route show default | sed -n '1s/.* dev \([^ ]*\).*/\1/p')
tc qdisc replace dev "$device" root handle 1: htb default 1
tc class add dev "$device" parent 1: classid 1:1 htb rate 200mbit
tc class add dev "$device" parent 1: classid 1:2 htb rate 1mbit
tc filter add dev "$device" parent 1: protocol ip prio 1 handle 1 fw classid 1:2
iptables -t mangle -A OUTPUT ! -o lo -m quota ! --quota @LABIC_SEND_BYTES@ -j MARK --set-mark 1
export LABIC_URL='@LABIC_URL@' LABIC_LAUNCH_TOKEN='@LABIC_LAUNCH_TOKEN@'
runuser -u builder --preserve-environment -- /usr/local/bin/labic-build-runner || true
# The machine must not shut itself down: Compute Engine forgets the time limit of a stopped instance, and its disk would stay. What the build left running ends here, and the control plane deletes the machine.
pkill -KILL -u builder || true
