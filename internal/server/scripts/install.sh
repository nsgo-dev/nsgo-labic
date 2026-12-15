#!/bin/sh
# Installs the Labic host agent and its GitHub Actions runner, then starts the
# agent as a background service. Run with --help for the options.
set -eu

usage() {
  cat <<'USAGE'
Usage: install.sh [options]
  --url URL              Control plane URL (required)
  --token TOKEN          Enrollment token; omit to be prompted
  --labels LABELS        Comma separated extra runner labels
  --max-jobs N           Concurrent runner slots (default 1)
  --runner-dir DIR       Use an existing unpacked actions runner in DIR
  --monitor-only         Do not install or use an actions runner
  --runner-version VER   actions/runner version (default 2.339.0)
  --runner-sha256 HEX    Required when --runner-version is not the default
  --prefix DIR           Install directory (default ~/.local/share/labic)
  --state-dir DIR        Agent state directory (default ~/.local/state/labic-agent)
  --no-service           Run in the background instead of a system service
  -h, --help             Show this help

The script downloads the agent binary from the control plane, verifies its
SHA-256, installs the actions runner when needed, enrolls the host once, and
starts the agent as a user service (launchd on macOS, systemd --user on Linux).
An existing state file is reused, so re-running the script restarts the same
agent without a token.
USAGE
}

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    openssl dgst -sha256 "$1" | awk '{print $NF}'
  fi
}

