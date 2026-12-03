# Copyright (c) 2026 clxtch.dev
#Requires -Version 5.1
#Requires -RunAsAdministrator
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Executable,
    [Parameter(Mandatory)][string]$Configuration,
    [Parameter(Mandatory)][pscredential]$Account
)
$ErrorActionPreference = 'Stop'
$name = 'ClxtchMCManager'
if (Get-Service -Name $name -ErrorAction SilentlyContinue) {
    throw 'ClxtchMCManager is already registered. Use Services to manage the existing installation.'
}
$exe = (Resolve-Path -LiteralPath $Executable).ProviderPath
$binary = Get-Item -LiteralPath $exe
if ($binary.PSIsContainer -or $binary.Extension -ne '.exe') { throw 'Specify the installed Windows executable.' }
$config = Get-Content -Raw -LiteralPath $Configuration | ConvertFrom-Json
$allowed = @('CLXTCH_DATABASE_URL_FILE','CLXTCH_SESSION_KEY_FILE','CLXTCH_SECRET_KEY_FILE','CLXTCH_WEB_DIR',
    'CLXTCH_HTTPS_CERT','CLXTCH_HTTPS_KEY','CLXTCH_ORIGIN','CLXTCH_LISTEN','CLXTCH_GAME_HOST',
    'CLXTCH_NODES','CLXTCH_AGENT_CA','CLXTCH_AGENT_CLIENT_CERT','CLXTCH_AGENT_CLIENT_KEY',
    'CLXTCH_UPLOAD_ROOT','CLXTCH_SERVICE_LOG')
$values = @{}
foreach ($entry in $config.PSObject.Properties) {
    if ($entry.Name -cnotin $allowed -or $entry.Value -isnot [string] -or $entry.Value -match '[\x00-\x1f]') {
        throw "Invalid service setting: $($entry.Name)"
    }
    $values[$entry.Name] = $entry.Value
}
foreach ($key in @('CLXTCH_DATABASE_URL_FILE','CLXTCH_SESSION_KEY_FILE','CLXTCH_HTTPS_CERT','CLXTCH_HTTPS_KEY',
    'CLXTCH_WEB_DIR','CLXTCH_SERVICE_LOG','CLXTCH_ORIGIN')) {
    if (-not $values[$key]) { throw "Missing service setting: $key" }
}
foreach ($key in $values.Keys | Where-Object { $_ -match '(_FILE|_DIR|_CERT|_KEY|_CA|_ROOT|_LOG)$' }) {
    if ($values[$key] -notmatch '^[A-Za-z]:[\\/]') { throw "Use a fully qualified local path for $key" }
}
New-Service -Name $name -BinaryPathName ('"{0}"' -f $exe) -DisplayName 'clxtch MC-Manager' `
    -Description 'clxtch.dev Minecraft control plane' -StartupType Manual -Credential $Account | Out-Null
$serviceKey = "HKLM:\SYSTEM\CurrentControlSet\Services\$name"
try {
    $environment = [string[]]@($values.Keys | Sort-Object | ForEach-Object { "$_=$($values[$_])" })
    New-ItemProperty -LiteralPath $serviceKey -Name Environment -PropertyType MultiString -Value $environment -Force | Out-Null
    Set-Service -Name $name -StartupType Automatic
} catch {
    Write-Warning 'The service remains registered. Inspect its configuration before starting it.'
    throw
}
Write-Output "Registered $name. Start it with Start-Service $name after database and certificates are ready."
