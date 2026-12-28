param([string]$Dist = (Join-Path $PSScriptRoot '..\dist'))
$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) ('TailShare test ' + [guid]::NewGuid().ToString('N'))
$app = Join-Path $root 'client'
$setup = Join-Path $Dist 'TailShare-Test-Setup.exe'
function Invoke-SetupCheck([string]$File, [bool]$ExpectSuccess) {
    $options = @('/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART')
    if ($File -eq $setup) { $options += ('/DIR="' + $app + '"') }
    $process = Start-Process -FilePath $File -ArgumentList $options -Wait -PassThru
    if (($process.ExitCode -eq 0) -ne $ExpectSuccess) { throw "Unexpected setup result $($process.ExitCode)" }
}
New-Item $app -ItemType Directory -Force | Out-Null
try {
    $exe = Join-Path $app 'tailshare.exe'
    Set-Content $exe 'unmanaged'
    Set-Content "$app\unins000.dat" 'unrelated uninstaller'
    Invoke-SetupCheck $setup $false
    Remove-Item -LiteralPath "$app\unins000.dat"
    if ((Get-Content $exe) -ne 'unmanaged') { throw 'Overwrote portable app' }
    Remove-Item -LiteralPath $exe
    Set-Content "$app\TailShare.portable" 'Data'
    Invoke-SetupCheck $setup $false
    Remove-Item -LiteralPath "$app\TailShare.portable"
    Invoke-SetupCheck $setup $true
    if ((Get-FileHash "$app\TailShare-Legal.zip").Hash -ne (Get-FileHash "$Dist\TailShare-Legal.zip").Hash) { throw 'License mismatch' }
    & $exe --version
    if ($LASTEXITCODE -ne 0 -or !(Test-Path "$app\tailshare-ui.exe")) { throw 'Missing pair' }
    Set-Content "$app\keep.txt" 'user data'
    $lock = [IO.File]::OpenRead($exe)
    try { Invoke-SetupCheck $setup $false } finally { $lock.Dispose() }
    Invoke-SetupCheck $setup $true
    Invoke-SetupCheck "$app\unins000.exe" $true
    if ((Test-Path $exe) -or (Test-Path "$app\tailshare-ui.exe") -or (Get-Content "$app\keep.txt") -ne 'user data') { throw 'Bad uninstall' }
    'PASS: occupied directory, install, lock, upgrade, uninstall, data retention'
} finally { Remove-Item -LiteralPath $root -Recurse -Force }
