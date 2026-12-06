$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $true

$root = Split-Path -Parent $PSScriptRoot
$project = "gitsi-gateway-test-$PID"
$compose = @('compose', '-p', $project, '-f', (Join-Path $root 'examples/gateway/compose.yaml'))
$env:GITSI_GATEWAY_CONTROL_PORT = '0'
$cred = [IO.Path]::GetTempFileName()

function Invoke-Cli {
    docker @compose exec -T gateway gitsi gateway @args
}

try {
    docker @compose up -d --build --wait
    $key = [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
    Set-Content -LiteralPath $cred -Value $key
    docker @compose cp $cred gateway:/tmp/fixture-token
    Invoke-Cli edge trust fixture-edge -token-file /tmp/fixture-token
    docker @compose exec -T gateway rm /tmp/fixture-token

    foreach ($service in @(
        @{ Name = 'redis'; Port = 6379; Address = 'redis:6379' }
        @{ Name = 'postgres'; Port = 5432; Address = 'postgres:5432' }
        @{ Name = 'http'; Port = 8080; Address = 'http:80' }
    )) {
        Invoke-Cli listener add $service.Name -port $service.Port -network integration -consumer lab
        Invoke-Cli profile set $service.Name local -address $service.Address
        Invoke-Cli profile set $service.Name edge -edge fixture-edge -target $service.Name -revision 1
    }
    Invoke-Cli config validate
    Invoke-Cli config apply

    $redis = docker @compose exec -T redis-client redis-cli -h gitsi -p 6379 PING
    if ($redis -ne 'PONG') { throw "Redis test failed: $redis" }
    $db = docker @compose exec -T postgres-client env PGPASSWORD=fixture-only-password psql -X -h gitsi -p 5432 -U fixture -d fixture -Atc 'select current_database()'
    if ($db -ne 'fixture') { throw "PostgreSQL test failed: $db" }
    $html = docker @compose exec -T http-client wget -qO- 'http://gitsi:8080/'
    if (($html -join '') -notmatch 'Welcome to nginx') { throw 'HTTP test failed' }

    $status = Invoke-Cli status | ConvertFrom-Json
    if ($status.listeners.redis.active -ne 'local' -or $status.edges.'fixture-edge') {
        throw 'Unexpected profile or edge status'
    }
    Write-Output 'Gateway Docker smoke passed for Redis, PostgreSQL and HTTP.'
} finally {
    docker @compose down --volumes
    Remove-Item -LiteralPath $cred
}
