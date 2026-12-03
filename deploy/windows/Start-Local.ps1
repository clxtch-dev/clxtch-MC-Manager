# Copyright (c) 2026 clxtch.dev
#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$PostgresArchive,
    [string]$StateDirectory,
    [string]$WorkerConfig,
    [ValidateRange(1024,65535)][int]$DatabasePort = 55432,
    [ValidateRange(1024,65535)][int]$PanelPort = 58443,
    [switch]$SmokeTest
)
$ErrorActionPreference = 'Stop'
$package = $PSScriptRoot
$root = Join-Path $env:LOCALAPPDATA 'clxtch\MC-Manager\local-preview'
if ($StateDirectory) { $root = [IO.Path]::GetFullPath($StateDirectory) }
if ($SmokeTest -and !$StateDirectory) { throw 'Smoke tests require a separate state directory.' }
$expectedHash = 'E4B31879202D87894375EEE6CFC88ADF5AFBB030687A3674361D78E427357F24'
$origin = "http://localhost:$panelPort"
$workerConfigSpecified = [bool]$WorkerConfig
if (!$WorkerConfig) { $WorkerConfig = Join-Path $package 'starter-worker.json' }
$databaseStarted = $false
$panel = $null
$lock = $null

function New-RandomString([switch]$UrlSafe) {
    $bytes = New-Object byte[] 32
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    $value = [Convert]::ToBase64String($bytes)
    if ($UrlSafe) { return $value.TrimEnd('=').Replace('+','-').Replace('/','_') }
    return $value
}

function Get-LocalSecret([string]$Name, [switch]$UrlSafe) {
    $file = Join-Path $root $Name
    if (!(Test-Path -LiteralPath $file)) {
        [IO.File]::WriteAllText($file, (New-RandomString -UrlSafe:$UrlSafe))
    }
    return [IO.File]::ReadAllText($file).Trim()
}

function Assert-Exit([string]$Operation) {
    if ($LASTEXITCODE -ne 0) { throw "$Operation failed (exit $LASTEXITCODE)." }
}

function Set-StarterWorker {
    $env:CLXTCH_NODES = '{}'
    Remove-Item Env:CLXTCH_STARTER -ErrorAction SilentlyContinue
    if (!(Test-Path -LiteralPath $WorkerConfig -PathType Leaf)) {
        if ($workerConfigSpecified) { throw 'Worker configuration file not found.' }
        return
    }
    $settings = Get-Content -Raw -LiteralPath $WorkerConfig | ConvertFrom-Json
    if ($settings.nodeId -cnotmatch '^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$' -or
        $settings.fingerprint -notmatch '^[0-9a-fA-F]{64}$' -or !$settings.agentUrl -or !$settings.gameHost) {
        throw 'Worker configuration needs a node UUID, agent URL, game host and certificate fingerprint.'
    }
    if ($settings.acceptEULA -isnot [bool] -or !$settings.acceptEULA) {
        throw 'Read https://www.minecraft.net/eula and set acceptEULA to true before starting the Minecraft instance.'
    }
    $settingsDirectory = Split-Path -Parent (Resolve-Path -LiteralPath $WorkerConfig).Path
    foreach ($item in @(
        @{ Field = 'caCertificate'; Environment = 'CLXTCH_AGENT_CA' },
        @{ Field = 'clientCertificate'; Environment = 'CLXTCH_AGENT_CLIENT_CERT' },
        @{ Field = 'clientKey'; Environment = 'CLXTCH_AGENT_CLIENT_KEY' }
    )) {
        $value = [string]$settings.($item.Field)
        if (!$value) { throw "Missing worker setting: $($item.Field)" }
        if (![IO.Path]::IsPathRooted($value)) { $value = Join-Path $settingsDirectory $value }
        $file = (Resolve-Path -LiteralPath $value).Path
        [Environment]::SetEnvironmentVariable($item.Environment, $file, 'Process')
    }
    $nodes = @{}
    $nodes[$settings.nodeId] = [string]$settings.agentUrl
    $env:CLXTCH_NODES = $nodes | ConvertTo-Json -Compress
    $env:CLXTCH_GAME_HOST = [string]$settings.gameHost
    $env:CLXTCH_STARTER = @{
        NodeID = $settings.nodeId
        Fingerprint = $settings.fingerprint
        AdminEmail = 'admin@localhost.test'
        AcceptEULA = $true
    } | ConvertTo-Json -Compress
    Write-Host 'The first Minecraft server will start after the worker connects and provisioning completes.'
}

