package core

import (
	"context"
	"strings"
)

// Driver абстрагирует платформенно-зависимые операции над Wi-Fi и DHCP.
type Driver interface {
	Snapshot(ctx context.Context) (WifiSnapshot, error)
	HasProfile(ctx context.Context, ssid string) (bool, error)
	ListProfiles(ctx context.Context) ([]string, error)
	ScanBSSIDs(ctx context.Context, ssid string) ([]BSSIDInfo, error)
	Connect(ctx context.Context, ssid string, preferredBSSID string) error
	Disconnect(ctx context.Context) error
	RenewDHCP(ctx context.Context, adapterName string) error
	ReleaseDHCP(ctx context.Context, adapterName string) error
	Probe(ctx context.Context, snap WifiSnapshot) ProbeResult
}

// IsTargetSSID проверяет, входит ли ssid в список целевых сетей.
func IsTargetSSID(ssid string, targets []string) bool {
	trimmed := strings.TrimSpace(ssid)
	if trimmed == "" {
		return false
	}
	for _, target := range targets {
		if strings.TrimSpace(target) == trimmed {
			return true
		}
	}
	return false
}
