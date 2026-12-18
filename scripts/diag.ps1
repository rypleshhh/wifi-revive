param(
    [ValidateSet('snapshot', 'test-renew')]
    [string]$Mode = 'snapshot',
    [switch]$Release,
    [int]$Retries = 3,
    [int]$RetryDelaySec = 2
)

$ErrorActionPreference = 'Continue'

$repoRoot = Split-Path -Parent $PSScriptRoot
$dataDir = Join-Path $repoRoot '.data'
if (-not (Test-Path -LiteralPath $dataDir)) {
    New-Item -ItemType Directory -Path $dataDir -Force | Out-Null
}

$timestamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$logFile = Join-Path $dataDir ("diag-{0}-{1}.txt" -f $timestamp, $Mode)
Set-Content -LiteralPath $logFile -Value '' -Encoding UTF8

function Write-Log {
    param([string]$Message = '')
    Write-Output $Message
    Add-Content -LiteralPath $logFile -Value $Message -Encoding UTF8
}

function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-WifiAdapter {
    $adapters = Get-NetAdapter -ErrorAction SilentlyContinue | Where-Object {
        $_.HardwareInterface -eq $true -and (
            $_.PhysicalMediaType -eq 'Native 802.11' -or
            $_.MediaType -eq 'Native 802.11' -or
            $_.InterfaceDescription -match 'Wi-?Fi|Wireless|802\.11'
        )
    }
    return ($adapters | Sort-Object -Property @{ Expression = { $_.Status -eq 'Up' }; Descending = $true } | Select-Object -First 1)
}

function Get-WifiConfig {
    param([int]$InterfaceIndex)
    return Get-CimInstance -ClassName Win32_NetworkAdapterConfiguration -Filter ("InterfaceIndex={0}" -f $InterfaceIndex) -ErrorAction SilentlyContinue
}

function Get-PrimaryIPv4 {
    param([string[]]$Addresses)
    if (-not $Addresses) {
        return $null
    }
    foreach ($addr in $Addresses) {
        if ($addr -match '^\d{1,3}(\.\d{1,3}){3}$') {
            return $addr
        }
    }
    return $null
}

function Test-GatewayHealth {
    param([object]$Config)
    $ipv4 = Get-PrimaryIPv4 -Addresses $Config.IPAddress
    $gw = Get-PrimaryIPv4 -Addresses $Config.DefaultIPGateway
    if (-not $ipv4 -or $ipv4 -like '169.254.*' -or -not $gw) {
        return [pscustomobject]@{
            Healthy = $false
            IPv4 = $ipv4
            Gateway = $gw
            PingMs = $null
        }
    }

    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $ok = Test-Connection -ComputerName $gw -Count 1 -Quiet -ErrorAction SilentlyContinue
    $sw.Stop()

    return [pscustomobject]@{
        Healthy = [bool]$ok
        IPv4 = $ipv4
        Gateway = $gw
        PingMs = $sw.ElapsedMilliseconds
    }
}

