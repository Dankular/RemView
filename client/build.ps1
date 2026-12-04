# Builds the client and bundles the runtime binaries next to it in client\dist.
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
$dist = Join-Path $PSScriptRoot 'dist'
dotnet publish "$PSScriptRoot\RemViewClient" -c Release -r win-x64 --self-contained false -o $dist
if ($LASTEXITCODE) { throw "dotnet publish failed" }
$env:GOWORK = 'off'
Push-Location "$root\runtime"; go build -o "$dist\remview.exe" ./cmd/remview; Pop-Location
if ($LASTEXITCODE) { throw 'go build failed' }
$player = "$root\out\native-video\Release\remview-player.exe"
if (-not (Test-Path $player)) { throw "build the native player first: $player" }
Copy-Item $player $dist -Force
Write-Host "client ready: $dist\RemViewClient.exe"
