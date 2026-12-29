#!/bin/bash
# gcp-network.sh PROJECT REGION [NAME]: makes the network of the build machines in a dedicated Google Cloud project, named nsgo-builds by default. It can run again at any time, and then puts changed rules and NAT settings back. docs/builds.md explains it.
#
# Machines reach the internet on the web ports only, through Cloud NAT or through a public address of their own, which build machines never get and on-demand runners can have. The rules are for every machine and address of the network: nothing can connect to them, and they cannot connect to each other or to other internal hosts. No firewall rule covers the metadata server of Compute Engine: internal/launcher/gcp-startup.sh closes it on the machine.
set -euo pipefail
if [ $# -lt 2 ]; then
  echo "usage: gcp-network.sh PROJECT REGION [NAME]" >&2
  exit 2
fi
project=$1 region=$2 name=${3:-nsgo-builds}
if [ "$name" = default ]; then
  echo "the control plane refuses a network named default" >&2
  exit 2
fi

gc() { gcloud --project="$project" --quiet "$@"; }
compute() { gc compute "$@"; }
exists() { compute "$@" >/dev/null 2>&1; }

# rule NAME DIRECTION ACTION FLAGS...
rule() {
  local rule=$name-$1 direction=$2 action=$3
  shift 3
  if exists firewall-rules describe "$rule"; then
    # The direction and the action of a rule cannot change.
    compute firewall-rules update "$rule" --no-disabled "$@"
  else
    compute firewall-rules create "$rule" --network="$name" --direction="$direction" --action="$action" "$@"
  fi
}

gc services enable compute.googleapis.com

exists networks describe "$name" ||
  compute networks create "$name" --subnet-mode=custom --description="NSGo Cloud build machines"

# The firewall comes first, so that no machine is ever on the network without it. Private addresses are closed before the web ports are opened, and the last rule closes everything else, mail ports included.
rule deny-ingress INGRESS DENY --priority=100 --rules=all --source-ranges=0.0.0.0/0
rule deny-internal EGRESS DENY --priority=100 --rules=all \
  --destination-ranges=10.0.0.0/8,100.64.0.0/10,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,240.0.0.0/4
rule allow-web EGRESS ALLOW --priority=200 --rules=tcp:80,tcp:443 --destination-ranges=0.0.0.0/0
rule deny-egress EGRESS DENY --priority=1000 --rules=all --destination-ranges=0.0.0.0/0

# The metadata of the flow logs has the name of the machine, which leads to its build.
if exists networks subnets describe "$name" --region="$region"; then
  compute networks subnets update "$name" --region="$region" --enable-flow-logs --logging-metadata=include-all
else
  compute networks subnets create "$name" --network="$name" --region="$region" --range=10.200.0.0/20 \
    --stack-type=IPV4_ONLY --enable-flow-logs --logging-metadata=include-all
fi

exists routers describe "$name" --region="$region" ||
  compute routers create "$name" --network="$name" --region="$region"
# A build opens many connections to the same module proxy, more than the 64 ports a machine gets by default.
nat=(--router="$name" --region="$region" --nat-custom-subnet-ip-ranges="$name" --auto-allocate-nat-external-ips
  --enable-dynamic-port-allocation --min-ports-per-vm=64 --max-ports-per-vm=4096 --enable-logging --log-filter=ERRORS_ONLY)
if exists routers nats describe "$name" --router="$name" --region="$region"; then
  compute routers nats update "$name" "${nat[@]}"
else
  compute routers nats create "$name" "${nat[@]}"
fi

echo
echo "Firewall rules of the network. A rule that is not from this script can open it:"
compute firewall-rules list --filter="network~/$name\$" --sort-by=priority \
  --format="table(name,direction,priority,disabled,allowed[].map().firewall_rule().list():label=ALLOW,denied[].map().firewall_rule().list():label=DENY)"
echo
echo "LABIC_BUILD_GCP_PROJECT=$project"
echo "LABIC_BUILD_GCP_NETWORK=$name"
echo "LABIC_BUILD_GCP_SUBNET=$name"
