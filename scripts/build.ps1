param(
    [switch]$SkipTests,
    [string]$Version = "0.1.0",
    [string]$OutPath = "dist\wifi-revive.exe"
)

$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
Push-Location $repoRoot

$origCgo = $env:CGO_ENABLED
$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("wifi-revive-build-" + [System.Guid]::NewGuid().ToString("N"))
$icoPath = Join-Path $tmpDir "app.ico"
$sysoPath = Join-Path $repoRoot "cmd\wifi-revive-gui\resource_windows_amd64.syso"

try {
    if (-not $SkipTests) {
        go vet ./...
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

        go test -race ./...
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    }

    New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
    go run ./scripts/genicon -out $icoPath -size 128
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    $govi = Get-Command goversioninfo -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source -ErrorAction SilentlyContinue
    if (-not $govi) {
        $gopath = (go env GOPATH).Trim()
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        $candidate = Join-Path $gopath "bin\goversioninfo.exe"
        if (Test-Path $candidate) {
            $govi = $candidate
        }
    }

    if ($govi) {
        $verJsonPath = Join-Path $tmpDir "versioninfo.json"
        $verParts = $Version.Split(".")
        $vMaj = if ($verParts.Length -ge 1) { [int]$verParts[0] } else { 0 }
        $vMin = if ($verParts.Length -ge 2) { [int]$verParts[1] } else { 1 }
        $vPat = if ($verParts.Length -ge 3) { [int]$verParts[2] } else { 0 }
        $verJson = @{
            FixedFileInfo = @{
                FileVersion    = @{ Major = $vMaj; Minor = $vMin; Patch = $vPat; Build = 0 }
                ProductVersion = @{ Major = $vMaj; Minor = $vMin; Patch = $vPat; Build = 0 }
                FileFlagsMask  = "3f"
                FileFlags      = "00"
                FileOS         = "040004"
                FileType       = "01"
                FileSubType    = "00"
            }
            StringFileInfo = @{
                FileDescription  = "WiFi Revive"
                FileVersion      = "$Version.0"
                InternalName     = "wifi-revive"
                OriginalFilename = "wifi-revive.exe"
                ProductName      = "WiFi Revive"
                ProductVersion   = $Version
            }
            VarFileInfo = @{
                Translation = @{
                    LangID    = "0409"
                    CharsetID = "04B0"
                }
            }
            IconPath = $icoPath
        } | ConvertTo-Json -Depth 4
        [System.IO.File]::WriteAllText($verJsonPath, $verJson, [System.Text.UTF8Encoding]::new($false))

        & $govi -64 -o $sysoPath $verJsonPath
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    } else {
        Write-Warning "goversioninfo не найден — сборка без встроенной иконки и метаданных версии"
    }

    $outFull = if ([System.IO.Path]::IsPathRooted($OutPath)) { $OutPath } else { Join-Path $repoRoot $OutPath }
    $outDir = Split-Path -Parent $outFull
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null

    $env:CGO_ENABLED = "0"
    go build -tags desktop,production -trimpath -ldflags "-w -s -H windowsgui" -o $outFull ./cmd/wifi-revive-gui
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    $sizeMB = [Math]::Round((Get-Item $outFull).Length / 1MB, 2)
    Write-Output "Собрано: $outFull ($sizeMB MB)"
}
finally {
    if ($null -eq $origCgo) {
        Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
    } else {
        $env:CGO_ENABLED = $origCgo
    }
    if (Test-Path $sysoPath) {
        Remove-Item $sysoPath -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path $tmpDir) {
        Remove-Item $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
    Pop-Location
}
