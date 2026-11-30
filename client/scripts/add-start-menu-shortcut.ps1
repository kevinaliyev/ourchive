# Adds "Ourchive (dev)" to your Start menu (this Windows user only), so Windows search starts the
# dev build in this checkout's client\bin\ourchive.exe. The shortcut points at that path, so it
# keeps working after every rebuild. Installed releases get their own "Ourchive" shortcut from the
# installer. Run it from your own terminal or Explorer:
#
#   .\scripts\add-start-menu-shortcut.ps1           # add or update the shortcut
#   .\scripts\add-start-menu-shortcut.ps1 -Remove   # take it away again
param([switch]$Remove)
$ErrorActionPreference = "Stop"

$exe = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot "..\bin\ourchive.exe"))
$link = Join-Path ([Environment]::GetFolderPath("Programs")) "Ourchive (dev).lnk"

if ($Remove) {
    if (Test-Path $link) {
        Remove-Item $link
        Write-Host "Removed $link"
    } else {
        Write-Host "There is no $link to remove."
    }
    return
}

if (-not (Test-Path $exe)) {
    Write-Warning "$exe isn't built yet. The shortcut works once it is (wails3 task build)."
}
$shell = New-Object -ComObject WScript.Shell
$shortcut = $shell.CreateShortcut($link)
$shortcut.TargetPath = $exe
$shortcut.WorkingDirectory = Split-Path $exe
$shortcut.IconLocation = "$exe,0"
$shortcut.Description = "Ourchive desktop app (dev build from $(Split-Path (Split-Path $exe)))"
$shortcut.Save()
Write-Host "Added $link -> $exe"
Write-Host "Search for Ourchive in Start. It can take a few seconds to show up."
