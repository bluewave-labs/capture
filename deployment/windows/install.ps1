#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Installs the latest Capture release from GitHub and registers it as a Windows service.

.PARAMETER InstallDir
    Directory where the Capture binary will be installed. Defaults to: C:\Program Files\Capture

.PARAMETER ServiceName
    Name of the Windows service to create. Defaults to: capture

.PARAMETER APISecret
    Authentication secret for the Capture API. Prompted if not provided; press Enter at the prompt to generate one.

.PARAMETER Port
    Port the Capture server listens on. Defaults to: 59232

.PARAMETER Listen
    IP address the Capture server binds to, without a port or IPv6 brackets. Defaults to: 0.0.0.0

.EXAMPLE
    .\install.ps1

.EXAMPLE
    .\install.ps1 -APISecret "my-secret" -Port 8080 -Listen "127.0.0.1"

.EXAMPLE
    .\install.ps1 -InstallDir "C:\capture" -ServiceName "capture-agent" -APISecret "my-secret"
#>
[CmdletBinding()]
param(
    [string] $InstallDir  = 'C:\Program Files\Capture',
    [string] $ServiceName = 'capture',
    [string] $APISecret   = '',
    [int]    $Port        = 59232,
    [string] $Listen      = '0.0.0.0'
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

# Detect architecture
$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { Write-Error "Unsupported architecture: $env:PROCESSOR_ARCHITECTURE"; exit 1 }
}
Write-Host "Architecture: $arch"

