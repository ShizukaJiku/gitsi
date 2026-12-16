<#
.SYNOPSIS
  Checks, builds (with version, commit and date) and optionally publishes or packages gitsi.

.DESCRIPTION
  1) go vet + go test   (skip with -SkipTests; -Fast runs the tests with -short and the test cache)
  2) go build with -trimpath and -ldflags for version, commit and date, so 'gitsi version' tells which commit and date each
     binary comes from. -trimpath removes this machine's paths (user and folders) from the executable and makes the build
     reproducible; the date is the commit's, not today's, for the same reason. The symbol table is kept on purpose: it makes
     the binary more transparent to security tooling (see docs/SECURITY-REVIEW.md).
  3) -Publish runs 'gitsi update -publish' (on the HUB) so the edge can download it with 'gitsi update'.
  4) -Dist builds amd64 and arm64 archives for Windows (.zip), Linux and macOS (.tar.gz) with SHA256SUMS.txt, and adds the
     install scripts.
     Use -Platform to package only selected systems and -DistDir to choose the output directory.

.EXAMPLE
  .\scripts\build.ps1                 # checks and builds bin\gitsi.exe
  .\scripts\build.ps1 -Publish        # ... and makes it available to the edge
  .\scripts\build.ps1 -Fast           # quick iteration: tests with -short (skips the slow ones) and the test cache
  .\scripts\build.ps1 -Dist           # release archives in dist\
#>
[CmdletBinding()]
param(
  [switch]$Publish,
  [switch]$Dist,
  [switch]$SkipTests,
  [switch]$Fast,
  [string]$Version = "",
  [string]$Go = "",
  [ValidateSet("windows", "linux", "darwin")]
  [string[]]$Platform = @("windows", "linux", "darwin"),
  [string]$DistDir = "dist"
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot          # repository root
Set-Location $root

if ($Publish -and $Dist) { throw "-Publish and -Dist do not combine: publish a local build, or package a release." }

function Resolve-Go {
  param([string]$Hint)
  $candidates = @()
  if ($Hint) { $candidates += $Hint }
  if ($env:GITSI_GO) { $candidates += $env:GITSI_GO }
  $cmd = Get-Command go -ErrorAction SilentlyContinue
  if ($cmd) { $candidates += $cmd.Source }
  foreach ($c in $candidates) {
    if (-not $c) { continue }
    try { & $c version *> $null; if ($LASTEXITCODE -eq 0) { return $c } } catch { }
  }
  throw "No working Go was found. Give its path with -Go or the GITSI_GO variable."
}

$go = Resolve-Go $Go
Write-Host "Go: $go"

if (-not $SkipTests) {
  Write-Host "== go vet"; & $go vet ./...
  if ($LASTEXITCODE -ne 0) { throw "go vet failed" }
  $testArgs = @("./...")
  if ($Fast) { $testArgs += "-short" } else { $testArgs += "-count=1" }
  Write-Host "== go test $($testArgs -join ' ')"; & $go test @testArgs
  if ($LASTEXITCODE -ne 0) { throw "the tests failed" }
}

# Version: the given one, or the one in the code (internal\version\version.go)
if (-not $Version) {
  $m = Select-String -Path "internal\version\version.go" -Pattern 'Version = "([^"]+)"' | Select-Object -First 1
  if ($m) { $Version = $m.Matches[0].Groups[1].Value } else { $Version = "0.0.0-dev" }
}
if ($Version -notmatch '^[0-9A-Za-z.+-]+$') { throw "-Version is not a valid version: '$Version'" }

# Commit and date: only inside a git repo. The date is the commit's, so the same commit always builds the same binary.
$commit = ""
$date = ""
$prevEAP = $ErrorActionPreference
$ErrorActionPreference = "Continue"
try {
  $commit = (& git rev-parse --short HEAD 2>$null)
  if ($LASTEXITCODE -ne 0) { $commit = "" } else { $date = (& git log -1 --format=%cs 2>$null) }
} catch { $commit = "" } finally { $ErrorActionPreference = $prevEAP }
if (-not $date) { $date = Get-Date -Format "yyyy-MM-dd" }

$pkg = "github.com/ShizukaJiku/gitsi/internal/version"
$ld = "-X $pkg.Version=$Version -X $pkg.Date=$date"
if ($commit) { $ld += " -X $pkg.Commit=$commit" }

function Build-Gitsi {
  param([string]$OS, [string]$Arch, [string]$Out)
  $prevOS, $prevArch, $prevCgo = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
  try {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $OS, $Arch, "0"
    & $go build -trimpath -ldflags $ld -o $Out .\cmd\gitsi
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($OS/$Arch)" }
  } finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $prevOS, $prevArch, $prevCgo
  }
}