abspath() {
  case "$1" in
    /*) printf '%s' "$1" ;;
    *) printf '%s/%s' "$(pwd)" "$1" ;;
  esac
}

xml_escape() {
  printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

systemd_quote() {
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'
}

url="${LABIC_URL:-}"
token="${LABIC_ENROLL_TOKEN:-}"
labels=""
max_jobs="1"
runner_dir=""
runner_dir_given=0
runner_version="${ACTIONS_RUNNER_VERSION:-2.339.0}"
runner_sha256=""
monitor_only=0
no_service=0
prefix="${LABIC_PREFIX:-$HOME/.local/share/labic}"
state_dir="${LABIC_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/labic-agent}"

while [ $# -gt 0 ]; do
  case "$1" in
    --url) [ $# -ge 2 ] || die "missing value for --url"; url="$2"; shift 2 ;;
    --token) [ $# -ge 2 ] || die "missing value for --token"; token="$2"; shift 2 ;;
    --labels) [ $# -ge 2 ] || die "missing value for --labels"; labels="$2"; shift 2 ;;
    --max-jobs) [ $# -ge 2 ] || die "missing value for --max-jobs"; max_jobs="$2"; shift 2 ;;
    --runner-dir) [ $# -ge 2 ] || die "missing value for --runner-dir"; runner_dir="$2"; runner_dir_given=1; shift 2 ;;
    --monitor-only) monitor_only=1; shift ;;
    --runner-version) [ $# -ge 2 ] || die "missing value for --runner-version"; runner_version="$2"; shift 2 ;;
    --runner-sha256) [ $# -ge 2 ] || die "missing value for --runner-sha256"; runner_sha256="$2"; shift 2 ;;
    --prefix) [ $# -ge 2 ] || die "missing value for --prefix"; prefix="$2"; shift 2 ;;
    --state-dir) [ $# -ge 2 ] || die "missing value for --state-dir"; state_dir="$2"; shift 2 ;;
    --no-service) no_service=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) printf 'error: unknown option %s\n' "$1" >&2; usage >&2; exit 2 ;;
  esac
done

[ -n "$url" ] || { usage >&2; die "--url is required"; }
url="${url%/}"
case "$max_jobs" in ''|*[!0-9]*) die "--max-jobs must be a number" ;; esac
if [ "$max_jobs" -lt 1 ] || [ "$max_jobs" -gt 64 ]; then
  die "--max-jobs must be between 1 and 64"
fi
prefix=$(abspath "$prefix")
state_dir=$(abspath "$state_dir")
if [ "$runner_dir_given" = 1 ]; then
  runner_dir=$(abspath "$runner_dir")
fi

command -v curl >/dev/null 2>&1 || die "curl is required"

os=$(uname -s | tr 'ABCDEFGHIJKLMNOPQRSTUVWXYZ' 'abcdefghijklmnopqrstuvwxyz')
case "$os" in
  linux|darwin) ;;
  *) die "unsupported operating system: $os (use install.ps1 on Windows)" ;;
esac
machine=$(uname -m)
case "$machine" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture: $machine" ;;
esac
target="$os-$arch"

bin="$prefix/bin/labic-agent"
log="$prefix/agent.log"
state_file="$state_dir/agent.json"

if [ ! -f "$state_file" ] && [ -z "$token" ]; then
  if (: < /dev/tty) 2>/dev/null; then
    printf 'Enrollment token: ' > /dev/tty
    saved_tty=$(stty -g < /dev/tty 2>/dev/null || true)
    if [ -n "$saved_tty" ]; then stty -echo < /dev/tty 2>/dev/null || true; fi
    IFS= read -r token < /dev/tty || token=""
    if [ -n "$saved_tty" ]; then stty "$saved_tty" < /dev/tty 2>/dev/null || true; fi
    printf '\n' > /dev/tty
  fi
fi
if [ ! -f "$state_file" ] && [ -z "$token" ]; then
  printf 'error: no enrollment token; pass --token or set LABIC_ENROLL_TOKEN\n' >&2
  usage >&2
  exit 2
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/labic-install.XXXXXX")
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT INT TERM

printf 'Downloading labic-agent for %s\n' "$target"
mkdir -p "$prefix/bin" "$state_dir"
chmod 700 "$state_dir" 2>/dev/null || true
if ! curl -fsSL --retry 3 "$url/labic-agent/$target/labic-agent" -o "$tmp/labic-agent"; then
  die "could not download the agent binary from $url (is LABIC_AGENT_DIST_DIR configured on the platform?)"
fi
if ! curl -fsSL "$url/labic-agent/$target/sha256" -o "$tmp/agent.sha256"; then
  die "could not download the agent checksum"
fi
expected=$(awk 'NR==1 {print $1}' "$tmp/agent.sha256")
actual=$(sha256_file "$tmp/labic-agent")
if [ "$expected" != "$actual" ]; then
  die "agent binary checksum mismatch"
fi
install -m 0755 "$tmp/labic-agent" "$bin"

runner_present() {
  dir="$1"
  if [ "$max_jobs" -gt 1 ]; then
    i=1
    while [ "$i" -le "$max_jobs" ]; do
      if [ ! -f "$dir/$i/config.sh" ] || [ ! -f "$dir/$i/run.sh" ]; then return 1; fi
      i=$((i + 1))
    done
    return 0
  fi
  [ -f "$dir/config.sh" ] && [ -f "$dir/run.sh" ]
}

pinned_runner_sha() {
  if [ "$runner_version" != "2.339.0" ]; then
    return 0
  fi
  case "$1" in
    linux-x64) printf '%s' "f0838d46be1acab720e7d01fdb60ff7b3b5b6c763c3de9d045aadfcbbb4a1599" ;;
    linux-arm64) printf '%s' "e129f0ffb318df105d5bfe077981e1e064fda500be5e9f115574f490d0e21429" ;;
    osx-x64) printf '%s' "c71fdd3b8544d96690619995332493c75e106f84784adbe215afc1e347e46763" ;;
    osx-arm64) printf '%s' "663c02b9a236af59c56083952e19e0e8a92db6118f6dd6bb57f65bb40085d1a0" ;;
  esac
}

install_runner() {
  target_dir="$1"
  case "$target" in
    linux-amd64) asset=linux-x64 ;;
    linux-arm64) asset=linux-arm64 ;;
    darwin-amd64) asset=osx-x64 ;;
    darwin-arm64) asset=osx-arm64 ;;
  esac
  expected="$runner_sha256"
  if [ -z "$expected" ]; then expected=$(pinned_runner_sha "$asset"); fi
  if [ -z "$expected" ]; then
    die "--runner-sha256 is required when installing actions runner $runner_version"
  fi
  archive="actions-runner-$asset-$runner_version.tar.gz"
  printf 'Downloading actions runner %s for %s\n' "$runner_version" "$asset"
  if ! curl -fsSL --retry 3 "https://github.com/actions/runner/releases/download/v$runner_version/$archive" -o "$tmp/$archive"; then
    die "could not download the actions runner; use --monitor-only or --runner-dir DIR for an offline runner"
  fi
  actual=$(sha256_file "$tmp/$archive")
  if [ "$actual" != "$expected" ]; then
    die "actions runner checksum mismatch"
  fi
  mkdir -p "$tmp/runner"
  tar -xzf "$tmp/$archive" -C "$tmp/runner" || die "could not extract the actions runner"
  if [ "$max_jobs" -gt 1 ]; then
    i=1
    while [ "$i" -le "$max_jobs" ]; do
      mkdir -p "$target_dir/$i"
      cp -R "$tmp/runner/." "$target_dir/$i/"
      chmod +x "$target_dir/$i/config.sh" "$target_dir/$i/run.sh" 2>/dev/null || true
      i=$((i + 1))
    done
  else
    mkdir -p "$target_dir"
    cp -R "$tmp/runner/." "$target_dir/"
    chmod +x "$target_dir/config.sh" "$target_dir/run.sh" 2>/dev/null || true
  fi
}

if [ "$monitor_only" = 0 ]; then
  if [ "$runner_dir_given" = 1 ]; then
    if ! runner_present "$runner_dir"; then
      die "no actions runner scripts in $runner_dir (expected config.sh and run.sh); omit --runner-dir to download one"
    fi
  else
    runner_dir="$prefix/actions-runner"
    if ! runner_present "$runner_dir"; then
      install_runner "$runner_dir"
    fi
  fi
fi

start_offset() {
  if [ -f "$log" ]; then wc -c < "$log" | tr -d ' '; else printf '0'; fi
}

log_since() {
  if [ -f "$log" ]; then tail -c "+$(( $1 + 1 ))" "$log" 2>/dev/null || true; fi
}

wait_connected() {
  offset="$1"
  pid="${2:-}"
  i=0
  while [ "$i" -lt 50 ]; do
    if log_since "$offset" | grep -q "agent connected"; then
      return 0
    fi
    if [ -n "$pid" ] && ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.5
    i=$((i + 1))
  done
  return 1
}

start_agent_bg() {
  mode="$1"
  set -- "$bin" --url "$url" --state-dir "$state_dir"
  if [ -n "$labels" ]; then set -- "$@" --labels "$labels"; fi
  if [ "$max_jobs" -gt 1 ]; then set -- "$@" --max-jobs "$max_jobs"; fi
  if [ -n "$runner_dir" ] && [ "$monitor_only" = 0 ]; then set -- "$@" --runner-dir "$runner_dir"; fi
  if [ "$mode" = register ]; then set -- "$@" --register-token "$token"; fi
  "$@" >>"$log" 2>&1 &
  agent_pid=$!
}

failure() {
  offset="$1"
  output=$(log_since "$offset")
  case "$output" in
    *"already used"*|*"expired"*|*"is not valid"*)
      printf 'error: the enrollment token is not valid, was already used, or has expired. Generate a new token in the dashboard and run the installer again.\n' >&2
      ;;
    *)
      printf 'error: the agent did not connect. Last log lines:\n' >&2
      printf '%s\n' "$output" | tail -n 5 >&2
      ;;
  esac
  printf 'Log: %s\n' "$log" >&2
  exit 1
}

xml_plist() {
  plist_dir="$HOME/Library/LaunchAgents"
  plist="$plist_dir/dev.labic.agent.plist"
  mkdir -p "$plist_dir"
  set -- "$bin" --url "$url" --state-dir "$state_dir"
  if [ -n "$labels" ]; then set -- "$@" --labels "$labels"; fi
  if [ "$max_jobs" -gt 1 ]; then set -- "$@" --max-jobs "$max_jobs"; fi
  if [ -n "$runner_dir" ] && [ "$monitor_only" = 0 ]; then set -- "$@" --runner-dir "$runner_dir"; fi
  {
    printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>'
    printf '%s\n' '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">'
    printf '%s\n' '<plist version="1.0"><dict>'
    printf '%s\n' '<key>Label</key><string>dev.labic.agent</string>'
    printf '%s\n' '<key>ProgramArguments</key><array>'
    for arg in "$@"; do printf '<string>%s</string>\n' "$(xml_escape "$arg")"; done
    printf '%s\n' '</array>'
    printf '%s\n' '<key>RunAtLoad</key><true/>' '<key>KeepAlive</key><true/>'
    printf '<key>StandardOutPath</key><string>%s</string>\n' "$(xml_escape "$log")"
    printf '<key>StandardErrorPath</key><string>%s</string>\n' "$(xml_escape "$log")"
    printf '%s\n' '</dict></plist>'
  } > "$plist"
  launchctl bootout "gui/$(id -u)/dev.labic.agent" 2>/dev/null || true
  launchctl bootstrap "gui/$(id -u)" "$plist" >/dev/null 2>&1
}

install_launchd() {
  command -v launchctl >/dev/null 2>&1 || return 1
  xml_plist
}

install_systemd() {
  command -v systemctl >/dev/null 2>&1 || return 1
  if [ "$(id -u)" = "0" ]; then
    unit_dir="/etc/systemd/system"
    scope=""
    wanted="multi-user.target"
  else
    systemctl --user show-environment >/dev/null 2>&1 || return 1
    unit_dir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
    scope="--user"
    wanted="default.target"
  fi
  unit="$unit_dir/labic-agent.service"
  mkdir -p "$unit_dir"
  set -- "$bin" --url "$url" --state-dir "$state_dir"
  if [ -n "$labels" ]; then set -- "$@" --labels "$labels"; fi
  if [ "$max_jobs" -gt 1 ]; then set -- "$@" --max-jobs "$max_jobs"; fi
  if [ -n "$runner_dir" ] && [ "$monitor_only" = 0 ]; then set -- "$@" --runner-dir "$runner_dir"; fi
  exec_line=""
  for arg in "$@"; do
    quoted=$(systemd_quote "$arg")
    if [ -z "$exec_line" ]; then exec_line="\"$quoted\""; else exec_line="$exec_line \"$quoted\""; fi
  done
  {
    printf '%s\n' '[Unit]' 'Description=Labic host agent' 'After=network-online.target'
    printf '\n'
    printf '%s\n' '[Service]' "ExecStart=$exec_line" 'Restart=always' 'RestartSec=5'
    printf 'StandardOutput=append:%s\n' "$log"
    printf 'StandardError=append:%s\n' "$log"
    printf '\n'
    printf '%s\n' '[Install]' "WantedBy=$wanted"
  } > "$unit"
  if [ -n "$scope" ]; then
    systemctl --user daemon-reload || return 1
    systemctl --user enable --now labic-agent.service || return 1
  else
    systemctl daemon-reload || return 1
    systemctl enable --now labic-agent.service || return 1
  fi
}

service_kind=""
install_service() {
  case "$os" in
    darwin)
      if install_launchd; then service_kind=launchd; else service_kind=nohup; start_agent_bg normal; fi
      ;;
    linux)
      if install_systemd; then service_kind=systemd; else service_kind=nohup; start_agent_bg normal; fi
      ;;
  esac
}

log_offset=$(start_offset)
if [ ! -f "$state_file" ]; then
  printf 'Enrolling host with the control plane\n'
  start_agent_bg register
  if ! wait_connected "$log_offset" "$agent_pid"; then
    kill "$agent_pid" 2>/dev/null || true
    failure "$log_offset"
  fi
  if [ ! -f "$state_file" ]; then
    kill "$agent_pid" 2>/dev/null || true
    die "the agent connected without writing its state file in $state_dir"
  fi
  if [ "$no_service" = 1 ]; then
    printf 'Agent connected and running in the background (pid %s).\nLog: %s\nStop: kill %s\nDashboard: %s/dashboard\n' "$agent_pid" "$log" "$agent_pid" "$url"
    exit 0
  fi
  kill "$agent_pid" 2>/dev/null || true
  i=0
  while kill -0 "$agent_pid" 2>/dev/null && [ "$i" -lt 10 ]; do
    sleep 0.2
    i=$((i + 1))
  done
  kill -9 "$agent_pid" 2>/dev/null || true
else
  printf 'Reusing the enrolled agent in %s\n' "$state_dir"
fi

log_offset=$(start_offset)
if [ "$no_service" = 1 ]; then
  start_agent_bg normal
  if ! wait_connected "$log_offset" "$agent_pid"; then
    kill "$agent_pid" 2>/dev/null || true
    failure "$log_offset"
  fi
  printf 'Agent connected and running in the background (pid %s).\nLog: %s\nStop: kill %s\nDashboard: %s/dashboard\n' "$agent_pid" "$log" "$agent_pid" "$url"
  exit 0
fi

install_service
if wait_connected "$log_offset" ""; then
  printf 'Agent connected.\nLog: %s\nDashboard: %s/dashboard\n' "$log" "$url"
  case "$service_kind" in
    launchd) printf 'Service: launchd dev.labic.agent\nStop: launchctl bootout gui/%s/dev.labic.agent\n' "$(id -u)" ;;
    systemd)
      if [ "$(id -u)" = "0" ]; then
        printf 'Service: systemd labic-agent.service\nStop: systemctl disable --now labic-agent.service\nRestart: systemctl restart labic-agent.service\n'
      else
        printf 'Service: systemd --user labic-agent.service\nStop: systemctl --user disable --now labic-agent.service\nRestart: systemctl --user restart labic-agent.service\n'
      fi
      ;;
    nohup) printf 'Agent running in the background (pid %s).\nStop: kill %s\n' "${agent_pid:-?}" "${agent_pid:-?}" ;;
  esac
else
  printf 'warning: the service started but the agent has not logged a connection yet. Check %s\n' "$log" >&2
  tail -n 5 "$log" 2>/dev/null >&2 || true
  exit 1
fi
