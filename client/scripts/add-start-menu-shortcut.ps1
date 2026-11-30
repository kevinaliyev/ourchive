# Adds "ourchive" to your Start menu (this Windows user only), so Windows search starts the dev
# build in this checkout's client\bin\ourchive.exe. The shortcut points at that path, so it keeps
# working after every rebuild. It also removes the "Ourchive (dev)" shortcut older versions of this
# script made. Run it from your own terminal or Explorer:
#
#   .\scripts\add-start-menu-shortcut.ps1           # add or update the shortcut
#   .\scripts\add-start-menu-shortcut.ps1 -Remove   # take it away again
#
# An installed release has its own "ourchive" shortcut. If this user's Start menu already has one
# that starts another copy, the script leaves it alone unless you pass -Force.
param([switch]$Remove, [switch]$Force)
$ErrorActionPreference = "Stop"

$exe = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot "..\bin\ourchive.exe"))
$programs = [Environment]::GetFolderPath("Programs")
$link = Join-Path $programs "ourchive.lnk"
$oldLink = Join-Path $programs "Ourchive (dev).lnk"
$shell = New-Object -ComObject WScript.Shell

if (Test-Path -LiteralPath $oldLink) {
    Remove-Item -LiteralPath $oldLink
    Write-Host "Removed the old $oldLink"
}

if ($Remove) {
    if ((Test-Path -LiteralPath $link) -and ($shell.CreateShortcut($link).TargetPath -ieq $exe)) {
        Remove-Item -LiteralPath $link
        Write-Host "Removed $link"
    } else {
        Write-Host "There is no shortcut to this build ($link) to remove."
    }
    return
}

if ((Test-Path -LiteralPath $link) -and -not $Force) {
    $target = $shell.CreateShortcut($link).TargetPath
    if ($target -and $target -ine $exe) {
        Write-Warning "$link already starts $target. Pass -Force to point it at this build instead."
        return
    }
}
if (-not (Test-Path -LiteralPath $exe)) {
    Write-Warning "$exe isn't built yet. The shortcut works once it is (wails3 task build)."
}
$shortcut = $shell.CreateShortcut($link)
$shortcut.TargetPath = $exe
$shortcut.WorkingDirectory = Split-Path $exe
$shortcut.IconLocation = "$exe,0"
$shortcut.Description = "ourchive desktop app, built from $(Split-Path (Split-Path (Split-Path $exe)))"
$shortcut.Save()
Write-Host "Added $link -> $exe"
Write-Host "Search for ourchive in Start. It can take a few seconds to show up."