function Write-TarGzip {
  param([string]$Stage, [string]$Archive, [string]$Binary)
  $file = [IO.File]::Create($Archive)
  try {
    $gzip = [IO.Compression.GZipStream]::new($file, [IO.Compression.CompressionLevel]::Optimal, $true)
    try {
      $tar = [System.Formats.Tar.TarWriter]::new($gzip, $true)
      try {
        foreach ($name in @($Binary, "README.md", "LICENSE")) {
          $entry = [System.Formats.Tar.PaxTarEntry]::new([System.Formats.Tar.TarEntryType]::RegularFile, $name)
          $entry.Mode = [IO.UnixFileMode]0x1a4 # 0644
          if ($name -eq $Binary) { $entry.Mode = [IO.UnixFileMode]0x1ed } # 0755
          $entry.DataStream = [IO.File]::OpenRead((Join-Path $Stage $name))
          try { $tar.WriteEntry($entry) } finally { $entry.DataStream.Dispose() }
        }
      } finally { $tar.Dispose() }
    } finally { $gzip.Dispose() }
  } finally { $file.Dispose() }
}

if ($Dist) {
  $output = (New-Item -ItemType Directory -Force -Path $DistDir).FullName
  $sums = @()
  foreach ($os in $Platform) {
    foreach ($arch in @("amd64", "arm64")) {
      $name = "gitsi-$Version-$os-$arch"
      $stage = (New-Item -ItemType Directory -Path (Join-Path ([IO.Path]::GetTempPath()) ("gitsi-release-" + [guid]::NewGuid()))).FullName
      try {
        $binary = "gitsi"
        if ($os -eq "windows") { $binary = "gitsi.exe" }
        Write-Host "== go build $os/$arch ($Version, $date, commit '$commit')"
        Build-Gitsi $os $arch (Join-Path $stage $binary)
        Copy-Item README.md, LICENSE $stage
        if ($os -eq "windows") {
          $archive = "$name.zip"
          Compress-Archive -Path (Join-Path $stage "*") -DestinationPath (Join-Path $output $archive) -Force
        } else {
          $archive = "$name.tar.gz"
          Write-TarGzip $stage (Join-Path $output $archive) $binary
        }
        $hash = (Get-FileHash (Join-Path $output $archive) -Algorithm SHA256).Hash.ToLowerInvariant()
        $sums += "$hash  $archive"
        Write-Host "Packaged: $archive  $hash"
      } finally {
        Remove-Item -LiteralPath (Join-Path $stage $binary), (Join-Path $stage "README.md"), (Join-Path $stage "LICENSE") -ErrorAction SilentlyContinue
        Remove-Item -LiteralPath $stage
      }
    }
  }
  [IO.File]::WriteAllText((Join-Path $output "SHA256SUMS.txt"), (($sums -join "`n") + "`n"))
  Copy-Item scripts\install.ps1, scripts\install.sh $output # they read SHA256SUMS.txt and the archives' names from the release
  return
}

New-Item -ItemType Directory -Force bin | Out-Null
Write-Host "== go build ($Version, $date, commit '$commit')"
$arch = (& $go env GOARCH)
Build-Gitsi "windows" $arch "bin\gitsi.exe"

$hash = (Get-FileHash bin\gitsi.exe -Algorithm SHA256).Hash
Write-Host ("Built:     bin\gitsi.exe  " + (& .\bin\gitsi.exe version))
Write-Host ("Size:      {0:N2} MB" -f ((Get-Item bin\gitsi.exe).Length / 1MB))
Write-Host "SHA256:    $hash"

if ($Publish) {
  Write-Host "== gitsi update -publish"
  & .\bin\gitsi.exe update -publish
  if ($LASTEXITCODE -ne 0) { throw "update -publish failed (it runs on the HUB, after 'gitsi setup hub')" }
  Write-Host "On the edge: gitsi update"
}
