# Installs gitsi on Windows, or updates it, for the current user and without administrator rights:
#   irm https://github.com/ShizukaJiku/gitsi/releases/latest/download/install.ps1 | iex
# A given version: $env:GITSI_VERSION = '3.8.0' before that line.
# It runs inside a block so that nothing of it stays in the console it is pasted into. It uses .NET where Windows PowerShell 5.1
# has a script module (Expand-Archive, Get-FileHash): those do not load under the default execution policy.
& {
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue' # 5.1 downloads many times slower while it draws the bar
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
  Add-Type -AssemblyName System.IO.Compression.FileSystem

  $releases = 'https://github.com/ShizukaJiku/gitsi/releases'
  $environment = 'HKCU:\Environment'
  $dir = Join-Path $env:LOCALAPPDATA 'gitsi\bin'
  $exe = Join-Path $dir 'gitsi.exe'
  $new = Join-Path $dir 'gitsi-new.exe'

  # a 32-bit PowerShell says x86 and keeps the real one in the other variable
  $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
  $arch = switch ($cpu) { 'AMD64' { 'amd64' } 'ARM64' { 'arm64' } default { throw "gitsi has no build for this processor ($cpu)" } }

  $tmp = Join-Path ([IO.Path]::GetTempPath()) ('gitsi-install-' + [guid]::NewGuid())
  New-Item -ItemType Directory -Path $tmp, $dir -Force | Out-Null
  try {
    $from = if ($env:GITSI_VERSION) { "$releases/download/v$($env:GITSI_VERSION.TrimStart('v'))" } else { "$releases/latest/download" }
    $sums = Join-Path $tmp 'SHA256SUMS.txt'
    Invoke-WebRequest -UseBasicParsing "$from/SHA256SUMS.txt" -OutFile $sums
    $line = [IO.File]::ReadAllText($sums) -split "`n" | Where-Object { $_ -match "^([0-9a-f]{64})  (gitsi-([0-9A-Za-z.+-]+)-windows-$arch\.zip)\s*$" } | Select-Object -First 1
    if (-not $line) { throw "$from has no gitsi for Windows $arch" }
    $null = $line -match '^([0-9a-f]{64})  (gitsi-(.+)-windows-.+\.zip)'
    $want, $name, $version = $Matches[1], $Matches[2], $Matches[3]

    Write-Host "Downloading gitsi $version ($arch)..."
    $zip = Join-Path $tmp $name
    # by its version, not 'latest': a release published right now would not match the sums already read
    Invoke-WebRequest -UseBasicParsing "$releases/download/v$version/$name" -OutFile $zip
    $sha = [Security.Cryptography.SHA256]::Create()
    $got = [BitConverter]::ToString($sha.ComputeHash([IO.File]::ReadAllBytes($zip))).Replace('-', '').ToLowerInvariant()
    if ($got -ne $want) { throw "the SHA256 of $name does not match: expected $want, got $got. Nothing was installed" }

    $archive = [IO.Compression.ZipFile]::OpenRead($zip)
    try { [IO.Compression.ZipFileExtensions]::ExtractToFile($archive.GetEntry('gitsi.exe'), $new, $true) } finally { $archive.Dispose() }
    $says = & $new version
    if ($LASTEXITCODE -ne 0) { throw "the downloaded gitsi does not run here (exit code $LASTEXITCODE). Nothing was installed" }

    # Windows does not overwrite a program in use, but it renames it: the same steps as 'gitsi update' (internal/install)
    Remove-Item "$exe.old-*" -Force -ErrorAction SilentlyContinue
    $old = "$exe.old-$([DateTime]::UtcNow.Ticks)"
    $had = Test-Path -LiteralPath $exe
    if ($had) { [IO.File]::Move($exe, $old) }
    try { [IO.File]::Move($new, $exe) } catch { if ($had) { [IO.File]::Move($old, $exe) }; throw }
    Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue # in use: the next run removes it
  } finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $new -Force -ErrorAction SilentlyContinue
  }

  # The account's PATH, unexpanded so that its %VARIABLES% stay (as dockercli.UserPathScript does)
  if (-not (Test-Path -LiteralPath $environment)) { New-Item -Path $environment -Force | Out-Null }
  $raw = [string](Get-Item -LiteralPath $environment).GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
  $parts = @($raw -split ';' | Where-Object { $_ -ne '' })
  if (@($parts | Where-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') -ieq $dir }).Count -eq 0) {
    Set-ItemProperty -LiteralPath $environment -Name Path -Value ((@($parts) + $dir) -join ';') -Type ExpandString
    # setting any variable this way tells the open programs that the environment changed
    [Environment]::SetEnvironmentVariable('GITSI_PATH_REFRESH', '1', 'User'); [Environment]::SetEnvironmentVariable('GITSI_PATH_REFRESH', $null, 'User')
  }
  if (@($env:Path -split ';' | Where-Object { $_.TrimEnd('\') -ieq $dir }).Count -eq 0) { $env:Path = $env:Path.TrimEnd(';') + ";$dir" }

  Write-Host "Installed: $says"
  Write-Host "           $exe"
  $first = (Get-Command gitsi -CommandType Application | Select-Object -First 1).Source
  if ($first -ne $exe) { Write-Warning "another gitsi comes first in the PATH, and it is the one that runs: $first" }
  Write-Host 'Next, on the machine you work on: gitsi setup edge -host <address of the one that serves> -user <your user there>. It prints what to run on the other one'
}
