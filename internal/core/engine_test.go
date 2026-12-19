package core

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.Advance(d)
	return nil
}

type fakeDriver struct {
	mu         sync.Mutex
	profiles   []string
	snap       WifiSnapshot
	probe      ProbeResult
	calls      []string
	onSnapshot func(*fakeDriver)
	onConnect  func(*fakeDriver, string) error
	onRenew    func(*fakeDriver) error
}

func newFakeDriver() *fakeDriver {
	return &fakeDriver{
		profiles: []string{"HSE.Student"},
		snap:     WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkDisconnected},
	}
}

func (d *fakeDriver) Snapshot(context.Context) (WifiSnapshot, error) {
	d.mu.Lock()
	fn := d.onSnapshot
	d.mu.Unlock()
	if fn != nil {
		fn(d)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.snap, nil
}

func (d *fakeDriver) ListProfiles(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.profiles...), nil
}

func (d *fakeDriver) Connect(_ context.Context, ssid string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "connect")
	if d.onConnect != nil {
		return d.onConnect(d, ssid)
	}
	return nil
}

func (d *fakeDriver) Disconnect(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "disconnect")
	d.snap.LinkState = LinkDisconnected
	d.snap.SSID = ""
	d.snap.IPv4 = netip.Addr{}
	d.snap.Gateway = netip.Addr{}
	return nil
}

func (d *fakeDriver) RenewDHCP(context.Context, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "renew")
	if d.onRenew != nil {
		return d.onRenew(d)
	}
	return nil
}

func (d *fakeDriver) ReleaseDHCP(context.Context, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "release")
	d.snap.IPv4 = netip.Addr{}
	d.snap.Gateway = netip.Addr{}
	return nil
}

func (d *fakeDriver) Probe(context.Context, WifiSnapshot) ProbeResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.probe
}

func (d *fakeDriver) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

func newTestEngine(drv Driver, clk *fakeClock) *Engine {
	eng := NewEngine(drv, DefaultConfig())
	eng.now = clk.Now
	eng.sleep = clk.Sleep
	eng.connectPoll = 500 * time.Millisecond
	return eng
}

func healthySnap() WifiSnapshot {
	return WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		IPv4:        netip.MustParseAddr("10.255.103.214"),
		Gateway:     netip.MustParseAddr("10.255.100.1"),
	}
}

