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
    $options = @('/NORESTART')
    if (!$Interactive -or $Silent) { $options += '/VERYSILENT','/SUPPRESSMSGBOXES' }
    $result = Start-Process -FilePath $file -ArgumentList $options -Wait -PassThru
    if ($result.ExitCode -eq 7) { throw 'Close TailShare from the tray and retry. If the destination contains other files, run Setup manually and choose an empty folder.' }
    if ($result.ExitCode -ne 0) { throw "Setup cancelled or failed ($($result.ExitCode))." }
    Write-Host "TailShare $tag installed. Open TailShare from the Start menu."
} finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force
}
