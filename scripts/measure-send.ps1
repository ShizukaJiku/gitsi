<#
.SYNOPSIS
  On an EDGE: compares `gitsi send` with plain scp, for one big file and for a folder of many small files.

.DESCRIPTION
  Creates scratch data under %TEMP%, sends it both ways and prints the seconds each took. It only reads and writes under
  %TEMP% here and in the hub's home (scp-bench, removed at the end); the sent items stay in the hub's inbox: discard them
  on the hub with `gitsi take -rm`. scp needs -HubHost (user@host, as ssh reaches the hub).

.EXAMPLE
  .\scripts\measure-send.ps1 -HubHost me@hub -FileMB 200 -SmallFiles 3000
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory)][string]$HubHost,
  [int]$FileMB = 200,
  [int]$SmallFiles = 3000
)
$ErrorActionPreference = "Stop"
$dir = Join-Path $env:TEMP "gitsi-measure-send"
Remove-Item -Recurse -Force $dir -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Path "$dir\many" | Out-Null

# Random bytes (incompressible, the worst case for gzip) and many small text files (the worst case for scp -r).
$big = Join-Path $dir "big.bin"
$rng = [Security.Cryptography.RandomNumberGenerator]::Create()
$fs = [IO.File]::Create($big)
$buf = New-Object byte[] (1MB)
1..$FileMB | ForEach-Object { $rng.GetBytes($buf); $fs.Write($buf, 0, $buf.Length) }
$fs.Close()
1..$SmallFiles | ForEach-Object { Set-Content -Path "$dir\many\f$_.txt" -Value ("line $_`n" * 50) }

function Measure-Step([string]$label, [scriptblock]$run) {
  $t = Measure-Command { & $run | Out-Null }
  "{0,-34} {1,7:N1} s" -f $label, $t.TotalSeconds
}

Measure-Step "send file ($FileMB MB)"            { gitsi send $big }
Measure-Step "scp file ($FileMB MB)"             { scp -q $big "${HubHost}:scp-bench-big.bin" }
Measure-Step "send folder ($SmallFiles files)"   { gitsi send "$dir\many" }
Measure-Step "scp -r folder ($SmallFiles files)" { scp -q -r "$dir\many" "${HubHost}:scp-bench-many" }

ssh $HubHost "powershell -NoProfile -Command Remove-Item -Recurse -Force scp-bench-big.bin,scp-bench-many -ErrorAction SilentlyContinue"
Remove-Item -Recurse -Force $dir