function Write-Snapshot {
    param(
        [string]$Label,
        [object]$WifiAdapter
    )

    $nowStr = Get-Date -Format 'yyyy-MM-dd HH:mm:ss'
    Write-Log ("=== {0} ({1}) ===" -f $Label, $nowStr)

    if (-not $WifiAdapter) {
        Write-Log "ERROR: Physical Wi-Fi adapter not found."
        return
    }

    Write-Log ("Adapter: Name='{0}' | Index={1} | Status={2} | Mac={3}" -f $WifiAdapter.Name, $WifiAdapter.InterfaceIndex, $WifiAdapter.Status, $WifiAdapter.MacAddress)

    # netsh wlan show interfaces
    Write-Log "--- WLAN Interface (netsh) ---"
    $wlanLines = & netsh wlan show interfaces 2>&1
    $wantedKeys = @('Name', 'State', 'SSID', 'AP BSSID', 'Band', 'Channel', 'Radio type', 'Authentication', 'Signal', 'Rssi', 'Physical address')
    foreach ($line in $wlanLines) {
        $text = [string]$line
        foreach ($key in $wantedKeys) {
            if ($text -match ("^\s*{0}\s*:\s*(.+)$" -f [regex]::Escape($key))) {
                Write-Log ("  {0}: {1}" -f $key, $Matches[1].Trim())
                break
            }
        }
    }

    # CIM config
    Write-Log "--- IP / DHCP Config (CIM) ---"
    $cfg = Get-WifiConfig -InterfaceIndex $WifiAdapter.InterfaceIndex
    if (-not $cfg) {
        Write-Log "  Win32_NetworkAdapterConfiguration not available."
        return
    }

    $ipv4 = Get-PrimaryIPv4 -Addresses $cfg.IPAddress
    $isApipa = $false
    if ($ipv4 -and $ipv4 -like '169.254.*') {
        $isApipa = $true
    }
    $gw = Get-PrimaryIPv4 -Addresses $cfg.DefaultIPGateway

    Write-Log ("  Description: {0}" -f $cfg.Description)
    Write-Log ("  MACAddress: {0}" -f $cfg.MACAddress)
    Write-Log ("  DHCPEnabled: {0}" -f $cfg.DHCPEnabled)
    Write-Log ("  DHCPServer: {0}" -f $cfg.DHCPServer)
    if ($cfg.IPAddress) {
        Write-Log ("  IPAddress: {0}" -f ($cfg.IPAddress -join ', '))
    } else {
        Write-Log "  IPAddress: <none>"
    }
    Write-Log ("  PrimaryIPv4: {0} | IsAPIPA: {1}" -f $(if ($ipv4) { $ipv4 } else { '<none>' }), $isApipa)
    if ($cfg.IPSubnet) {
        Write-Log ("  IPSubnet: {0}" -f ($cfg.IPSubnet -join ', '))
    }
    if ($cfg.DefaultIPGateway) {
        Write-Log ("  DefaultIPGateway: {0}" -f ($cfg.DefaultIPGateway -join ', '))
    } else {
        Write-Log "  DefaultIPGateway: <none>"
    }
    if ($cfg.DNSServerSearchOrder) {
        Write-Log ("  DNSServerSearchOrder: {0}" -f ($cfg.DNSServerSearchOrder -join ', '))
    } else {
        Write-Log "  DNSServerSearchOrder: <none>"
    }
    Write-Log ("  DHCPLeaseObtained: {0}" -f $cfg.DHCPLeaseObtained)
    Write-Log ("  DHCPLeaseExpires: {0}" -f $cfg.DHCPLeaseExpires)
    if ($cfg.DHCPLeaseObtained -and $cfg.DHCPLeaseExpires) {
        $dur = [int]($cfg.DHCPLeaseExpires - $cfg.DHCPLeaseObtained).TotalSeconds
        Write-Log ("  LeaseDurationSec: {0}" -f $dur)
    }

    # Gateway check
    Write-Log "--- Gateway Check ---"
    if ($gw) {
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        $pingOk = Test-Connection -ComputerName $gw -Count 1 -Quiet -ErrorAction SilentlyContinue
        $sw.Stop()
        Write-Log ("  Ping {0}: Success={1} | DurationMs={2}" -f $gw, [bool]$pingOk, $sw.ElapsedMilliseconds)

        $neighbor = Get-NetNeighbor -InterfaceIndex $WifiAdapter.InterfaceIndex -IPAddress $gw -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($neighbor) {
            Write-Log ("  Neighbor {0}: LinkLayerAddress={1} | State={2}" -f $gw, $neighbor.LinkLayerAddress, $neighbor.State)
        } else {
            Write-Log ("  Neighbor {0}: <not in ARP cache>" -f $gw)
        }
    } else {
        Write-Log "  Gateway not assigned, skipping ping and ARP check."
    }

    # DNS and HTTP probe
    Write-Log "--- DNS & HTTP Probe ---"
    if ($ipv4 -and -not $isApipa) {
        $firstDns = $null
        if ($cfg.DNSServerSearchOrder -and $cfg.DNSServerSearchOrder.Count -gt 0) {
            $firstDns = $cfg.DNSServerSearchOrder[0]
        }
        if ($firstDns) {
            try {
                $dnsRes = Resolve-DnsName -Name 'www.msftconnecttest.com' -Server $firstDns -DnsOnly -QuickTimeout -ErrorAction Stop
                $ips = ($dnsRes | Where-Object { $_.IPAddress } | Select-Object -ExpandProperty IPAddress) -join ', '
                Write-Log ("  DNS ({0}): Resolved={1}" -f $firstDns, $ips)
            } catch {
                Write-Log ("  DNS ({0}): Error={1}" -f $firstDns, $_.Exception.Message)
            }
        } else {
            Write-Log "  DNS: No server configured on Wi-Fi adapter."
        }

        try {
            $resp = Invoke-WebRequest -Uri 'http://www.msftconnecttest.com/connecttest.txt' -UseBasicParsing -TimeoutSec 3 -ErrorAction Stop
            $bodyText = [string]$resp.Content
            if ($bodyText.Length -gt 40) {
                $bodyText = $bodyText.Substring(0, 40)
            }
            $bodyText = $bodyText -replace '[\r\n]+', ' '
            Write-Log ("  HTTP Probe: Status={0} | Body='{1}'" -f $resp.StatusCode, $bodyText)
        } catch {
            Write-Log ("  HTTP Probe: Error={0}" -f $_.Exception.Message)
        }
    } else {
        Write-Log "  Skipping DNS & HTTP probe (no valid non-APIPA IPv4)."
    }

    # DHCP-Client/Admin events
    Write-Log "--- DHCP Admin Events (last 10 for adapter) ---"
    $macHex = $WifiAdapter.MacAddress -replace '[-:]', ''
    $events = Get-WinEvent -LogName 'Microsoft-Windows-Dhcp-Client/Admin' -MaxEvents 200 -ErrorAction SilentlyContinue |
        Where-Object { $_.Message -match $macHex } |
        Select-Object -First 10
    if ($events) {
        foreach ($ev in $events) {
            $msgOneLine = ($ev.Message -replace '\r?\n', ' ').Trim()
            Write-Log ("  {0} | ID={1} | {2} | {3}" -f $ev.TimeCreated.ToString('HH:mm:ss'), $ev.Id, $ev.LevelDisplayName, $msgOneLine)
        }
    } else {
        Write-Log "  No matching DHCP Admin events found."
    }
}

