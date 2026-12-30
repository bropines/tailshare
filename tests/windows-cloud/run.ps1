param([string]$Distro='android',[string]$SourceDir=$PSScriptRoot)
$ErrorActionPreference='Stop'
$here=(Get-Item -LiteralPath $SourceDir).FullName
if($here -notmatch '^\\\\(?:wsl\.localhost|wsl\$)\\([^\\]+)\\(.+)$' -or $Matches[1] -ne $Distro){throw 'Run from the WSL checkout via its UNC path.'}
$source='/'+$Matches[2].Replace('\','/')
$out=Join-Path $env:TEMP ('ts-cloud-'+[guid]::NewGuid().ToString('N')+'.exe')
$linux=(wsl.exe -d $Distro -e wslpath -a $out).Trim()
wsl.exe -d $Distro --cd $source -e bash -c 'export PATH=/usr/local/go/bin:$PATH; bash build.sh "$1"' bash $linux
if($LASTEXITCODE){throw 'build'}
try{& $out '-test.run=^TestCloudRealWindows$' '-test.v' '-test.timeout=150s';if($LASTEXITCODE){throw 'test'}}finally{Remove-Item -LiteralPath $out}
