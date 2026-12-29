param(
    [string]$BinaryPath = "",
    [string]$WinstallerPath = "",
    [string]$Version = ""
)

$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$cfgTemplate = Join-Path $repoRoot "client\build\windows\winstaller\installer.json"
$outDir = Join-Path $repoRoot "dist"

if (-not $WinstallerPath) {
    $candidates = @(
        $env:WINSTALLER_EXE,
        (Join-Path (Split-Path $repoRoot -Parent) "winstaller\dist\ToyheartInstaller.exe")
    ) | Where-Object { $_ -and (Test-Path $_) }
    $WinstallerPath = $candidates | Select-Object -First 1
}
if (-not $WinstallerPath -or -not (Test-Path $WinstallerPath)) {
    Write-Error "ToyheartInstaller.exe not found. Pass -WinstallerPath or set WINSTALLER_EXE."
    exit 1
}

if (-not $BinaryPath) {
    $BinaryPath = Join-Path $repoRoot "client\bin\ourchive.exe"
}
if (-not (Test-Path $BinaryPath)) {
    Write-Error "ourchive.exe not found at '$BinaryPath'. Build with 'wails3 task build' or pass -BinaryPath."
    exit 1
}

if (-not $Version) {
    $verFile = Get-Content (Join-Path $repoRoot "internal\version\version.go") -Raw
    if ($verFile -match 'var\s+Version\s*=\s*"([^"]+)"') {
        $Version = $Matches[1].TrimStart("v")
    } else {
        $Version = "auto"
    }
}

$stage = Join-Path ([System.IO.Path]::GetTempPath()) ("ourchive-winstaller-" + [guid]::NewGuid().ToString("N"))
$appDir = Join-Path $stage "app"
New-Item -ItemType Directory -Force -Path $appDir, $outDir | Out-Null

try {
    Copy-Item $BinaryPath (Join-Path $appDir "ourchive.exe")
    Copy-Item (Join-Path $repoRoot "client\build\windows\winstaller\banner.png") (Join-Path $stage "banner.png")
    Copy-Item (Join-Path $repoRoot "client\build\windows\icon.ico") (Join-Path $stage "icon.ico")
    Copy-Item (Join-Path $repoRoot "LICENSE") (Join-Path $stage "LICENSE.txt")

    $cfg = Get-Content $cfgTemplate -Raw | ConvertFrom-Json
    $cfg.version = $Version
    $cfg.source = "app"
    $cfg.banner = "banner.png"
    $cfg.icon = "icon.ico"
    $cfg.license = "LICENSE.txt"
    $cfg.output = $outDir
    $stageCfg = Join-Path $stage "installer.json"
    $cfg | ConvertTo-Json -Depth 5 | Set-Content -Path $stageCfg -Encoding UTF8

    & $WinstallerPath --build $stageCfg | Out-Host
    if ($LASTEXITCODE -ne 0) { throw "winstaller build failed (exit $LASTEXITCODE)" }

    $built = Join-Path $outDir "Ourchive-Setup.exe"
    $final = Join-Path $outDir "ourchive-client-windows-amd64.exe"
    Move-Item -Force $built $final
    Write-Host "Built $final (version $Version)" -ForegroundColor Green
} finally {
    Remove-Item -Recurse -Force $stage -ErrorAction SilentlyContinue
}
