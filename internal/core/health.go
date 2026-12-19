package core

import (
	"context"
	"net/netip"
	"strings"
	"time"
)

type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateOtherNetwork State = "other_network"
	StateHealthy      State = "healthy"
	StateVPNWarning   State = "vpn_warning"
	StateUnhealthy    State = "unhealthy"
	StateFixing       State = "fixing"
	StateWaitingSlot  State = "waiting_slot"
)

type LinkState string

const (
	LinkDisconnected LinkState = "disconnected"
	LinkConnecting   LinkState = "connecting"
	LinkConnected    LinkState = "connected"
)

type WifiSnapshot struct {
	AdapterName    string        `json:"adapter_name"`
	LinkState      LinkState     `json:"link_state"`
	SSID           string        `json:"ssid"`
	BSSID          string        `json:"bssid"`
	Signal         int           `json:"signal"`
	IPv4           netip.Addr    `json:"ipv4"`
	Gateway        netip.Addr    `json:"gateway"`
	DNS            []netip.Addr  `json:"dns"`
	LeaseRemaining time.Duration `json:"lease_remaining"`
	VPNActive      bool          `json:"vpn_active"`
	VPNName        string        `json:"vpn_name"`
}

type ProbeResult struct {
	GatewayARP bool `json:"gateway_arp"`
	WifiDNS    bool `json:"wifi_dns"`
	ExternalOK bool `json:"external_ok"`
}

type Status struct {
	State      State        `json:"state"`
	Message    string       `json:"message"`
	Phase      string       `json:"phase"`
	Attempt    int          `json:"attempt"`
	TargetSSID string       `json:"target_ssid"`
	Snapshot   WifiSnapshot `json:"snapshot"`
	UpdatedAt  time.Time    `json:"updated_at"`
}

type LogEntry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

type Driver interface {
	Snapshot(ctx context.Context) (WifiSnapshot, error)
	ListProfiles(ctx context.Context) ([]string, error)
	Connect(ctx context.Context, ssid string) error
	Disconnect(ctx context.Context) error
	RenewDHCP(ctx context.Context, adapterName string) error
	ReleaseDHCP(ctx context.Context, adapterName string) error
	Probe(ctx context.Context, snap WifiSnapshot) ProbeResult
}

func IsTargetSSID(ssid string, targets []string) bool {
	trimmed := strings.TrimSpace(ssid)
	if trimmed == "" {
		return false
	}
	for _, t := range targets {
		if strings.TrimSpace(t) == trimmed {
			return true
		}
	}
	return false
}

func NeedsProbe(snap WifiSnapshot) bool {
	return snap.LinkState == LinkConnected &&
		snap.IPv4.IsValid() &&
		!snap.IPv4.IsLinkLocalUnicast() &&
		snap.Gateway.IsValid()
}

func IsHealthyState(s State) bool {
	return s == StateHealthy || s == StateVPNWarning
}

func EvaluateHealth(snap WifiSnapshot, probe ProbeResult, targets []string) (State, string) {
	switch snap.LinkState {
	case LinkDisconnected:
		return StateDisconnected, "Wi-Fi не подключён"

	case LinkConnecting:
		if snap.SSID != "" && len(targets) > 0 && !IsTargetSSID(snap.SSID, targets) {
			return StateOtherNetwork, "Подключение к другой сети"
		}
		return StateConnecting, "Подключение к Wi-Fi / 802.1X..."

	case LinkConnected:
		if len(targets) > 0 && !IsTargetSSID(snap.SSID, targets) {
			return StateOtherNetwork, "Подключено к другой сети: " + snap.SSID
		}
		if !snap.IPv4.IsValid() {
			return StateUnhealthy, "Нет IPv4-адреса (ожидание DHCP)"
		}
		if snap.IPv4.IsLinkLocalUnicast() {
			return StateUnhealthy, "Автоадрес 169.254.x.x (DHCP не ответил)"
		}
		if !snap.Gateway.IsValid() {
			return StateUnhealthy, "Не получен шлюз по умолчанию"
		}
		if snap.VPNActive {
			if !probe.GatewayARP {
				return StateUnhealthy, "Шлюз Wi-Fi не отвечает по ARP"
			}
			if !probe.ExternalOK {
				return StateVPNWarning, "Wi-Fi работает, но внешний трафик не идёт — проверь VPN"
			}
			return StateHealthy, "Интернет работает (VPN активен)"
		}
		// Шлюз может дропать ICMP (MikroTik), поэтому смотрим на ARP и DNS.
		if !probe.GatewayARP && !probe.WifiDNS {
			return StateUnhealthy, "Шлюз и DNS Wi-Fi не отвечают"
		}
		if !probe.WifiDNS && !probe.ExternalOK {
			return StateUnhealthy, "DNS Wi-Fi не отвечает"
		}
		return StateHealthy, "Интернет работает"

	default:
		return StateDisconnected, "Wi-Fi не подключён"
	}
}
