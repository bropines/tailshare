# Exercise the generated script against isolated files. Never launch Setup.
param([Parameter(Mandatory)][string]$Dist)
$ErrorActionPreference = 'Stop'
$Dist = (Resolve-Path -LiteralPath $Dist).Path
$sandbox = Join-Path ([IO.Path]::GetTempPath()) ('TailShare bootstrap ' + [guid]::NewGuid())
$script = [scriptblock]::Create((Get-Content -Raw -LiteralPath "$Dist\install.ps1"))
$script:starts = 0
$script:running = $true
function Get-ItemPropertyValue { param($LiteralPath,$Name,$ErrorAction) $sandbox }
function Get-Process {
    param($Name,$ErrorAction)
    if ($script:running) { [pscustomobject]@{Path="$sandbox\tailshare-ui.exe"} }
}
function Start-Sleep { param($Seconds) $script:running = $false }
function Start-Process {
    param($FilePath,$ArgumentList,[switch]$Wait,[switch]$PassThru)
    if ($script:running) { throw 'Tried to replace running client' }
    $script:starts++
    [pscustomobject]@{ExitCode=0}
}
try {
    Expand-Archive -LiteralPath "$Dist\TailShare-Portable-x64.zip" -DestinationPath $sandbox
    Copy-Item "$PSScriptRoot\TailShare.install.ini","$PSScriptRoot\TailShare.ico" $sandbox
    function Expect-Blocked {
        try { & $script -SourceDir $Dist -Silent }
        catch { if ($_.Exception.Message -like 'TailShare is running*') { return }; throw }
        throw 'Expected a running-client error'
    }
    # The portable marker must prevent treating this directory as installed.
    $script:running = $false
    & $script -SourceDir $Dist
    if ($script:starts -ne 1) { throw 'Portable treated as installed' }
    Remove-Item "$sandbox\TailShare.portable"
    $script:running = $true
    & $script -SourceDir "$sandbox\absent"
    if (!$script:running -or $script:starts -ne 1) { throw 'Matching app interrupted' }
    & $script -SourceDir $Dist -VerifyOnly
    Set-Content "$sandbox\tailshare-ui.exe" 'broken'
    Expect-Blocked
    & $script -SourceDir $Dist
    if ($script:running -or $script:starts -ne 2) { throw 'Upgrade did not wait and resume' }
    'PASS: portable exclusion, already installed, verification, changed payload, silent failure, wait and resume'
} finally {
    if (Test-Path $sandbox) { Remove-Item -Recurse -Force -LiteralPath $sandbox }
}
