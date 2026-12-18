package core

// NeedsProbe проверяет, имеет ли смысл запускать сетевые пробы поверх текущего снимка.
func NeedsProbe(snap WifiSnapshot) bool {
	return snap.LinkState == LinkConnected &&
		snap.IPv4.IsValid() &&
		!snap.IPv4.IsLinkLocalUnicast() &&
		snap.Gateway.IsValid()
}

// IsHealthyState возвращает true для состояний, при которых Wi-Fi функционирует.
func IsHealthyState(state State) bool {
	return state == StateHealthy || state == StateHealthyVPNWarning
}

// EvaluateHealth вычисляет состояние сети и конкретную причину отказа без побочных эффектов.
func EvaluateHealth(snap WifiSnapshot, probe ProbeResult, targetSSIDs []string) (State, UnhealthyReason, string) {
	switch snap.LinkState {
	case LinkDisconnected:
		return StateDisconnected, ReasonNotConnected, "Wi-Fi не подключён"

	case LinkConnecting:
		if snap.SSID != "" && len(targetSSIDs) > 0 && !IsTargetSSID(snap.SSID, targetSSIDs) {
			return StateOtherNetwork, ReasonNone, "Подключение к другой сети"
		}
		return StateConnecting, ReasonAuthStuck, "Подключение к Wi-Fi / 802.1X..."

	case LinkConnected:
		if len(targetSSIDs) > 0 && !IsTargetSSID(snap.SSID, targetSSIDs) {
			return StateOtherNetwork, ReasonNone, "Подключено к другой сети: " + snap.SSID
		}
		if !snap.IPv4.IsValid() {
			return StateUnhealthy, ReasonNoIP, "Нет IPv4-адреса (ожидание DHCP)"
		}
		if snap.IPv4.IsLinkLocalUnicast() {
			return StateUnhealthy, ReasonAPIPA, "Автоадрес 169.254.x.x (DHCP не ответил)"
		}
		if !snap.Gateway.IsValid() {
			return StateUnhealthy, ReasonNoGateway, "Не получен шлюз по умолчанию"
		}

		if snap.VPNActive {
			if !probe.GatewayARP {
				return StateUnhealthy, ReasonGatewayUnreachable, "Шлюз Wi-Fi не отвечает по ARP"
			}
			if !probe.ExternalOK {
				return StateHealthyVPNWarning, ReasonNone, "Wi-Fi работает, но внешний трафик не идёт — проверь VPN"
			}
			return StateHealthy, ReasonNone, "Интернет работает (VPN активен)"
		}

		// Шлюз может дропать ICMP (как MikroTik), поэтому ориентируемся на ARP и DNS.
		if !probe.GatewayARP && !probe.WifiDNS {
			return StateUnhealthy, ReasonGatewayUnreachable, "Шлюз и DNS Wi-Fi не отвечают"
		}
		if !probe.WifiDNS && !probe.ExternalOK {
			return StateUnhealthy, ReasonDNSFailed, "DNS Wi-Fi не отвечает"
		}
		return StateHealthy, ReasonNone, "Интернет работает"

	default:
		return StateDisconnected, ReasonNotConnected, "Wi-Fi не подключён"
	}
}
