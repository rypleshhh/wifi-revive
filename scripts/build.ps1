param(
    [switch]$SkipTests,
    [string]$Version = "0.1.0",
    [string]$OutPath = "dist\wifi-revive.exe"
)

$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
Push-Location $repoRoot

$origCgo = $env:CGO_ENABLED
$goarch = (go env GOARCH).Trim()
if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($goarch)) {
    $goarch = "amd64"
}
$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("wifi-revive-build-" + [System.Guid]::NewGuid().ToString("N"))
$icoPath = Join-Path $tmpDir "app.ico"
$sysoPath = Join-Path $repoRoot "cmd\wifi-revive-gui\resource_windows_$goarch.syso"

try {
    if (-not $SkipTests) {
        go vet ./...
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

        go test -race ./...
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    }

    New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
    go run ./scripts/genicon -out $icoPath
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
        if ($Version -notmatch '^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?') {
            throw "Некорректный формат версии: $Version (ожидается, например, 0.1.0 или v0.1.0)"
        }
        $vMaj = [int]$Matches[1]
        $vMin = if ($Matches[2]) { [int]$Matches[2] } else { 0 }
        $vPat = if ($Matches[3]) { [int]$Matches[3] } else { 0 }
        $verClean = "$vMaj.$vMin.$vPat"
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
                FileVersion      = "$verClean.0"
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

        $goviArgs = @()
        switch ($goarch) {
            "amd64" { $goviArgs += "-64" }
            "arm64" { $goviArgs += "-arm" }
        }
        $goviArgs += @("-o", $sysoPath, $verJsonPath)
        & $govi @goviArgs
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
