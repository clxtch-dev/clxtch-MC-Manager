# Copyright (c) 2026 clxtch.dev
#Requires -Version 5.1
[CmdletBinding()]
param([string]$OutputDirectory)

$ErrorActionPreference = 'Stop'
$repository = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '../..')).Path
if (!$OutputDirectory) { $OutputDirectory = Join-Path $repository 'bin' }
$null = New-Item -ItemType Directory -Path $OutputDirectory -Force
$output = (Resolve-Path -LiteralPath $OutputDirectory).Path
$npm = (Get-Command npm.cmd -ErrorAction Stop).Source
$go = (Get-Command go.exe -ErrorAction Stop).Source
$scratch = Join-Path ([IO.Path]::GetTempPath()) ('clxtch-build-' + [guid]::NewGuid().ToString('N'))
$savedEnvironment = @{}
foreach ($name in 'GOOS', 'GOARCH', 'CGO_ENABLED') {
    $savedEnvironment[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}

function Invoke-Checked {
    param([string]$Executable, [string[]]$Arguments)
    & $Executable @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$(Split-Path $Executable -Leaf) failed with exit code $LASTEXITCODE." }
}

Push-Location $repository
try {
    $version = (Get-Content -Raw -LiteralPath 'web/package.json' | ConvertFrom-Json).version
    if ($version -notmatch '^\d+\.\d+\.\d+$') { throw 'A numeric dashboard version is required.' }
    if ((Get-Content -Raw -LiteralPath 'internal/buildinfo/version.go') -notmatch ('const Version = "' + [regex]::Escape($version) + '"')) {
        throw 'The dashboard and API versions must match.'
    }
    $bundleName = "clxtch-mc-manager-$version-windows-amd64-test"
    $bundle = Join-Path $scratch $bundleName
    $null = New-Item -ItemType Directory -Path "$bundle/web", "$bundle/db", "$bundle/deploy", "$bundle/linux" -Force

    Invoke-Checked $npm @('--prefix', 'web', 'ci')
    Invoke-Checked $npm @('--prefix', 'web', 'run', 'build')
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    Invoke-Checked $go @('build', '-trimpath', '-o', "$bundle/clxtch-mc-manager.exe", './cmd/clxtch-api')
    Invoke-Checked $go @('build', '-trimpath', '-o', "$bundle/clxtch-reset-local-admin.exe", './cmd/clxtch-reset-local-admin')
    $env:GOOS = 'linux'
    Invoke-Checked $go @('build', '-trimpath', '-o', "$bundle/linux/clxtch-agent", './cmd/clxtch-agent')

    Copy-Item -LiteralPath 'web/dist' -Destination "$bundle/web" -Recurse
    Copy-Item -LiteralPath 'db/migrations' -Destination "$bundle/db" -Recurse
    $launcherFiles = @('deploy/windows/Start-MC-Manager.cmd', 'deploy/windows/Start-Local.ps1', 'deploy/windows/Reset-Admin-Password.cmd')
    Copy-Item -LiteralPath $launcherFiles -Destination $bundle
    Copy-Item -LiteralPath 'README.md', 'CHANGELOG.md', 'LICENSE' -Destination $bundle
    Copy-Item -LiteralPath 'docs' -Destination $bundle -Recurse
    Copy-Item -LiteralPath 'deploy/Install-Worker.sh', 'deploy/agent.env.example', 'deploy/clxtch-agent.service' -Destination "$bundle/deploy"
    $null = New-Item -ItemType Directory -Path "$bundle/deploy/windows"
    Copy-Item -LiteralPath 'deploy/windows/New-WorkerVM.ps1', 'deploy/windows/Register-PanelService.ps1', 'deploy/windows/panel-service.example.json' -Destination "$bundle/deploy/windows"

    $archive = Join-Path $scratch "$bundleName.zip"
    Compress-Archive -LiteralPath $bundle -DestinationPath $archive -CompressionLevel Optimal
    $destination = Join-Path $output "$bundleName.zip"
    Move-Item -LiteralPath $archive -Destination $destination -Force
    Write-Output $destination
} finally {
    Pop-Location
    foreach ($name in $savedEnvironment.Keys) {
        [Environment]::SetEnvironmentVariable($name, $savedEnvironment[$name], 'Process')
    }
    # The random scratch path was constructed under the system temporary directory.
    if (Test-Path -LiteralPath $scratch -PathType Container) {
        $tempRoot = (Resolve-Path -LiteralPath ([IO.Path]::GetTempPath())).Path
        $resolvedScratch = (Resolve-Path -LiteralPath $scratch).Path
        if ((Split-Path $resolvedScratch -Parent) -eq $tempRoot.TrimEnd('\', '/')) {
            Remove-Item -LiteralPath $resolvedScratch -Recurse -Force
        }
    }
}
