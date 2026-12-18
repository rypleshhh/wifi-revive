package core

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func TestEngineIgnoresDisconnectedOtherNetworkAndVPNWarning(t *testing.T) {
	tests := []struct {
		name      string
		snap      WifiSnapshot
		probe     ProbeResult
		wantState State
	}{
		{
			name:      "disconnected",
			snap:      WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkDisconnected},
			wantState: StateDisconnected,
		},
		{
			name: "other network",
			snap: WifiSnapshot{
				AdapterName: "Wi-Fi",
				LinkState:   LinkConnected,
				SSID:        "rup-asus",
				IPv4:        netip.MustParseAddr("192.168.1.15"),
				Gateway:     netip.MustParseAddr("192.168.1.1"),
			},
			wantState: StateOtherNetwork,
		},
		{
			name: "vpn warning on target network",
			snap: WifiSnapshot{
				AdapterName: "Wi-Fi",
				LinkState:   LinkConnected,
				SSID:        "HSE.Student",
				IPv4:        netip.MustParseAddr("10.255.103.214"),
				Gateway:     netip.MustParseAddr("10.255.100.1"),
				VPNActive:   true,
				VPNName:     "happ-tun",
			},
			probe:     ProbeResult{GatewayARP: true, ExternalOK: false},
			wantState: StateHealthyVPNWarning,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeClock()
			drv := newFakeDriver()
			drv.snap = tc.snap
			drv.probe = tc.probe

			eng := NewEngine(drv, DefaultConfig(), WithClock(clk.Now), WithSleeper(clk.Sleep))
			for i := 0; i < 4; i++ {
				eng.pollOnce(context.Background())
				clk.Advance(3 * time.Second)
			}

			if got := eng.Status().State; got != tc.wantState {
				t.Fatalf("state = %s, want %s", got, tc.wantState)
			}
			if len(drv.Calls()) != 0 {
				t.Fatalf("expected no auto-fix calls, got %v", drv.Calls())
			}
		})
	}
}

func TestEngineAutoFixAfterGraceAndRespectsCooldown(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
		IPv4:        netip.MustParseAddr("169.254.10.10"),
	}

	fixDone := make(chan struct{})
	var once sync.Once
	drv.onRenew = func(d *fakeDriver, adapter string) error {
		d.snap = healthySnap("aa:aa:aa:aa:aa:01")
		d.probe = ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true}
		once.Do(func() { close(fixDone) })
		return nil
	}

	cfg := DefaultConfig()
	cfg.GracePeriodSec = 3
	cfg.CooldownSec = 20

	eng := NewEngine(drv, cfg, WithClock(clk.Now), WithSleeper(clk.Sleep), WithConnectPollInterval(time.Millisecond))
	// Первый опрос фиксирует unhealthySince.
	eng.pollOnce(context.Background())
	if len(drv.Calls()) != 0 {
		t.Fatalf("should wait GracePeriod before auto-fix, got calls %v", drv.Calls())
	}

	// Проходит GracePeriod -> запускается авто-фикс.
	clk.Advance(4 * time.Second)
	eng.pollOnce(context.Background())

	select {
	case <-fixDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for auto-fix")
	}

	// Ждём пока завершится горутина фикса и запишется cooldown.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if eng.Status().State == StateHealthy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if eng.Status().State != StateHealthy {
		t.Fatalf("state = %s, want %s", eng.Status().State, StateHealthy)
	}

	// Эмулируем моментальный рецидив до истечения Cooldown -> авто-фикс не должен стартовать.
	drv.mu.Lock()
	callsBefore := len(drv.calls)
	drv.snap.IPv4 = netip.MustParseAddr("169.254.10.11")
	drv.mu.Unlock()

	clk.Advance(5 * time.Second)
	eng.pollOnce(context.Background())
	time.Sleep(20 * time.Millisecond)

	if got := len(drv.Calls()); got != callsBefore {
		t.Fatalf("expected cooldown to block auto-fix, calls increased from %d to %d", callsBefore, got)
	}
	eng.Stop()
}

func TestEngineManualFixStartStopLifecycle(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
	}

	cfg := DefaultConfig()
	cfg.PollIntervalSec = 1
	cfg.FastAttempts = 1
	cfg.WaitSlotIntervalSec = 1

	eng := NewEngine(drv, cfg, WithClock(clk.Now), WithSleeper(func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(10 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}), WithConnectPollInterval(5*time.Millisecond))

	sub, unsub := eng.Subscribe()
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)

	if err := eng.TriggerManualFix(""); err != nil {
		t.Fatalf("TriggerManualFix error = %v", err)
	}

	// Дожидаемся хотя бы одного обновления статуса от подписчика.
	select {
	case <-sub:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subscriber update")
	}

	eng.StopFix()
	eng.Stop()
}
