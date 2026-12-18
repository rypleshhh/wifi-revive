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
		name       string
		snap       WifiSnapshot
		probe      ProbeResult
		wantState  State
		wantReason UnhealthyReason
	}{
		{
			name:       "disconnected",
			snap:       WifiSnapshot{LinkState: LinkDisconnected},
			wantState:  StateDisconnected,
			wantReason: ReasonNotConnected,
		},
		{
			name:       "connecting to target",
			snap:       WifiSnapshot{LinkState: LinkConnecting, SSID: "HSE.Student"},
			wantState:  StateConnecting,
			wantReason: ReasonAuthStuck,
		},
		{
			name:       "connecting to other network",
			snap:       WifiSnapshot{LinkState: LinkConnecting, SSID: "rup-asus"},
			wantState:  StateOtherNetwork,
			wantReason: ReasonNone,
		},
		{
			name:       "connected to other network",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "rup-asus", IPv4: validIP, Gateway: gw},
			wantState:  StateOtherNetwork,
			wantReason: ReasonNone,
		},
		{
			name:       "no ipv4",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student"},
			wantState:  StateUnhealthy,
			wantReason: ReasonNoIP,
		},
		{
			name:       "apipa address",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: apipaIP, Gateway: gw},
			wantState:  StateUnhealthy,
			wantReason: ReasonAPIPA,
		},
		{
			name:       "no gateway",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP},
			wantState:  StateUnhealthy,
			wantReason: ReasonNoGateway,
		},
		{
			name:       "mikrotik icmp drop but arp and dns ok",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw},
			probe:      ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true},
			wantState:  StateHealthy,
			wantReason: ReasonNone,
		},
		{
			name:       "vpn active with arp ok and external fail",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw, VPNActive: true, VPNName: "happ-tun"},
			probe:      ProbeResult{GatewayARP: true, WifiDNS: false, ExternalOK: false},
			wantState:  StateHealthyVPNWarning,
			wantReason: ReasonNone,
		},
		{
			name:       "vpn active with arp fail",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw, VPNActive: true, VPNName: "happ-tun"},
			probe:      ProbeResult{GatewayARP: false, WifiDNS: false, ExternalOK: false},
			wantState:  StateUnhealthy,
			wantReason: ReasonGatewayUnreachable,
		},
		{
			name:       "vpn active all ok",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw, VPNActive: true},
			probe:      ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true},
			wantState:  StateHealthy,
			wantReason: ReasonNone,
		},
		{
			name:       "no vpn dns and external fail",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw},
			probe:      ProbeResult{GatewayARP: true, WifiDNS: false, ExternalOK: false},
			wantState:  StateUnhealthy,
			wantReason: ReasonDNSFailed,
		},
		{
			name:       "no vpn arp and dns fail",
			snap:       WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: validIP, Gateway: gw},
			probe:      ProbeResult{GatewayARP: false, WifiDNS: false, ExternalOK: false},
			wantState:  StateUnhealthy,
			wantReason: ReasonGatewayUnreachable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotState, gotReason, gotMsg := EvaluateHealth(tc.snap, tc.probe, targets)
			if gotState != tc.wantState {
				t.Fatalf("state = %q, want %q (msg=%q)", gotState, tc.wantState, gotMsg)
			}
			if gotReason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", gotReason, tc.wantReason)
			}
			if gotMsg == "" {
				t.Fatal("message must not be empty")
			}
		})
	}
}