# Fetch latest release from GitHub
$release    = Invoke-RestMethod -Uri 'https://api.github.com/repos/bluewave-labs/capture/releases/latest' `
                                -Headers @{ 'User-Agent' = 'capture-install-script' }
$version    = $release.tag_name
$versionNum = $version.TrimStart('v')
Write-Host "Latest version: $version"

# Find the download asset
$assetName = "capture_${versionNum}_windows_${arch}.zip"
$asset     = $release.assets | Where-Object { $_.name -eq $assetName } | Select-Object -First 1
if (-not $asset) {
    Write-Error "Asset '$assetName' not found in the latest release."
    exit 1
}
Write-Host "Downloading: $($asset.browser_download_url)"

# Download and extract
$tmpDir  = Join-Path $env:TEMP "capture_install_$([System.IO.Path]::GetRandomFileName())"
New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null
$zipPath = Join-Path $tmpDir $assetName
Invoke-WebRequest -Uri $asset.browser_download_url -OutFile $zipPath -UseBasicParsing

$extractDir = Join-Path $tmpDir 'extracted'
Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force

$binaryPath = Get-ChildItem -Path $extractDir -Filter 'capture.exe' -Recurse |
              Select-Object -First 1 -ExpandProperty FullName
if (-not $binaryPath) {
    Write-Error "capture.exe not found in the extracted archive."
    exit 1
}

# Install binary
if (-not (Test-Path $InstallDir)) {
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
}
$targetBinary = Join-Path $InstallDir 'capture.exe'

$existingService = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($existingService) {
    Write-Host "Stopping existing service '$ServiceName'..."
    Stop-Service -Name $ServiceName -Force
    $existingService.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30))
}

Copy-Item -Path $binaryPath -Destination $targetBinary -Force
Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
Write-Host "Installed: $targetBinary"

# Collect API secret. On a reinstall or upgrade, keep the secret Checkmate already uses:
# first from the protected secret file, then from the service environment an older installer wrote.
$serviceKey      = "HKLM:\SYSTEM\CurrentControlSet\Services\$ServiceName"
$secretDir       = Join-Path $env:ProgramData 'Capture'
$secretFile      = Join-Path $secretDir "$ServiceName.secret"
$secretGenerated = $false

if ([string]::IsNullOrWhiteSpace($APISecret) -and (Test-Path $secretFile)) {
    # Notepad and Set-Content end the file in a line break, which is not part of the secret.
    $APISecret = [System.IO.File]::ReadAllText($secretFile).TrimEnd([char[]]"`r`n")
    if (-not [string]::IsNullOrWhiteSpace($APISecret)) { Write-Host "Keeping the existing API secret from $secretFile" }
}
if ([string]::IsNullOrWhiteSpace($APISecret) -and (Test-Path $serviceKey)) {
    $serviceProps = Get-ItemProperty -Path $serviceKey
    $oldSecret    = $null
    if ($serviceProps.PSObject.Properties['Environment']) {
        $oldSecret = @($serviceProps.Environment) | Where-Object { $_ -like 'API_SECRET=*' } | Select-Object -First 1
    }
    if ($oldSecret) {
        $APISecret = $oldSecret.Substring('API_SECRET='.Length)
        Write-Host 'Keeping the existing API secret from the service configuration'
    }
}
if ([string]::IsNullOrWhiteSpace($APISecret)) {
    $secureSecret = Read-Host 'Enter API_SECRET, or press Enter to generate a random one' -AsSecureString
    $bstr         = [System.Runtime.InteropServices.Marshal]::SecureStringToBSTR($secureSecret)
    $APISecret    = [System.Runtime.InteropServices.Marshal]::PtrToStringAuto($bstr)
    [System.Runtime.InteropServices.Marshal]::ZeroFreeBSTR($bstr)
}
if ([string]::IsNullOrWhiteSpace($APISecret)) {
    $bytes = New-Object byte[] 32
    $rng   = [System.Security.Cryptography.RandomNumberGenerator]::Create()
    $rng.GetBytes($bytes)
    $rng.Dispose()
    $APISecret       = -join ($bytes | ForEach-Object { $_.ToString('x2') })
    $secretGenerated = $true
    Write-Host 'Generated a random API secret.'
}
if ($APISecret -match "[\r\n]") {
    Write-Error 'API_SECRET must not contain a line break.'
    exit 1
}
if ($APISecret.Length -lt 16) {
    Write-Warning 'API_SECRET is shorter than 16 characters and may be easy to guess.'
}

# Store the secret in a file only SYSTEM and Administrators can read; Capture reads it through API_SECRET_FILE.
# The service registry key, where environment variables live, is readable by every local user.
# Well-known SIDs keep the grants independent of the Windows display language.
New-Item -ItemType Directory -Path $secretDir -Force | Out-Null
& icacls.exe $secretDir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
if ($LASTEXITCODE -ne 0) {
    Write-Error "Could not restrict access to $secretDir (icacls exit code $LASTEXITCODE)."
    exit 1
}
[System.IO.File]::WriteAllText($secretFile, $APISecret)
& icacls.exe $secretFile /inheritance:r /grant:r '*S-1-5-18:F' '*S-1-5-32-544:F' | Out-Null
if ($LASTEXITCODE -ne 0) {
    Write-Error "Could not restrict access to $secretFile (icacls exit code $LASTEXITCODE)."
    exit 1
}
Write-Host "API secret stored in $secretFile (readable by SYSTEM and Administrators only)"

# Create or update the Windows service
if ($existingService) {
    & sc.exe config $ServiceName binPath= "`"$targetBinary`"" | Out-Null
    Write-Host "Updated service '$ServiceName'."
} else {
    New-Service `
        -Name           $ServiceName `
        -BinaryPathName $targetBinary `
        -DisplayName    'Capture Monitoring Agent' `
        -Description    'Capture hardware monitoring agent (https://github.com/bluewave-labs/capture)' `
        -StartupType    Automatic | Out-Null
    Write-Host "Created service '$ServiceName'."
}

# Write environment variables into the service registry key
Set-ItemProperty `
    -Path  $serviceKey `
    -Name  'Environment' `
    -Value @("API_SECRET_FILE=$secretFile", "PORT=$Port", "LISTEN=$Listen", "GIN_MODE=release") `
    -Type  MultiString

# Restart the service automatically if it crashes (after 5s, 10s, then every 30s).
# A configuration error stops the service with an error code instead, which is not retried.
# sc.exe is a native command, so its exit code is checked explicitly.
& sc.exe failure $ServiceName reset= 86400 actions= restart/5000/restart/10000/restart/30000 | Out-Null
if ($LASTEXITCODE -ne 0) {
    Write-Warning "Could not set automatic restart for service '$ServiceName' (sc.exe exit code $LASTEXITCODE)."
}

# Start or restart the service (Restart-Service starts it if stopped, restarts if running).
# Write-Host is used for the error because Write-Error throws under ErrorActionPreference Stop.
try {
    Restart-Service -Name $ServiceName -Force
} catch {
    Write-Host "Service '$ServiceName' failed to start: $($_.Exception.Message)" -ForegroundColor Red
    Write-Host "Check Event Viewer > Windows Logs > Application for errors from source 'capture'." -ForegroundColor Red
    exit 1
}
Write-Host "Service status: $((Get-Service -Name $ServiceName).Status)"

Write-Host ""
Write-Host "Capture $version installed successfully."
Write-Host "  Install directory : $InstallDir"
Write-Host "  Service name      : $ServiceName"
Write-Host "  Listen address    : $Listen"
Write-Host "  Port              : $Port"
Write-Host "  Secret file       : $secretFile"
Write-Host ""
# Print a generated secret only to a console, not into the logs of an unattended run.
if ($secretGenerated -and -not [Console]::IsOutputRedirected) {
    Write-Host '  API secret (enter this in Checkmate when you add the server):'
    Write-Host "    $APISecret"
    Write-Host ''
}
Write-Host "  Show the API secret later, as administrator: Get-Content '$secretFile'"
Write-Host ""
Write-Host "  Get-Service $ServiceName"
Write-Host "  Stop-Service $ServiceName"
Write-Host "  Start-Service $ServiceName"
Write-Host "  Restart-Service $ServiceName"
Write-Host ""
$healthHost = $Listen
if ([string]::IsNullOrEmpty($healthHost) -or $healthHost -eq '0.0.0.0') {
    $healthHost = '127.0.0.1'
} elseif ($healthHost -eq '::') {
    $healthHost = '[::1]'
} elseif ($healthHost.Contains(':')) {
    $healthHost = "[$healthHost]"
}
Write-Host "  Invoke-RestMethod http://${healthHost}:$Port/health"
