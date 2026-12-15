# Installs the Labic host agent and its GitHub Actions runner on Windows, then
# starts the agent from a per-user scheduled task.
param(
  [string]$Url = $env:LABIC_URL,
  [string]$Token = $env:LABIC_ENROLL_TOKEN,
  [string]$Labels = "",
  [int]$MaxJobs = 1,
  [string]$RunnerDir = "",
  [switch]$MonitorOnly,
  [string]$RunnerVersion = "2.339.0",
  [string]$RunnerSha256 = "",
  [string]$Prefix = "",
  [string]$StateDir = "",
  [switch]$NoService
)

$ErrorActionPreference = "Stop"

function Fail([string]$Message) {
  Write-Error $Message
  exit 1
}

if (-not $Url) {
  Fail "Usage: install.ps1 -Url <control-plane-url> [-Token <token>] [-Labels <labels>] [-MaxJobs N] [-RunnerDir <dir>] [-MonitorOnly] [-NoService]"
}
$Url = $Url.TrimEnd("/")
if ($MaxJobs -lt 1 -or $MaxJobs -gt 64) { Fail "-MaxJobs must be between 1 and 64" }
if (-not $Prefix) { $Prefix = Join-Path $env:LOCALAPPDATA "Labic" }
if (-not $StateDir) { $StateDir = Join-Path $Prefix "state" }
$Prefix = [System.IO.Path]::GetFullPath($Prefix)
$StateDir = [System.IO.Path]::GetFullPath($StateDir)
if ($RunnerDir) { $RunnerDir = [System.IO.Path]::GetFullPath($RunnerDir) }

$archName = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLower()
switch ($archName) {
  "x64" { $arch = "amd64"; $runnerAsset = "win-x64" }
  "arm64" { $arch = "arm64"; $runnerAsset = "win-arm64" }
  default { Fail "unsupported architecture: $archName" }
}
$target = "windows-$arch"
$binDir = Join-Path $Prefix "bin"
$bin = Join-Path $binDir "labic-agent.exe"
$log = Join-Path $Prefix "agent.log"
$stateFile = Join-Path $StateDir "agent.json"

New-Item -ItemType Directory -Force -Path $binDir, $StateDir | Out-Null

$tokenProvided = $false
if (-not (Test-Path $stateFile)) {
  if (-not $Token) {
    try { $Token = Read-Host "Enrollment token" } catch { Fail "no enrollment token; pass -Token or set LABIC_ENROLL_TOKEN" }
  }
  if (-not $Token) { Fail "no enrollment token; pass -Token or set LABIC_ENROLL_TOKEN" }
  $tokenProvided = $true
}