# --- Main ---
$isAdmin = Test-IsAdmin
Write-Log ("Mode: {0} | IsAdmin: {1} | LogFile: {2}" -f $Mode, $isAdmin, $logFile)

$vpnAdapters = Get-NetAdapter -ErrorAction SilentlyContinue | Where-Object {
    $_.Status -eq 'Up' -and (
        $_.Name -match 'tun|tap|wg|vpn|warp' -or
        $_.InterfaceDescription -match 'tun|tap|wireguard|openvpn|wintun|vpn'
    )
}
if ($vpnAdapters) {
    foreach ($vpn in $vpnAdapters) {
        Write-Log ("WARNING: Active VPN/TUN adapter detected: Name='{0}' | Description='{1}'" -f $vpn.Name, $vpn.InterfaceDescription)
    }
}

$wifi = Get-WifiAdapter

if ($Mode -eq 'snapshot') {
    Write-Snapshot -Label 'SNAPSHOT' -WifiAdapter $wifi
} elseif ($Mode -eq 'test-renew') {
    Write-Snapshot -Label 'BEFORE' -WifiAdapter $wifi

    if (-not $wifi) {
        Write-Log "Cannot run test-renew without Wi-Fi adapter."
        exit 1
    }

    $adapterName = $wifi.Name
    Write-Log ("=== TEST-RENEW on '{0}' (Release={1}, Retries={2}, DelaySec={3}) ===" -f $adapterName, [bool]$Release, $Retries, $RetryDelaySec)

    if ($Release) {
        $swRel = [System.Diagnostics.Stopwatch]::StartNew()
        $relOut = & ipconfig /release $adapterName 2>&1
        $relExit = $LASTEXITCODE
        $swRel.Stop()
        $relClean = ($relOut | ForEach-Object { [string]$_ } | Where-Object { $_.Trim() -ne '' }) -join ' | '
        Write-Log ("Release: DurationMs={0} | ExitCode={1} | Output={2}" -f $swRel.ElapsedMilliseconds, $relExit, $relClean)
    }

    $succeeded = $false
    for ($i = 1; $i -le $Retries; $i++) {
        $swRen = [System.Diagnostics.Stopwatch]::StartNew()
        $renOut = & ipconfig /renew $adapterName 2>&1
        $renExit = $LASTEXITCODE
        $swRen.Stop()
        $renClean = ($renOut | ForEach-Object { [string]$_ } | Where-Object { $_.Trim() -ne '' }) -join ' | '
        Write-Log ("Attempt {0}/{1}: DurationMs={2} | ExitCode={3} | Output={4}" -f $i, $Retries, $swRen.ElapsedMilliseconds, $renExit, $renClean)

        $cfgAfter = Get-WifiConfig -InterfaceIndex $wifi.InterfaceIndex
        $health = Test-GatewayHealth -Config $cfgAfter
        Write-Log ("  Check: Healthy={0} | IPv4={1} | Gateway={2} | PingMs={3}" -f $health.Healthy, $health.IPv4, $health.Gateway, $health.PingMs)

        if ($health.Healthy) {
            Write-Log ("Renew succeeded on attempt {0}." -f $i)
            $succeeded = $true
            break
        }

        if ($i -lt $Retries) {
            Start-Sleep -Seconds $RetryDelaySec
        }
    }

    if (-not $succeeded) {
        Write-Log "Renew did not reach healthy state within configured retries."
    }

    Write-Snapshot -Label 'AFTER' -WifiAdapter $wifi
}

Write-Log ("Saved diagnostic log to: {0}" -f $logFile)