func TestEngineRunFixScenarios(t *testing.T) {
	t.Run("no profile aborts without connect", func(t *testing.T) {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.profiles = nil

		res := newTestEngine(drv, clk).RunFix(context.Background(), "HSE.Student", false)
		if res.State != StateUnhealthy || len(drv.Calls()) != 0 {
			t.Fatalf("got state=%s calls=%v", res.State, drv.Calls())
		}
	})

	t.Run("phase1 timeout disconnects then reconnects", func(t *testing.T) {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
		attempts := 0
		drv.onConnect = func(d *fakeDriver, ssid string) error {
			attempts++
			if attempts == 2 {
				d.snap = healthySnap()
			} else {
				d.snap.LinkState = LinkConnecting
				d.snap.SSID = ssid
			}
			return nil
		}

		eng := newTestEngine(drv, clk)
		eng.connectTimeout = time.Second
		eng.gracePeriod = time.Second
		res := eng.RunFix(context.Background(), "HSE.Student", false)
		if res.State != StateHealthy {
			t.Fatalf("state = %s, want healthy (%s)", res.State, res.Message)
		}
		if calls := drv.Calls(); len(calls) < 3 || calls[0] != "connect" || calls[1] != "disconnect" || calls[2] != "connect" {
			t.Fatalf("unexpected calls: %v", calls)
		}
	})

	t.Run("stop during link wait does not disconnect the current network", func(t *testing.T) {
		drv := newFakeDriver()
		eng := newTestEngine(drv, newFakeClock())
		drv.onConnect = func(d *fakeDriver, _ string) error {
			// Пока движок ждёт HSE.Student, Windows уже подключилась к другой сети.
			d.snap = healthySnap()
			d.snap.SSID = "Home"
			return nil
		}
		waiting := make(chan struct{})
		eng.sleep = func(ctx context.Context, _ time.Duration) error {
			close(waiting)
			<-ctx.Done()
			return ctx.Err()
		}
		if err := eng.TriggerManualFix("HSE.Student"); err != nil {
			t.Fatal(err)
		}
		defer eng.Stop()
		select {
		case <-waiting:
		case <-time.After(2 * time.Second):
			t.Fatal("did not enter link wait")
		}
		eng.StopFix()
		if calls := drv.Calls(); len(calls) != 1 || calls[0] != "connect" {
			t.Errorf("unexpected calls on cancellation: %v", calls)
		}
		for _, entry := range eng.Logs() {
			if strings.Contains(entry.Message, "таймаут 802.1X") {
				t.Errorf("cancellation reported as timeout: %s", entry.Message)
			}
		}
	})

	t.Run("phase2 apipa runs release then renew", func(t *testing.T) {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student", IPv4: netip.MustParseAddr("169.254.1.2")}
		drv.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
		drv.onRenew = func(d *fakeDriver) error {
			d.snap = healthySnap()
			return nil
		}

		res := newTestEngine(drv, clk).RunFix(context.Background(), "HSE.Student", false)
		if res.State != StateHealthy || len(drv.Calls()) != 2 || drv.Calls()[0] != "release" || drv.Calls()[1] != "renew" {
			t.Fatalf("state=%s calls=%v", res.State, drv.Calls())
		}
	})

	t.Run("phase2 valid ip tries quick renew first", func(t *testing.T) {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student", IPv4: netip.MustParseAddr("10.110.126.64"), Gateway: netip.MustParseAddr("10.110.126.1")}
		drv.onRenew = func(d *fakeDriver) error {
			d.snap = healthySnap()
			d.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
			return nil
		}

		res := newTestEngine(drv, clk).RunFix(context.Background(), "HSE.Student", false)
		if res.State != StateHealthy || len(drv.Calls()) != 1 || drv.Calls()[0] != "renew" {
			t.Fatalf("state=%s calls=%v", res.State, drv.Calls())
		}
	})

	t.Run("two dhcp fails escalate to disconnect and reconnect", func(t *testing.T) {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student"}
		drv.onConnect = func(d *fakeDriver, _ string) error {
			d.snap = healthySnap()
			d.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
			return nil
		}

		eng := newTestEngine(drv, clk)
		eng.gracePeriod = time.Second
		res := eng.RunFix(context.Background(), "HSE.Student", false)
		if res.State != StateHealthy {
			t.Fatalf("state=%s, want healthy", res.State)
		}
		calls := drv.Calls()
		hasDisconnect := false
		for _, c := range calls {
			if c == "disconnect" {
				hasDisconnect = true
				break
			}
		}
		if !hasDisconnect {
			t.Fatalf("expected disconnect escalation, calls=%v", calls)
		}
	})

	t.Run("auto stops at fastAttempts while manual waits for slot and cancels", func(t *testing.T) {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student"}

		eng := newTestEngine(drv, clk)
		eng.fastAttempts = 2
		eng.connectTimeout = time.Second
		eng.gracePeriod = time.Second
		if res := eng.RunFix(context.Background(), "HSE.Student", false); res.State != StateUnhealthy {
			t.Fatalf("auto mode got %s, want unhealthy", res.State)
		}

		renewCount := 0
		drv.onConnect = func(d *fakeDriver, ssid string) error {
			d.snap.LinkState = LinkConnected
			d.snap.SSID = ssid
			return nil
		}
		drv.onRenew = func(d *fakeDriver) error {
			renewCount++
			if renewCount >= 4 {
				d.snap = healthySnap()
				d.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
			}
			return nil
		}
		if res := eng.RunFix(context.Background(), "HSE.Student", true); res.State != StateHealthy {
			t.Fatalf("wait mode got %s, want healthy", res.State)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student"}
		drv.onRenew = nil
		eng.fastAttempts = 1
		eng.SetOnChange(func(st Status) {
			if st.State == StateWaitingSlot {
				cancel()
			}
		})
		if got := eng.RunFix(ctx, "HSE.Student", true).State; got != StateUnhealthy {
			t.Fatalf("cancelled wait mode = %s, want unhealthy", got)
		}
	})
}

func TestEngineMonitorAutoFixAndLifecycle(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	eng := newTestEngine(drv, clk)

	// Игнорирует disconnected, другую сеть и VPN warning.
	for _, tc := range []struct {
		snap  WifiSnapshot
		probe ProbeResult
	}{
		{WifiSnapshot{LinkState: LinkDisconnected}, ProbeResult{}},
		{WifiSnapshot{LinkState: LinkConnected, SSID: "rup-asus", IPv4: netip.MustParseAddr("192.168.1.2"), Gateway: netip.MustParseAddr("192.168.1.1")}, ProbeResult{}},
		{WifiSnapshot{LinkState: LinkConnected, SSID: "HSE.Student", IPv4: netip.MustParseAddr("10.255.103.214"), Gateway: netip.MustParseAddr("10.255.100.1"), VPNActive: true}, ProbeResult{GatewayARP: true}},
	} {
		drv.snap = tc.snap
		drv.probe = tc.probe
		eng.pollOnce(context.Background())
		clk.Advance(5 * time.Second)
		eng.pollOnce(context.Background())
		if len(drv.Calls()) != 0 {
			t.Fatalf("unexpected auto-fix calls %v for %+v", drv.Calls(), tc.snap)
		}
	}

	// Нездоровая целевая сеть запускает авто-фикс после gracePeriod и соблюдает cooldown.
	fixed := make(chan struct{})
	var once sync.Once
	drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student", IPv4: netip.MustParseAddr("169.254.1.2")}
	drv.onRenew = func(d *fakeDriver) error {
		d.snap = healthySnap()
		d.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
		once.Do(func() { close(fixed) })
		return nil
	}

	eng.pollOnce(context.Background())
	clk.Advance(4 * time.Second)
	eng.pollOnce(context.Background())

	select {
	case <-fixed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for auto-fix")
	}

	eng.StopFix()
	callsAfterFix := len(drv.Calls())
	drv.mu.Lock()
	drv.snap.IPv4 = netip.MustParseAddr("169.254.1.9")
	drv.mu.Unlock()
	clk.Advance(5 * time.Second)
	eng.pollOnce(context.Background())
	if len(drv.Calls()) != callsAfterFix {
		t.Fatalf("cooldown ignored: calls %d -> %d", callsAfterFix, len(drv.Calls()))
	}

	// Жизненный цикл Start / TriggerManualFix / StopFix / Stop без гонок.
	eng.sleep = func(ctx context.Context, _ time.Duration) error {
		t := time.NewTimer(5 * time.Millisecond)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng.Start(ctx)
	if err := eng.TriggerManualFix(""); err != nil {
		t.Fatalf("TriggerManualFix = %v", err)
	}
	eng.StopFix()
	eng.Stop()
}

func TestEngineStopVsTriggerManualFixRace(t *testing.T) {
	for i := 0; i < 20; i++ {
		clk := newFakeClock()
		drv := newFakeDriver()
		drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student"}
		eng := newTestEngine(drv, clk)
		eng.sleep = func(ctx context.Context, _ time.Duration) error {
			timer := time.NewTimer(time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		eng.Start(ctx)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = eng.TriggerManualFix("HSE.Student")
		}()
		go func() {
			defer wg.Done()
			eng.Stop()
		}()
		wg.Wait()
		eng.Stop()
		cancel()
	}
}

func TestEnginePollOnceDoesNotOverwriteActiveFix(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student", IPv4: netip.MustParseAddr("169.254.1.2")}

	pollInSnapshot := make(chan struct{})
	releasePollSnapshot := make(chan struct{})
	renewDone := make(chan struct{})
	var blockedFirst atomic.Bool
	var renewOnce sync.Once

	drv.onSnapshot = func(_ *fakeDriver) {
		if blockedFirst.CompareAndSwap(false, true) {
			close(pollInSnapshot)
			<-releasePollSnapshot
		}
	}
	drv.onRenew = func(d *fakeDriver) error {
		d.snap = healthySnap()
		d.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
		renewOnce.Do(func() { close(renewDone) })
		return nil
	}

	eng := newTestEngine(drv, clk)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		eng.pollOnce(context.Background())
	}()

	<-pollInSnapshot
	if err := eng.TriggerManualFix("HSE.Student"); err != nil {
		t.Fatalf("TriggerManualFix = %v", err)
	}
	<-renewDone
	eng.StopFix()
	close(releasePollSnapshot)
	<-pollDone

	if got := eng.Status().State; got != StateHealthy {
		t.Fatalf("pollOnce overwrote status: got %s, want healthy", got)
	}
}

func TestEngineRoamingResetsWasHealthyAndRespectsAutoFixLimit(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	eng := newTestEngine(drv, clk)
	eng.fastAttempts = 1

	// Сначала сеть работала.
	drv.snap = healthySnap()
	drv.probe = ProbeResult{GatewayARP: true, WifiDNS: true}
	eng.pollOnce(context.Background())

	// Кратковременный роуминг (StateConnecting) должен сбросить wasHealthySSID.
	drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnecting, SSID: "HSE.Student"}
	eng.pollOnce(context.Background())

	// После L2-коннекта IP ещё не получен -> должен выдержать gracePeriod (3s), а не рваться сразу.
	drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student"}
	eng.pollOnce(context.Background())
	if len(drv.Calls()) != 0 {
		t.Fatalf("expected gracePeriod after roaming, got calls %v", drv.Calls())
	}

	// После maxAutoFixCycles провалов авто-фикс останавливается до смены состояния.
	drv.snap = WifiSnapshot{AdapterName: "Wi-Fi", LinkState: LinkConnected, SSID: "HSE.Student", IPv4: netip.MustParseAddr("169.254.1.2")}
	drv.probe = ProbeResult{}
	for i := 0; i < maxAutoFixCycles; i++ {
		eng.pollOnce(context.Background())
		clk.Advance(4 * time.Second)
		eng.pollOnce(context.Background())
		eng.wg.Wait()
		clk.Advance(25 * time.Second)
	}
	callsAtCap := len(drv.Calls())
	eng.pollOnce(context.Background())
	clk.Advance(4 * time.Second)
	eng.pollOnce(context.Background())
	if len(drv.Calls()) != callsAtCap {
		t.Fatalf("expected auto-fix cap after %d failures, calls %d -> %d", maxAutoFixCycles, callsAtCap, len(drv.Calls()))
	}
}
