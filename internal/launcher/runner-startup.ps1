# The startup script of an on-demand Windows machine, run as SYSTEM. It runs one GitHub Actions runner for one job, as the user "runner". The launcher fills in the settings.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = 'Tls12'
$sudo = '@SUDO@' -eq 'true'
$interactive = '@INTERACTIVE@' -eq 'true'
$dir = 'C:\actions-runner'
$state = 'C:\labic'

# The image of an interactive class has the user and logs it on, so its password must stay.
if (-not $interactive) {
  $bytes = New-Object byte[] 30
  [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  $password = 'Labic-' + [Convert]::ToBase64String($bytes) + '-9a'
  $secure = ConvertTo-SecureString -AsPlainText $password -Force
  if (Get-LocalUser -Name runner -ErrorAction SilentlyContinue) {
    Set-LocalUser -Name runner -Password $secure
  } else {
    New-LocalUser -Name runner -Password $secure -AccountNeverExpires -PasswordNeverExpires | Out-Null
  }
  # Groups have other names in other languages. A scheduled task may run as a member of Performance Log Users (559) without more rights.
  Add-LocalGroupMember -SID S-1-5-32-545 -Member runner -ErrorAction SilentlyContinue
  if ($sudo) {
    Add-LocalGroupMember -SID S-1-5-32-544 -Member runner -ErrorAction SilentlyContinue
  } else {
    Remove-LocalGroupMember -SID S-1-5-32-544 -Member runner -ErrorAction SilentlyContinue
    Add-LocalGroupMember -SID S-1-5-32-559 -Member runner -ErrorAction SilentlyContinue
  }
}
$sid = (Get-LocalUser -Name runner).SID.Value

# Firewall rules of the network do not apply to the metadata server, which has this script, so the machine keeps the user away from it. Port 53 stays open, because the same address resolves names. A job with administrator rights can take this rule away.
Set-NetFirewallProfile -Profile Domain, Private, Public -Enabled True
New-NetFirewallRule -DisplayName 'Labic metadata server' -Direction Outbound -Action Block -Protocol TCP -RemoteAddress 169.254.169.254 -RemotePort '1-52', '54-65535' -LocalUser "D:(A;;CC;;;$sid)" | Out-Null

# An image without the runner gets the one that GitHub offers now.
if (-not (Test-Path "$dir\run.cmd")) {
  $archive = Join-Path $env:TEMP 'actions-runner.zip'
  Invoke-WebRequest -UseBasicParsing -Uri '@PACKAGE_URL@' -OutFile $archive
  if ((Get-FileHash -Algorithm SHA256 -Path $archive).Hash -ne '@PACKAGE_SHA256@') { throw 'the runner package has another SHA-256' }
  Add-Type -AssemblyName System.IO.Compression.FileSystem
  [IO.Compression.ZipFile]::ExtractToDirectory($archive, $dir)
  Remove-Item $archive
}
icacls.exe $dir /grant "*${sid}:(OI)(CI)F" /Q | Out-Null

# Only SYSTEM and the user can read the configuration. The runner takes it from the environment and removes it there before it starts a job.
New-Item -ItemType Directory -Force -Path $state | Out-Null
icacls.exe $state /inheritance:r /grant '*S-1-5-18:(OI)(CI)F' "*${sid}:(OI)(CI)M" /Q | Out-Null
Set-Content -Path "$state\jitconfig" -Value '@JIT_CONFIG@' -NoNewline -Encoding ASCII
Set-Content -Path "$state\start.ps1" -Encoding ASCII -Value @'
$env:ACTIONS_RUNNER_INPUT_JITCONFIG = Get-Content -Raw -Path C:\labic\jitconfig
Remove-Item C:\labic\jitconfig
Set-Location C:\actions-runner
if (Test-Path C:\labic\display.ps1) { try { & C:\labic\display.ps1 } catch { } }
& .\run.cmd
'@
if ($interactive) {
  # A desktop as large as on GitHub's own Windows machines. The mode belongs to the session, so the user sets it before the runner starts. An image without the driver of the virtual display keeps its mode.
  Set-Content -Path "$state\display.ps1" -Encoding ASCII -Value @'
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class LabicDisplay {
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
  struct DevMode {
    [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 32)] public string DeviceName;
    public short SpecVersion, DriverVersion, Size, DriverExtra;
    public int Fields, PositionX, PositionY, DisplayOrientation, DisplayFixedOutput;
    public short Color, Duplex, YResolution, TTOption, Collate;
    [MarshalAs(UnmanagedType.ByValTStr, SizeConst = 32)] public string FormName;
    public short LogPixels;
    public int BitsPerPel, PelsWidth, PelsHeight, DisplayFlags, DisplayFrequency, ICMMethod, ICMIntent, MediaType, DitherType, Reserved1, Reserved2, PanningWidth, PanningHeight;
  }
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern bool EnumDisplaySettings(string device, int mode, ref DevMode dm);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int ChangeDisplaySettings(ref DevMode dm, int flags);
  public static int Set(int width, int height) {
    DevMode dm = new DevMode();
    dm.Size = (short)Marshal.SizeOf(dm);
    if (!EnumDisplaySettings(null, -1, ref dm)) return -1;
    dm.PelsWidth = width;
    dm.PelsHeight = height;
    dm.Fields = 0x80000 | 0x100000;
    return ChangeDisplaySettings(ref dm, 0);
  }
}
"@
[LabicDisplay]::Set(1024, 768) | Out-Null
'@
}

$task = @{
  TaskName = 'labic-runner'
  Action   = New-ScheduledTaskAction -Execute "$PSHOME\powershell.exe" -Argument "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File $state\start.ps1"
  Settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero)
}
$level = if ($sudo) { 'Highest' } else { 'Limited' }
if ($interactive) {
  $deadline = (Get-Date).AddMinutes(5)
  while ((Get-CimInstance Win32_ComputerSystem).UserName -notlike '*\runner') {
    if ((Get-Date) -gt $deadline) { throw 'the image did not log the user runner on' }
    Start-Sleep -Seconds 2
  }
  Register-ScheduledTask @task -Principal (New-ScheduledTaskPrincipal -UserId runner -LogonType Interactive -RunLevel $level) | Out-Null
} else {
  Register-ScheduledTask @task -User "$env:COMPUTERNAME\runner" -Password $password -RunLevel $level | Out-Null
}
Start-ScheduledTask -TaskName labic-runner
# The machine must not shut itself down: Compute Engine forgets the time limit of a stopped instance, and its disk would stay. The control plane deletes the machine.
