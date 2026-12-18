package core

import (
	"net/netip"
	"time"
)

// State описывает текущее состояние Wi-Fi подключения и автомата восстановления.
type State string

const (
	StateDisconnected      State = "disconnected"
	StateConnecting        State = "connecting"
	StateOtherNetwork      State = "other_network"
	StateHealthy           State = "healthy"
	StateHealthyVPNWarning State = "healthy_vpn_warning"
	StateUnhealthy         State = "unhealthy"
	StateFixing            State = "fixing"
	StateWaitingSlot       State = "waiting_slot"
)

// LinkState описывает канальное состояние беспроводного адаптера.
type LinkState string

const (
	LinkDisconnected LinkState = "disconnected"
	LinkConnecting   LinkState = "connecting"
	LinkConnected    LinkState = "connected"
)

// UnhealthyReason уточняет конкретный этап отказа.
type UnhealthyReason string

const (
	ReasonNone               UnhealthyReason = ""
	ReasonNoProfile          UnhealthyReason = "no_profile"
	ReasonAuthStuck          UnhealthyReason = "auth_stuck"
	ReasonNotConnected       UnhealthyReason = "not_connected"
	ReasonNoIP               UnhealthyReason = "no_ip"
	ReasonAPIPA              UnhealthyReason = "apipa"
	ReasonNoGateway          UnhealthyReason = "no_gateway"
	ReasonGatewayUnreachable UnhealthyReason = "gateway_unreachable"
	ReasonDNSFailed          UnhealthyReason = "dns_failed"
)

// FixMode задаёт поведение при исчерпании быстрых попыток.
type FixMode string

const (
	FixModeAuto   FixMode = "auto"
	FixModeManual FixMode = "manual"
)

// BSSIDInfo хранит найденную точку доступа целевой сети.
type BSSIDInfo struct {
	BSSID   string `json:"bssid"`
	Signal  int    `json:"signal"`
	Channel int    `json:"channel"`
}

// WifiSnapshot содержит снимок состояния физического Wi-Fi адаптера и сети.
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

// ProbeResult отражает результаты активных проверок L2/L3 связности.
type ProbeResult struct {
	GatewayARP bool `json:"gateway_arp"`
	WifiDNS    bool `json:"wifi_dns"`
	ExternalOK bool `json:"external_ok"`
}

// Status представляет текущее состояние движка для UI и CLI.
type Status struct {
	State           State           `json:"state"`
	Reason          UnhealthyReason `json:"reason"`
	Message         string          `json:"message"`
	Phase           string          `json:"phase"`
	Attempt         int             `json:"attempt"`
	MaxFastAttempts int             `json:"max_fast_attempts"`
	TargetSSID      string          `json:"target_ssid"`
	Snapshot        WifiSnapshot    `json:"snapshot"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// LogEntry описывает одну запись кольцевого лога.
type LogEntry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}