$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("labic-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $tmp | Out-Null

function Log-Length {
  if (Test-Path $log) { return (Get-Item $log).Length }
  return 0
}

function Read-NewLog([long]$Offset) {
  if (-not (Test-Path $log)) { return "" }
  $stream = [System.IO.File]::Open($log, "Open", "Read", "ReadWrite")
  try {
    [void]$stream.Seek($Offset, "Begin")
    $reader = New-Object System.IO.StreamReader($stream)
    return $reader.ReadToEnd()
  } finally {
    $stream.Close()
  }
}

function Quote-Arg([string]$Value) {
  if ($Value -match '[\s"]') { return '"' + ($Value -replace '"', '\"') + '"' }
  return $Value
}

function Format-Arguments([string[]]$Parts) {
  return ($Parts | ForEach-Object { Quote-Arg $_ }) -join " "
}

function Build-Arguments([switch]$WithToken) {
  $parts = @("--url", $Url, "--state-dir", $StateDir)
  if ($Labels) { $parts += @("--labels", $Labels) }
  if ($MaxJobs -gt 1) { $parts += @("--max-jobs", "$MaxJobs") }
  if (-not $MonitorOnly -and $RunnerDir) { $parts += @("--runner-dir", $RunnerDir) }
  if ($WithToken) { $parts += @("--register-token", $Token) }
  return $parts
}

function Start-AgentProcess([string[]]$Parts) {
  $line = '"' + $bin + '" ' + (Format-Arguments $Parts) + ' >> "' + $log + '" 2>&1'
  return Start-Process -FilePath $env:ComSpec -ArgumentList @("/c", $line) -PassThru -WindowStyle Hidden
}

function Stop-AgentProcess($Process) {
  if ($Process -and -not $Process.HasExited) {
    & taskkill /T /F /PID $Process.Id 2>$null | Out-Null
  }
}

function Wait-Connected([long]$Offset, $Process) {
  for ($i = 0; $i -lt 50; $i++) {
    if ((Read-NewLog $Offset) -match "agent connected") { return $true }
    if ($Process -and $Process.HasExited) { return $false }
    Start-Sleep -Milliseconds 500
  }
  return $false
}

try {
  $agentUrl = "$Url/labic-agent/$target/labic-agent"
  Write-Host "Downloading labic-agent for $target"
  $downloaded = Join-Path $tmp "labic-agent.exe"
  try {
    Invoke-WebRequest -Uri $agentUrl -OutFile $downloaded -UseBasicParsing
  } catch {
    Fail "could not download the agent binary from $Url (is LABIC_AGENT_DIST_DIR configured on the platform?)"
  }
  try {
    $expected = (Invoke-WebRequest -Uri "$Url/labic-agent/$target/sha256" -UseBasicParsing).Content.ToString().Trim().Split(" ")[0]
  } catch {
    Fail "could not download the agent checksum"
  }
  $actual = (Get-FileHash -Path $downloaded -Algorithm SHA256).Hash.ToLower()
  if ($expected.ToLower() -ne $actual) { Fail "agent binary checksum mismatch" }
  Copy-Item -Force -Path $downloaded -Destination $bin

  if (-not $MonitorOnly) {
    if ($RunnerDir) {
      if (-not (Test-Path (Join-Path $RunnerDir "config.cmd")) -or -not (Test-Path (Join-Path $RunnerDir "run.cmd"))) {
        Fail "no actions runner scripts in $RunnerDir (expected config.cmd and run.cmd); omit -RunnerDir to download one"
      }
    } else {
      $RunnerDir = Join-Path $Prefix "actions-runner"
      $present = $true
      if ($MaxJobs -gt 1) {
        for ($i = 1; $i -le $MaxJobs; $i++) {
          if (-not (Test-Path (Join-Path (Join-Path $RunnerDir "$i") "config.cmd"))) { $present = $false }
        }
      } else {
        $present = Test-Path (Join-Path $RunnerDir "config.cmd")
      }
      if (-not $present) {
        $pinned = @{
          "win-x64"   = "49e22434985b55afba13e17301bdb2a67eee043f5528f65f261a6e7dda2bfded"
          "win-arm64" = "aeed389648fd0f9417a3fcd98cb12fca25f4cafb715f7928e4136c17ebf21519"
        }
        $expectedRunner = $RunnerSha256
        if (-not $expectedRunner -and $RunnerVersion -eq "2.339.0") { $expectedRunner = $pinned[$runnerAsset] }
        if (-not $expectedRunner) { Fail "-RunnerSha256 is required when installing actions runner $RunnerVersion" }
        $zipName = "actions-runner-$runnerAsset-$RunnerVersion.zip"
        $zipPath = Join-Path $tmp $zipName
        Write-Host "Downloading actions runner $RunnerVersion for $runnerAsset"
        try {
          Invoke-WebRequest -Uri "https://github.com/actions/runner/releases/download/v$RunnerVersion/$zipName" -OutFile $zipPath -UseBasicParsing
        } catch {
          Fail "could not download the actions runner; use -MonitorOnly or -RunnerDir DIR for an offline runner"
        }
        $actualRunner = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLower()
        if ($expectedRunner.ToLower() -ne $actualRunner) { Fail "actions runner checksum mismatch" }
        $unpacked = Join-Path $tmp "runner"
        Expand-Archive -Path $zipPath -DestinationPath $unpacked -Force
        if ($MaxJobs -gt 1) {
          for ($i = 1; $i -le $MaxJobs; $i++) {
            $slot = Join-Path $RunnerDir "$i"
            New-Item -ItemType Directory -Force -Path $slot | Out-Null
            Copy-Item -Recurse -Force (Join-Path $unpacked "*") $slot
          }
        } else {
          New-Item -ItemType Directory -Force -Path $RunnerDir | Out-Null
          Copy-Item -Recurse -Force (Join-Path $unpacked "*") $RunnerDir
        }
      }
    }
  }

  if ($tokenProvided) {
    $offset = Log-Length
    Write-Host "Enrolling host with the control plane"
    $process = Start-AgentProcess (Build-Arguments -WithToken)
    if (-not (Wait-Connected $offset $process)) {
      Stop-AgentProcess $process
      $recent = Read-NewLog $offset
      if ($recent -match "already used|expired|is not valid") {
        Fail "the enrollment token is not valid, was already used, or has expired. Generate a new token in the dashboard and run the installer again."
      }
      Fail "the agent did not connect. Log: $log"
    }
    if ($NoService) {
      Write-Host "Agent connected and running in the background (pid $($process.Id))."
      Write-Host "Log: $log"
      Write-Host "Stop: taskkill /T /F /PID $($process.Id)"
      Write-Host "Dashboard: $Url/dashboard"
      exit 0
    }
    Stop-AgentProcess $process
    Start-Sleep -Milliseconds 300
  }

  $offset = Log-Length
  if ($NoService) {
    $process = Start-AgentProcess (Build-Arguments)
    if (-not (Wait-Connected $offset $process)) {
      Stop-AgentProcess $process
      Fail "the agent did not connect. Log: $log"
    }
    Write-Host "Agent connected and running in the background (pid $($process.Id))."
    Write-Host "Log: $log"
    Write-Host "Stop: taskkill /T /F /PID $($process.Id)"
    Write-Host "Dashboard: $Url/dashboard"
    exit 0
  }

  $argsText = Format-Arguments (Build-Arguments)
  $taskCommand = '"' + $bin + '" ' + $argsText + ' >> "' + $log + '" 2>&1'
  & schtasks /Create /TN "LabicAgent" /TR "`"$taskCommand`"" /SC ONLOGON /RL LIMITED /F | Out-Null
  if ($LASTEXITCODE -ne 0) { Fail "could not register the LabicAgent scheduled task" }
  & schtasks /Run /TN "LabicAgent" | Out-Null
  if (Wait-Connected $offset $null) {
    Write-Host "Agent connected."
    Write-Host "Log: $log"
    Write-Host "Dashboard: $Url/dashboard"
    Write-Host 'Service: scheduled task LabicAgent'
    Write-Host 'Stop: schtasks /End /TN LabicAgent'
    Write-Host 'Remove: schtasks /Delete /TN LabicAgent /F'
  } else {
    Fail "the scheduled task started but the agent has not connected; check $log"
  }
} finally {
  Remove-Item -Recurse -Force -Path $tmp -ErrorAction SilentlyContinue
}