function Get-ArchiveDigest([string]$Path) {
    $stream = [IO.File]::OpenRead($Path)
    $sha = [Security.Cryptography.SHA256]::Create()
    try { return [BitConverter]::ToString($sha.ComputeHash($stream)).Replace('-', '') }
    finally { $sha.Dispose(); $stream.Dispose() }
}

try {
    New-Item -ItemType Directory -Path $root -Force | Out-Null
    $lock = [IO.File]::Open((Join-Path $root 'launcher.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
    $pgDir = Join-Path $root 'postgres-17.9'
    $bin = Join-Path $pgDir 'pgsql\bin'
    if (!(Test-Path -LiteralPath (Join-Path $pgDir 'ready'))) {
        New-Item -ItemType Directory -Path $pgDir -Force | Out-Null
        if (!$PostgresArchive) { $PostgresArchive = Join-Path $pgDir 'postgres.zip' }
        if (!(Test-Path -LiteralPath $PostgresArchive)) {
            Write-Host 'Downloading portable PostgreSQL (about 334 MB, first launch only)...'
            & curl.exe -fL --retry 2 --output $PostgresArchive 'https://get.enterprisedb.com/postgresql/postgresql-17.9-1-windows-x64-binaries.zip'
            Assert-Exit 'PostgreSQL download'
        }
        if ((Get-ArchiveDigest $PostgresArchive) -ne $expectedHash) {
            throw 'The PostgreSQL archive did not match the expected SHA-256. Replace the invalid archive before retrying.'
        }
        Write-Host 'Extracting PostgreSQL...'
        & tar.exe -xf $PostgresArchive -C $pgDir 'pgsql/bin' 'pgsql/lib' 'pgsql/share'
        Assert-Exit 'PostgreSQL extraction'
        [IO.File]::WriteAllText((Join-Path $pgDir 'ready'), $expectedHash)
    }
    $cluster = Join-Path $root 'database'
    $bootstrapPassword = Get-LocalSecret 'database-admin-key' -UrlSafe
    $appPassword = Get-LocalSecret 'database-app-key' -UrlSafe
    if (!(Test-Path -LiteralPath (Join-Path $cluster 'PG_VERSION'))) {
        $passwordFile = Join-Path $root 'init-password'
        [IO.File]::WriteAllText($passwordFile, $bootstrapPassword)
        try {
            & "$bin\initdb.exe" -D $cluster -U clxtch_bootstrap -A scram-sha-256 --encoding=UTF8 --locale=C "--pwfile=$passwordFile"
            Assert-Exit 'PostgreSQL initialization'
        } finally { Remove-Item -LiteralPath $passwordFile -Force }
    }
    & "$bin\pg_ctl.exe" -D $cluster -l (Join-Path $root 'postgres.log') -o "-h 127.0.0.1 -p $databasePort" -w start
    Assert-Exit 'Private PostgreSQL startup'
    $databaseStarted = $true

    $psqlArgs = @('-X','-w','-v','ON_ERROR_STOP=1','-h','127.0.0.1','-p',"$databasePort",'-U','clxtch_bootstrap','-d','postgres')
    $env:PGPASSWORD = $bootstrapPassword
    try {
        & "$bin\psql.exe" @psqlArgs -q -f (Join-Path $package 'db\migrations\0001_initial.sql')
        Assert-Exit 'Panel database migration'
        $role = & "$bin\psql.exe" @psqlArgs -Atqc "SELECT 1 FROM pg_roles WHERE rolname='clxtch_app'"
        Assert-Exit 'Application role check'
        if ($role -ne '1') {
            "CREATE ROLE clxtch_app LOGIN PASSWORD '$appPassword'; GRANT clxtch_runtime TO clxtch_app;" |
                & "$bin\psql.exe" @psqlArgs -q
            Assert-Exit 'Application role creation'
        }
        $adminExists = & "$bin\psql.exe" @psqlArgs -Atqc 'SELECT 1 FROM clxtch.users WHERE platform_admin LIMIT 1'
        Assert-Exit 'Panel administrator check'
    } finally { Remove-Item Env:PGPASSWORD -ErrorAction SilentlyContinue }

    $env:CLXTCH_DATABASE_URL = "postgresql://clxtch_app:$appPassword@127.0.0.1:$databasePort/postgres?sslmode=disable"
    $env:CLXTCH_SESSION_KEY = Get-LocalSecret 'session-key'
    $env:CLXTCH_SECRET_KEY = Get-LocalSecret 'secret-key'
    $env:CLXTCH_ORIGIN = $origin
    $env:CLXTCH_LOCAL_PREVIEW = 'true'
    $env:CLXTCH_WEB_DIR = Join-Path $package 'web\dist'
    $env:CLXTCH_UPLOAD_ROOT = Join-Path $root 'uploads'
    Set-StarterWorker
    foreach ($key in 'CLXTCH_DATABASE_URL_FILE','CLXTCH_SESSION_KEY_FILE','CLXTCH_SECRET_KEY_FILE') {
        Remove-Item "Env:$key" -ErrorAction SilentlyContinue
    }
    $exe = Join-Path $package 'clxtch-mc-manager.exe'
    if ($adminExists -ne '1') {
        $password = New-RandomString -UrlSafe
        $password | & $exe admin bootstrap 'admin@localhost.test'
        Assert-Exit 'Panel administrator creation'
        if (!$SmokeTest) {
            Write-Host "First sign-in email: admin@localhost.test"
            Write-Host "Generated password: $password"
            Write-Host 'Save this password now. It is displayed only on first launch.'
        }
    }
    $log = Join-Path $root 'panel.log'
    $panel = Start-Process -FilePath $exe -WindowStyle Hidden -PassThru -RedirectStandardError $log
    $ready = $false
    for ($attempt = 0; $attempt -lt 30; $attempt++) {
        if ($panel.HasExited) { break }
        try {
            $probe = [Net.HttpWebRequest]::Create("$origin/api/v1/health/ready")
            $probe.Proxy = $null
            $probe.Timeout = 2000
            $probe.AllowAutoRedirect = $false
            $response = $probe.GetResponse()
            try { $ready = ([int]$response.StatusCode -eq 200) }
            finally { $response.Dispose() }
            if ($ready) { break }
        } catch [Net.WebException] {
            if ($_.Exception.Response) { $_.Exception.Response.Dispose() }
        }
        Start-Sleep -Seconds 1
    }
    if (!$ready) { throw "The panel did not become ready. See $log" }
    Write-Host "clxtch MC-Manager is ready at $origin"
    if (!$SmokeTest) {
        Write-Host 'Keep this window open while testing. Press Enter here to stop the local preview.'
        Start-Process $origin
        [void](Read-Host 'Press Enter to stop')
    }
} catch {
    Write-Error -ErrorAction Continue $_
    exit 1
} finally {
    if ($panel -and !$panel.HasExited) { $panel.Kill(); [void]$panel.WaitForExit(5000) }
    if ($databaseStarted) { & "$bin\pg_ctl.exe" -D $cluster -m fast -w stop }
    if ($lock) { $lock.Dispose() }
}
