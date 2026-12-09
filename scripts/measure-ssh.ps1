<#
.SYNOPSIS
  Measures, on an edge, where the time of short gitsi commands goes: connection, login, the hub's shell starting, the answer.

.DESCRIPTION
  Runs read-only commands (nothing is sent, run or changed on the hub) several times with 'gitsi -v', reads the milestones each
  ssh run reports (connected, authenticated, command, output, total; ms since ssh started) and prints their median and 95th
  percentile per command. Run it on the edge that will use gitsi, over its real network (VPN included).

  Nothing is written to disk: the report goes to the console. It shows no command, path, host or key.

.EXAMPLE
  .\scripts\measure-ssh.ps1              # 10 runs of each command
  .\scripts\measure-ssh.ps1 -Runs 30
#>
[CmdletBinding()]
param(
  [int]$Runs = 10,
  [string]$Gitsi = "gitsi"
)

$ErrorActionPreference = "Stop"
if ($Runs -lt 1) { throw "-Runs must be 1 or more" }

# read-only commands: each one opens at least one ssh run
$commands = @(
  @{ Name = "status"; Args = @("status") },
  @{ Name = "repo list"; Args = @("repo", "list") },
  @{ Name = "take -list"; Args = @("take", "-list") }
)
$milestone = '\[[^\];]*; (?:connected (?<connected>\d+))?(?:, )?(?:authenticated (?<authenticated>\d+))?(?:, )?(?:command (?<command>\d+))?(?:, )?(?:output (?<output>\d+))?, (?<total>\d+) ms\]'

function Get-Percentile([double[]]$values, [double]$p) {
  if ($values.Count -eq 0) { return $null }
  $sorted = $values | Sort-Object
  $i = [math]::Ceiling($p * $sorted.Count) - 1
  return $sorted[[math]::Max(0, [math]::Min($i, $sorted.Count - 1))]
}

$rows = @()
foreach ($c in $commands) {
  $samples = @{ connected = @(); authenticated = @(); command = @(); output = @(); total = @() }
  $wall = @()
  $sshRuns = 0
  for ($i = 0; $i -lt $Runs; $i++) {
    $watch = [Diagnostics.Stopwatch]::StartNew()
    $prev = $ErrorActionPreference
    $ErrorActionPreference = "Continue" # gitsi -v writes to stderr; that is not an error here
    $lines = & $Gitsi -v @($c.Args) 2>&1 | ForEach-Object { "$_" }
    $ErrorActionPreference = $prev
    $wall += $watch.ElapsedMilliseconds
    foreach ($l in $lines) {
      $m = [regex]::Match($l, $milestone)
      if (-not $m.Success) { continue }
      $sshRuns++
      foreach ($k in @($samples.Keys)) {
        if ($m.Groups[$k].Success) { $samples[$k] += [double]$m.Groups[$k].Value }
      }
    }
  }
  $row = [ordered]@{ Command = $c.Name; "ssh per run" = [math]::Round($sshRuns / $Runs, 1) }
  foreach ($k in @("connected", "authenticated", "command", "output", "total")) {
    $row["$k p50"] = Get-Percentile $samples[$k] 0.5
    $row["$k p95"] = Get-Percentile $samples[$k] 0.95
  }
  $row["wall p50"] = Get-Percentile $wall 0.5
  $row["wall p95"] = Get-Percentile $wall 0.95
  $rows += [pscustomobject]$row
}

Write-Output "Milestones in ms since each ssh started ($Runs runs per command); wall = the whole command."
$rows | Format-List
Write-Output "Between 'command' and 'output' is mostly the hub's shell starting. Paste this report where it was asked for."
