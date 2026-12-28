# Windows PowerShell 5.1+ and PowerShell 7. Release builds pin the tag and SHA-256.
[CmdletBinding()]
param([string]$SourceDir, [switch]$VerifyOnly, [switch]$Silent, [switch]$Interactive)
$ErrorActionPreference = 'Stop'
$arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
if ($arch -notin 'AMD64','ARM64') { throw 'TailShare requires x64 or Windows ARM64 with x64 emulation.' }
$tag = '@TAG@'
$expected = '@WINDOWS@'
$name = 'TailShare-Setup-x64.exe'
if ($expected -notmatch '^[a-f0-9]{64}$') { throw 'Use the generated install.ps1 from a TailShare release.' }
# A matching version string alone cannot detect an incomplete installation.
$payload = @{
@PAYLOAD@
}
function Get-TailShareInstallPath {
    $key = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{CAF61709-BE8E-4F60-878F-FA96CB27D251}_is1'
    $path = Get-ItemPropertyValue -LiteralPath $key -Name InstallLocation -ErrorAction SilentlyContinue
    if (!$path) { $path = Join-Path $env:LOCALAPPDATA 'Programs\TailShare' }
    if ($path -notmatch '^[A-Za-z]:\\' -or (Test-Path -LiteralPath (Join-Path $path 'TailShare.portable'))) { return }
    $marker = Join-Path $path 'TailShare.install.ini'
    if ((Test-Path -LiteralPath $marker -PathType Leaf) -and
        (Get-Content -LiteralPath $marker) -contains 'ID=CAF61709-BE8E-4F60-878F-FA96CB27D251') { return $path }
}
function Test-TailSharePayload($path) {
    if (!$path -or $payload.Count -ne 4) { return $false }
    foreach ($entry in $payload.GetEnumerator()) {
        $item = Join-Path $path $entry.Key
        if (!(Test-Path -LiteralPath $item -PathType Leaf)) { return $false }
        if ((Get-FileHash -LiteralPath $item -Algorithm SHA256).Hash -ne $entry.Value) { return $false }
    }
    return $true
}
function Test-TailShareRunning($path) {
    if (!$path) { return $false }
    $targets = @((Join-Path $path 'tailshare.exe'), (Join-Path $path 'tailshare-ui.exe'))
    foreach ($process in (Get-Process -Name tailshare,tailshare-ui -ErrorAction SilentlyContinue)) {
        if ($process.Path -in $targets) { return $true }
    }
    return $false
}
$installed = $null
if (!$VerifyOnly -and !$Interactive) {
    $installed = Get-TailShareInstallPath
    if (Test-TailSharePayload $installed) {
        Write-Host "TailShare $tag is already installed. SHA-256 OK."
        return
    }
}
$tmp = Join-Path ([IO.Path]::GetTempPath()) ('TailShare-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    $file = Join-Path $tmp $name
    if ($SourceDir) {
        Copy-Item -LiteralPath (Join-Path $SourceDir $name) -Destination $file
    } else {
        Invoke-WebRequest -UseBasicParsing -Uri "https://github.com/bropines/tailshare/releases/download/$tag/$name" -OutFile $file
    }
    if ((Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash -ne $expected) { throw 'TailShare installer SHA-256 mismatch.' }
    Write-Host "TailShare $tag SHA-256 OK"
    if ($VerifyOnly) { return }
    if (!$Interactive -and (Test-TailShareRunning $installed)) {
        if ($Silent) { throw 'TailShare is running. Exit it from the tray before a silent upgrade.' }
        Write-Host 'Waiting for TailShare to exit. Finish transfers and choose Exit in the tray. Setup will continue automatically. Ctrl+C cancels.'
        while (Test-TailShareRunning $installed) { Start-Sleep -Seconds 1 }
    }
    $log = Join-Path $tmp 'setup.log'
    $options = @('/NORESTART', ('/LOG="' + $log + '"'))
    if (!$Interactive -or $Silent) { $options += '/VERYSILENT','/SUPPRESSMSGBOXES' }
    $result = Start-Process -FilePath $file -ArgumentList $options -Wait -PassThru
    if ($result.ExitCode -eq 7) {
        if (Select-String -LiteralPath $log -SimpleMatch 'TailShare-Busy' -Quiet -ErrorAction SilentlyContinue) {
            throw 'Windows could not replace the TailShare executables. Check that the app has exited and the installation folder is writable.'
        }
        if (Select-String -LiteralPath $log -SimpleMatch 'TailShare-Occupied' -Quiet -ErrorAction SilentlyContinue) {
            throw 'The target contains a portable copy or another application. Run Setup interactively and select an empty folder.'
        }
        throw 'Setup could not prepare the installation (7). Run Setup interactively for details.'
    }
    if ($result.ExitCode -ne 0) { throw "Setup cancelled or failed ($($result.ExitCode))." }
    Write-Host "TailShare $tag installed. Open TailShare from the Start menu."
} finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force
}
