# Optional developer registration, for the current user only.
[CmdletBinding()]
param([Parameter(Mandatory)][ValidateSet('install','status','remove')][string]$Action)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$name = 'Bropines.TailShare.ShareTarget'
$base = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) 'Programs\TailShare'
$dest = Join-Path $base 'ShareTarget'
$layout = Join-Path $PSScriptRoot 'layout'
$files = @('AppxManifest.xml','ShareTarget.exe','Assets\Icon.png','Assets\StoreLogo.png','Assets\Tile.png')
function Assert-PlainPath([string]$path) {
    $item = Get-Item -LiteralPath $path -Force
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Refusing redirected path.' }
}
function Assert-OurLayout {
    Assert-PlainPath $dest
    Assert-PlainPath (Join-Path $dest 'Assets')
    foreach ($rel in $files) {
        $path = Join-Path $dest $rel
        Assert-PlainPath $path
        if ((Get-FileHash -LiteralPath $path).Hash -ne (Get-FileHash -LiteralPath (Join-Path $layout $rel)).Hash) {
            throw 'The target was modified or belongs to another build. Locate its original registration kit.'
        }
    }
    if (@(Get-ChildItem -LiteralPath $dest -Force).Count -ne 3 -or
        @(Get-ChildItem -LiteralPath (Join-Path $dest 'Assets') -Force).Count -ne 3) {
        throw 'Extra files found. Leaving the installation untouched.'
    }
}
function Remove-OurLayout {
    Assert-OurLayout
    foreach ($rel in $files) { [IO.File]::Delete((Join-Path $dest $rel)) }
    [IO.Directory]::Delete((Join-Path $dest 'Assets'))
    [IO.Directory]::Delete($dest)
}
$existing = @(Get-AppxPackage -Name $name)
if ($Action -eq 'status') {
    [pscustomobject]@{
        Registered = ($existing.Count -gt 0)
        LocalDeveloperRegistration = ($existing.Count -eq 1 -and $existing[0].IsDevelopmentMode -and $existing[0].InstallLocation -eq $dest)
    } | ConvertTo-Json -Compress
    return
}
$root = [IO.Path]::GetPathRoot($base)
if ($root.Length -ne 3 -or [IO.DriveInfo]::new($root).DriveType -ne 'Fixed') { throw 'Expected a local fixed drive.' }
$current = $root
Assert-PlainPath $current
foreach ($part in $base.Substring(3).Split('\')) {
    $current = Join-Path $current $part
    Assert-PlainPath $current
}
if ($existing.Count -gt 0) {
    if ($existing.Count -ne 1 -or !$existing[0].IsDevelopmentMode -or $existing[0].InstallLocation -ne $dest) {
        throw 'A different package already owns this identity.'
    }
    Assert-OurLayout
    if ($Action -eq 'install') { Write-Output 'Already registered'; return }
    Remove-AppxPackage -Package $existing[0].PackageFullName
    if (@(Get-AppxPackage -Name $name).Count -ne 0) { throw 'Package is still registered.' }
    if ([IO.Directory]::Exists($dest)) { Remove-OurLayout }
    Write-Output 'Registration removed'
    return
}
if ($Action -eq 'remove') { Write-Output 'Not registered'; return }
if ((Get-ItemPropertyValue -Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock' -Name 'AllowDevelopmentWithoutDevLicense') -ne 1) {
    throw 'Windows Developer Mode must already be enabled.'
}
$client = Join-Path $base 'tailshare.exe'
Assert-PlainPath $client
$help = & $client --help
if (-not ($help -match 'share-text') -or -not ($help -match 'share-files')) {
    throw 'Update the installed TailShare desktop client first.'
}
[xml]$manifest = Get-Content -Raw -LiteralPath (Join-Path $layout 'AppxManifest.xml')
if ($manifest.Package.Identity.Name -ne $name -or $manifest.Package.Identity.Publisher -ne 'CN=TailShare' -or
    $manifest.Package.Applications.Application.Executable -ne 'ShareTarget.exe') { throw 'Unexpected development manifest.' }
# Move into place only after all copies have succeeded. Never merge with
# an existing folder or replace a registered or external installation.
$tmp = Join-Path $base ('ShareTarget-' + [guid]::NewGuid().ToString())
[IO.Directory]::CreateDirectory((Join-Path $tmp 'Assets')) | Out-Null
try {
    foreach ($rel in $files) { [IO.File]::Copy((Join-Path $layout $rel), (Join-Path $tmp $rel), $false) }
    [IO.Directory]::Move($tmp,$dest)
} finally {
    if ([IO.Directory]::Exists($tmp)) { [IO.Directory]::Delete($tmp, $true) }
}
try {
    Add-AppxPackage -Register (Join-Path $dest 'AppxManifest.xml')
} catch {
    if (@(Get-AppxPackage -Name $name).Count -eq 0) { Remove-OurLayout }
    throw
}
Write-Output 'Registered TailShare Share Target'
