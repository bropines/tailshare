# Run from a local checkout with Windows PowerShell 5.1. No SDK installation.
[CmdletBinding()]
param(
    [switch]$FetchSdk,
    [switch]$IncludeSmokeSource,
    [string]$Tools,
    [string]$References,
    [string]$OutDir = (Join-Path $PSScriptRoot '..\..\dist'),
    [string]$Publisher = 'CN=TailShare',
    [ValidatePattern('^\d+\.\d+\.\d+\.\d+$')]
    [string]$Version = '1.0.0.0'
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if (-not [Environment]::Is64BitProcess) { throw 'Use 64-bit Windows PowerShell.' }
$work = Join-Path ([IO.Path]::GetTempPath()) ('TailShare-' + [guid]::NewGuid().ToString())
$stage = Join-Path $work 'package'
$assets = Join-Path $stage 'Assets'
$compiler = Join-Path $env:SystemRoot 'Microsoft.NET\Framework64\v4.0.30319\csc.exe'
$release = '10.0.26100.7175'

function Expand-VerifiedSdk([string]$part, [string]$sha) {
    $id = 'microsoft.windows.sdk.' + $part
    $url = "https://api.nuget.org/v3-flatcontainer/$id/$release/$id.$release.nupkg"
    $archive = Join-Path $work "$part.zip"
    $client = New-Object Net.WebClient
    try { $client.DownloadFile($url, $archive) } finally { $client.Dispose() }
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne $sha) { throw "Bad SDK hash: $part" }
    [IO.Compression.ZipFile]::ExtractToDirectory($archive, (Join-Path $work $part))
}

function New-ShareLogo([int]$size, [string]$name) {
    $bitmap = New-Object Drawing.Bitmap($size, $size)
    $canvas = [Drawing.Graphics]::FromImage($bitmap)
    $pen = New-Object Drawing.Pen([Drawing.Color]::White, 7)
    $brush = New-Object Drawing.SolidBrush([Drawing.Color]::FromArgb(0, 121, 107))
    try {
        $canvas.SmoothingMode = 'AntiAlias'
        $canvas.ScaleTransform($size / 100.0, $size / 100.0)
        $canvas.FillEllipse($brush, 1, 1, 98, 98)
        $pen.StartCap = $pen.EndCap = 'Round'
        $canvas.DrawLine($pen, 24, 37, 76, 37)
        $canvas.DrawLine($pen, 63, 24, 76, 37)
        $canvas.DrawLine($pen, 63, 50, 76, 37)
        $canvas.DrawLine($pen, 76, 63, 24, 63)
        $canvas.DrawLine($pen, 37, 50, 24, 63)
        $canvas.DrawLine($pen, 37, 76, 24, 63)
        $bitmap.Save((Join-Path $assets $name), [Drawing.Imaging.ImageFormat]::Png)
    } finally { $brush.Dispose(); $pen.Dispose(); $canvas.Dispose(); $bitmap.Dispose() }
}

[IO.Directory]::CreateDirectory($assets) | Out-Null
try {
    if ($FetchSdk) {
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        Expand-VerifiedSdk 'buildtools' '318a11f1c636b5902566f2a1dd2b5609c0626eab230cc17b588fd0cd07c58ce6'
        Expand-VerifiedSdk 'contracts' 'edcfd36ad8e378d206ab00245e74bcf9fcb49d2a14a3e1f3d5e2c2d1adbcd593'
        $Tools = Join-Path $work 'buildtools\bin\10.0.26100.0\x64'
        $References = Join-Path $work 'contracts\ref\netstandard2.0'
    }
    if (!$Tools -or !$References) { throw 'Specify -FetchSdk or both -Tools and -References.' }
    $makeappx = (Resolve-Path -LiteralPath (Join-Path $Tools 'makeappx.exe')).Path
    $refs = @('System.Runtime.Serialization.dll', 'System.Runtime.dll', 'System.Runtime.WindowsRuntime.dll', 'System.Runtime.InteropServices.WindowsRuntime.dll', 'System.Collections.dll', 'System.Threading.Tasks.dll') |
        ForEach-Object { "/r:$(Join-Path (Split-Path $compiler) $_)" }
    $refs += Get-ChildItem -LiteralPath $References -Filter '*.winmd' | ForEach-Object { "/r:$($_.FullName)" }
    $src = Join-Path $PSScriptRoot 'ShareTarget.cs'
    $test = Join-Path $work 'Tests.exe'
    & $compiler /nologo /codepage:65001 /warnaserror /platform:x64 @refs /main:TailShare.Windows.Tests "/out:$test" $src (Join-Path $PSScriptRoot 'Tests.cs')
    if ($LASTEXITCODE) { throw 'Test build failed.' }
    & $test
    if ($LASTEXITCODE) { throw 'Test failed.' }
    & $compiler /nologo /codepage:65001 /warnaserror /platform:x64 @refs /optimize+ /target:winexe "/out:$stage\ShareTarget.exe" $src
    if ($LASTEXITCODE) { throw 'Share target build failed.' }
    Add-Type -AssemblyName System.Drawing
    New-ShareLogo 44 'Icon.png'
    New-ShareLogo 50 'StoreLogo.png'
    New-ShareLogo 150 'Tile.png'
    [xml]$manifest = Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot 'AppxManifest.xml')
    $manifest.Package.Identity.Publisher = $Publisher
    $manifest.Package.Identity.Version = $Version
    $manifest.Save((Join-Path $stage 'AppxManifest.xml'))
    $msix = Join-Path $work 'TailShare.ShareTarget.msix'
    & $makeappx pack /d $stage /p $msix
    if ($LASTEXITCODE) { throw 'MSIX validation or packing failed.' }
    $out = [IO.Directory]::CreateDirectory($OutDir).FullName
    if ($IncludeSmokeSource) {
        $smoke = Join-Path $work 'ShareSource.exe'
        & $compiler /nologo /codepage:65001 /warnaserror /platform:x64 @refs /r:System.Windows.Forms.dll /r:System.Drawing.dll /target:winexe "/out:$smoke" (Join-Path $PSScriptRoot 'ShareSource.cs')
        if ($LASTEXITCODE) { throw 'Smoke test build failed.' }
        [IO.File]::Copy($smoke, (Join-Path $out 'ShareSource.exe'), $false)
    }
    $target = Join-Path $out "TailShare.ShareTarget-$Version-x64.msix"
    [IO.File]::Copy($msix, $target, $false)
    Write-Output "Unsigned package: $target"
    if ($Publisher -eq 'CN=TailShare') {
        $kit = Join-Path $out "TailShare.ShareTarget-$Version-dev"
        if (Test-Path -LiteralPath $kit) { throw 'Please use a new output directory.' }
        [IO.Directory]::CreateDirectory($kit) | Out-Null
        Copy-Item -LiteralPath $stage -Destination (Join-Path $kit 'layout') -Recurse
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'register.ps1') -Destination $kit
        Write-Output "Development layout: $kit"
    }
} finally {
    [IO.Directory]::Delete($work, $true)
}
