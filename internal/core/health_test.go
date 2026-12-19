package core

import (
	"net/netip"
	"testing"
)

func TestEvaluateHealth(t *testing.T) {
	targets := []string{"HSE.Student"}
	validIP := netip.MustParseAddr("10.255.103.214")
	apipaIP := netip.MustParseAddr("169.254.12.34")
	gw := netip.MustParseAddr("10.255.100.1")

	tests := []struct {
		name string
		snap WifiSnapshot
		p    ProbeResult
		want State
	}{
		{"disconnected", WifiSnapshot{LinkState: LinkDisconnected}, ProbeResult{}, StateDisconnected},
		{"connecting target", WifiSnapshot{LinkState: LinkConnecting, SSID: "HSE.Student"}, ProbeResult{}, StateConnecting},
		{"connecting other", WifiSnapshot{LinkState: LinkConnecting, SSID: "rup-asus"}, ProbeResult{}, StateOtherNetwork},
		{"connected other", WifiSnapshot{LinkState: LinkConnected, SSID: "rup-asus", IPv4: validIP, Gateway: gw}, ProbeResult{}, StateOtherNetwork},
		{"no ipv4", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student"}, ProbeResult{}, StateUnhealthy},
		{"apipa", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: apipaIP, Gateway: gw}, ProbeResult{}, StateUnhealthy},
		{"no gateway", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP}, ProbeResult{}, StateUnhealthy},
		{"mikrotik icmp drop", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw}, ProbeResult{GatewayARP: true, WifiDNS: true}, StateHealthy},
		{"vpn warning", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw, VPNActive: true}, ProbeResult{GatewayARP: true}, StateVPNWarning},
		{"vpn arp fail", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw, VPNActive: true}, ProbeResult{}, StateUnhealthy},
		{"vpn ok", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw, VPNActive: true}, ProbeResult{GatewayARP: true, ExternalOK: true}, StateHealthy},
		{"no vpn dns fail", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw}, ProbeResult{GatewayARP: true}, StateUnhealthy},
		{"no vpn arp and dns fail", WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw}, ProbeResult{}, StateUnhealthy},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, msg := EvaluateHealth(tc.snap, tc.p, targets)
			if got != tc.want {
				t.Fatalf("state = %q, want %q (msg=%q)", got, tc.want, msg)
			}
			if msg == "" {
				t.Fatal("empty message")
			}
		})
	}
}
