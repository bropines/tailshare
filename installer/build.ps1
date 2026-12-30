# Stage a freshly built Windows zip and compile a per-user Inno Setup installer.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('^[0-9]+\.[0-9]+\.[0-9]+(-dev\.[0-9]+)?$')][string]$Version,
    [string]$ISCC = 'ISCC.exe',
    [string]$Dist = (Join-Path $PSScriptRoot '..\dist'),
    [switch]$SmokeTest
)
$ErrorActionPreference = 'Stop'
$Dist = (Resolve-Path -LiteralPath $Dist).Path
$archive = Join-Path $Dist 'TailShare-windows-amd64.zip'
$hash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash
$lines = @(Get-Content -LiteralPath (Join-Path $Dist 'SHA256SUMS.windows'))
if ($lines.Count -ne 1 -or $lines[0] -ne "$hash  TailShare-windows-amd64.zip") { throw 'Unexpected Windows archive' }
$tmp = Join-Path ([IO.Path]::GetTempPath()) ('TailShare-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Expand-Archive -LiteralPath $archive -DestinationPath $tmp
    Copy-Item -LiteralPath (Join-Path $Dist 'TailShare-Legal.zip') -Destination $tmp
    $opts = @('/Qp', "/DStage=$tmp", "/DVersion=$Version", "/DNumericVersion=$(($Version -split '-')[0])", "/O$Dist")
    if ($SmokeTest) { $opts += '/DSmokeTest','/FTailShare-Test-Setup' }
    & $ISCC @opts (Join-Path $PSScriptRoot 'TailShare.iss')
    if ($LASTEXITCODE -ne 0) { throw 'ISCC failed' }
} finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force
}
