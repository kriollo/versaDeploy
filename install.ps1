# Installs versa from the GitHub releases on Windows, verified against the release's sha256.
#
#   irm https://raw.githubusercontent.com/kriollo/versaDeploy/main/install.ps1 | iex
#
# $env:VERSA_VERSION = "v1.15.0" picks a release (default: the latest).
# $env:VERSA_INSTALL_DIR = "C:\tools\versa" picks the folder (default:
# %LOCALAPPDATA%\Programs\versa, added to the user PATH).
#
# Works on Windows PowerShell 5.1 and PowerShell 7+, x64 and ARM64.

# A script block: with iex, these preferences would stay in the user's session
& {
$ErrorActionPreference = 'Stop'
# Invoke-WebRequest is much slower with the progress bar
$ProgressPreference = 'SilentlyContinue'

$Repo = 'kriollo/versaDeploy'
$Version = $env:VERSA_VERSION
$InstallDir = $env:VERSA_INSTALL_DIR

function Fail([string]$Message) {
    throw "versa install: $Message"
}

# Windows PowerShell 5.1 negotiates TLS 1.0 with github.com by default
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # .NET without Tls12: PowerShell 7 already negotiates modern TLS
}

# PROCESSOR_ARCHITEW6432 is set when a 32-bit shell runs on 64-bit Windows
$cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$arch = switch ($cpu) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { Fail "no build for $cpu; see https://github.com/$Repo/releases" }
}

if (-not $Version) {
    # the API needs a User-Agent; if it rate-limits, set $env:VERSA_VERSION
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ 'User-Agent' = 'versa-install' }
    $Version = $release.tag_name
}
if ($Version -notmatch '^v\d+\.\d+\.\d+') {
    Fail "invalid version: $Version"
}

$name = "versa_windows_${arch}.exe"
$url = "https://github.com/$Repo/releases/download/$Version/$name"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("versa-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null

try {
    $exe = Join-Path $tmp 'versa.exe'
    Write-Host "Downloading versa $Version (windows/$arch)..."
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $exe
    Invoke-WebRequest -UseBasicParsing -Uri "$url.sha256" -OutFile "$exe.sha256"

    $want = ((Get-Content "$exe.sha256" -Raw) -split '\s+')[0].ToLower()
    $got = (Get-FileHash -Algorithm SHA256 -Path $exe).Hash.ToLower()
    if (-not $want -or $want -ne $got) {
        Fail "checksum mismatch (want $want, got $got): not installed"
    }

    if (-not $InstallDir) {
        $InstallDir = Join-Path $env:LOCALAPPDATA 'Programs\versa'
    }
    New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
    $dest = Join-Path $InstallDir 'versa.exe'
    Copy-Item -Force -Path $exe -Destination $dest

    # Persist the folder in the user PATH (no admin needed) and use it right away
    try {
        # Through the registry: [Environment]::SetEnvironmentVariable would replace the PATH's
        # %VARIABLES% with their current values
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
        $userPath = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
        $expanded = [Environment]::ExpandEnvironmentVariables($userPath)
        if (($expanded -split ';') -notcontains $InstallDir) {
            $newPath = if ($userPath) { "$($userPath.TrimEnd(';'));$InstallDir" } else { $InstallDir }
            $key.SetValue('Path', $newPath, 'ExpandString')
            # setting any variable this way tells the running programs that PATH changed
            [Environment]::SetEnvironmentVariable('VERSA_INSTALL_TMP', $null, 'User')
            Write-Host "Added $InstallDir to your user PATH: open a new terminal to use it."
        }
    } catch {
        Write-Host "Add $InstallDir to your PATH to run versa from any folder."
    }
    $env:Path = "$env:Path;$InstallDir"

    $installed = try { & $dest version 2>$null | Select-Object -First 1 } catch { $null }
    if ($installed) {
        Write-Host "Installed $dest ($installed)"
    } else {
        Write-Host "Installed $dest"
    }
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
}
