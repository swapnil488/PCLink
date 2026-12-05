# PC Link - one-time Windows setup (run as Administrator; setup_windows.bat does that for you)
#  1. Opens the firewall for PC Link on private networks
#  2. Offers to mark your Wi-Fi as a Private network
#  3. Turns on Wake-on-LAN (magic packet) on your network adapters
#  4. Optionally turns off Fast Startup (needed to wake the PC from a full shutdown)

$ErrorActionPreference = 'Continue'
Write-Host ""
Write-Host "PC Link setup" -ForegroundColor Cyan
Write-Host "-------------"

# 1. Firewall --------------------------------------------------------------
Write-Host "`n[1/4] Firewall rules" -ForegroundColor Yellow
Remove-NetFirewallRule -DisplayName 'PC Link (TCP 47821)' -ErrorAction SilentlyContinue
Remove-NetFirewallRule -DisplayName 'PC Link discovery (UDP 47820)' -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName 'PC Link (TCP 47821)' -Direction Inbound -Protocol TCP `
    -LocalPort 47821 -Action Allow -Profile Private,Domain | Out-Null
New-NetFirewallRule -DisplayName 'PC Link discovery (UDP 47820)' -Direction Inbound -Protocol UDP `
    -LocalPort 47820 -Action Allow -Profile Private,Domain | Out-Null
Write-Host "  Allowed TCP 47821 and UDP 47820 on Private networks."

# 2. Network profile -------------------------------------------------------
Write-Host "`n[2/4] Network profile" -ForegroundColor Yellow
foreach ($conn in Get-NetConnectionProfile) {
    if ($conn.NetworkCategory -eq 'Public') {
        Write-Host "  '$($conn.Name)' is a Public network, so PC Link is blocked on it." -ForegroundColor Red
        $answer = Read-Host "  Is this your home network? Mark it Private? (y/n)"
        if ($answer -match '^[Yy]') {
            Set-NetConnectionProfile -InterfaceIndex $conn.InterfaceIndex -NetworkCategory Private
            Write-Host "  Marked Private."
        }
    } else {
        Write-Host "  '$($conn.Name)' is $($conn.NetworkCategory) - OK."
    }
}

# 3. Wake-on-LAN -----------------------------------------------------------
Write-Host "`n[3/4] Wake-on-LAN" -ForegroundColor Yellow
$wakeable = @(powercfg /devicequery wake_programmable)
foreach ($adapter in Get-NetAdapter -Physical) {
    $name = $adapter.Name
    Write-Host "  $name ($($adapter.InterfaceDescription)) - MAC $($adapter.MacAddress)"
    try {
        Set-NetAdapterPowerManagement -Name $name -WakeOnMagicPacket Enabled -ErrorAction Stop
        Write-Host "    Wake on magic packet: enabled"
    } catch {
        Write-Host "    Wake on magic packet: not supported by this adapter/driver" -ForegroundColor DarkYellow
    }
    $props = Get-NetAdapterAdvancedProperty -Name $name -ErrorAction SilentlyContinue |
        Where-Object { $_.DisplayName -match 'Wake on Magic Packet|Shutdown Wake.?On.?Lan|Wake from shutdown|WOL & Shutdown Link Speed' }
    foreach ($p in $props) {
        foreach ($value in @('Enabled', 'On')) {
            try {
                Set-NetAdapterAdvancedProperty -Name $name -DisplayName $p.DisplayName -DisplayValue $value -ErrorAction Stop
                Write-Host "    $($p.DisplayName): $value"
                break
            } catch { }
        }
    }
    $desc = $adapter.InterfaceDescription
    if ($wakeable -contains $desc) {
        powercfg /deviceenablewake "$desc" | Out-Null
        Write-Host "    Allowed to wake the computer"
    }
}

# 4. Fast Startup ----------------------------------------------------------
Write-Host "`n[4/4] Fast Startup" -ForegroundColor Yellow
Write-Host "  Waking from SLEEP works without this. Waking from a full SHUT DOWN over the"
Write-Host "  network also needs Fast Startup off and 'Wake on LAN' enabled in the BIOS."
$answer = Read-Host "  Turn Fast Startup off? (y/n)"
if ($answer -match '^[Yy]') {
    reg add "HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Power" /v HiberbootEnabled /t REG_DWORD /d 0 /f | Out-Null
    Write-Host "  Fast Startup turned off."
}

Write-Host "`nSleep states this PC supports:" -ForegroundColor Cyan
powercfg /a

Write-Host "`nDone. Start PC Link (PCLink.exe) if it isn't running yet." -ForegroundColor Green
Read-Host "Press Enter to close"
