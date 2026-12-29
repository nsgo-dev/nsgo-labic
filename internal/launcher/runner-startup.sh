#!/bin/sh
# The startup script of an on-demand Linux machine, run as root. It runs one GitHub Actions runner for one job, as the user "runner". The launcher fills in the settings.
set -eu
# Firewall rules of the network do not apply to the metadata server, which has this script, so the machine keeps every user but root away from it. Port 53 stays open, because the same address resolves names. A job with sudo can take this rule away.
iptables -I OUTPUT -d 169.254.169.254 -p tcp ! --dport 53 -m owner ! --uid-owner 0 -j REJECT
dir=/opt/actions-runner
sudo='@SUDO@'

id runner >/dev/null 2>&1 || useradd --create-home --shell /bin/bash runner
if [ "$sudo" = true ]; then
  echo 'runner ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/labic-runner
  chmod 0440 /etc/sudoers.d/labic-runner
  if getent group docker >/dev/null; then usermod -aG docker runner; fi
fi

# An image without the runner gets the one that GitHub offers now.
if [ ! -x "$dir/run.sh" ]; then
  mkdir -p "$dir"
  archive=$(mktemp)
  curl -fsSL --retry 5 --retry-connrefused -o "$archive" '@PACKAGE_URL@'
  echo "@PACKAGE_SHA256@  $archive" | sha256sum -c - >/dev/null
  tar -xzf "$archive" -C "$dir"
  rm "$archive"
  ldconfig -p | grep -q libicu || "$dir/bin/installdependencies.sh"
fi
chown -R runner: "$dir"

# Desktop programs and their tests need the user's runtime directory, which systemd makes for a user that lingers.
XDG_RUNTIME_DIR=/run/user/$(id -u runner)
loginctl enable-linger runner || true
timeout 30 sh -c "until [ -d $XDG_RUNTIME_DIR ]; do sleep 0.1; done" || true

# The runner takes its configuration from the environment and removes it there before it starts a job, so it is not in the list of processes.
ACTIONS_RUNNER_INPUT_JITCONFIG='@JIT_CONFIG@'
export XDG_RUNTIME_DIR ACTIONS_RUNNER_INPUT_JITCONFIG
runuser --login runner --whitelist-environment=XDG_RUNTIME_DIR,ACTIONS_RUNNER_INPUT_JITCONFIG --command="$dir/run.sh" || true
# The machine must not shut itself down: Compute Engine forgets the time limit of a stopped instance, and its disk would stay. What the job left running ends here, and the control plane deletes the machine.
pkill -KILL -u runner || true
