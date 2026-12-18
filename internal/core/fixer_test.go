package core

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC)}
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
	mu           sync.Mutex
	profiles     map[string]bool
	bssids       []BSSIDInfo
	snap         WifiSnapshot
	probe        ProbeResult
	calls        []string
	connectBSSID []string

	onConnect    func(d *fakeDriver, ssid, preferredBSSID string) error
	onDisconnect func(d *fakeDriver) error
	onRenew      func(d *fakeDriver, adapter string) error
	onRelease    func(d *fakeDriver, adapter string) error
	onSnapshot   func(d *fakeDriver)
}

func newFakeDriver() *fakeDriver {
	return &fakeDriver{
		profiles: map[string]bool{"HSE.Student": true},
		snap: WifiSnapshot{
			AdapterName: "Wi-Fi",
			LinkState:   LinkDisconnected,
		},
	}
}

func (d *fakeDriver) Snapshot(ctx context.Context) (WifiSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.onSnapshot != nil {
		d.onSnapshot(d)
	}
	return d.snap, nil
}

func (d *fakeDriver) HasProfile(ctx context.Context, ssid string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.profiles[ssid], nil
}

func (d *fakeDriver) ListProfiles(ctx context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.profiles))
	for k, ok := range d.profiles {
		if ok {
			out = append(out, k)
		}
	}
	return out, nil
}

func (d *fakeDriver) ScanBSSIDs(ctx context.Context, ssid string) ([]BSSIDInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "scan")
	out := make([]BSSIDInfo, len(d.bssids))
	copy(out, d.bssids)
	return out, nil
}

func (d *fakeDriver) Connect(ctx context.Context, ssid, preferredBSSID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "connect")
	d.connectBSSID = append(d.connectBSSID, preferredBSSID)
	if d.onConnect != nil {
		return d.onConnect(d, ssid, preferredBSSID)
	}
	return nil
}

func (d *fakeDriver) Disconnect(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "disconnect")
	if d.onDisconnect != nil {
		return d.onDisconnect(d)
	}
	d.snap.LinkState = LinkDisconnected
	d.snap.SSID = ""
	d.snap.BSSID = ""
	d.snap.IPv4 = netip.Addr{}
	d.snap.Gateway = netip.Addr{}
	return nil
}

func (d *fakeDriver) RenewDHCP(ctx context.Context, adapterName string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "renew")
	if d.onRenew != nil {
		return d.onRenew(d, adapterName)
	}
	return nil
}

func (d *fakeDriver) ReleaseDHCP(ctx context.Context, adapterName string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "release")
	if d.onRelease != nil {
		return d.onRelease(d, adapterName)
	}
	d.snap.IPv4 = netip.Addr{}
	d.snap.Gateway = netip.Addr{}
	return nil
}

func (d *fakeDriver) Probe(ctx context.Context, snap WifiSnapshot) ProbeResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.probe
}

func (d *fakeDriver) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, len(d.calls))
	copy(out, d.calls)
	return out
}

func healthySnap(bssid string) WifiSnapshot {
	return WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       bssid,
		Signal:      85,
		IPv4:        netip.MustParseAddr("10.255.103.214"),
		Gateway:     netip.MustParseAddr("10.255.100.1"),
	}
}

func TestFixerNoProfile(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.profiles["HSE.Student"] = false

	fixer := NewFixer(drv, DefaultConfig(), nil, nil, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep))
	res := fixer.Run(context.Background(), "HSE.Student", FixModeAuto)

	if res.State != StateUnhealthy || res.Reason != ReasonNoProfile {
		t.Fatalf("got (%s, %s), want (%s, %s)", res.State, res.Reason, StateUnhealthy, ReasonNoProfile)
	}
	if len(drv.Calls()) != 0 {
		t.Fatalf("expected no driver action calls, got %v", drv.Calls())
	}
}

func TestFixerPhase1TimeoutSwitchesBSSID(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.bssids = []BSSIDInfo{
		{BSSID: "aa:aa:aa:aa:aa:01", Signal: 95, Channel: 140},
		{BSSID: "bb:bb:bb:bb:bb:02", Signal: 80, Channel: 48},
	}
	drv.probe = ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true}
	drv.onConnect = func(d *fakeDriver, ssid, preferred string) error {
		if preferred == "bb:bb:bb:bb:bb:02" {
			d.snap = healthySnap(preferred)
			return nil
		}
		d.snap.LinkState = LinkConnecting
		d.snap.SSID = ssid
		d.snap.BSSID = preferred
		return nil
	}

	cfg := DefaultConfig()
	cfg.ConnectTimeoutSec = 2
	cfg.GracePeriodSec = 1
	fixer := NewFixer(drv, cfg, nil, nil, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep), WithFixerConnectPoll(500*time.Millisecond))
	res := fixer.Run(context.Background(), "HSE.Student", FixModeAuto)

	if res.State != StateHealthy {
		t.Fatalf("state = %s, want %s (msg=%q)", res.State, StateHealthy, res.Message)
	}
	if len(drv.connectBSSID) != 2 || drv.connectBSSID[0] != "aa:aa:aa:aa:aa:01" || drv.connectBSSID[1] != "bb:bb:bb:bb:bb:02" {
		t.Fatalf("connect BSSID sequence = %v, want [aa..01 bb..02]", drv.connectBSSID)
	}
}

func TestFixerPhase2APIPAUsesReleaseThenRenew(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
		IPv4:        netip.MustParseAddr("169.254.1.20"),
		Gateway:     netip.MustParseAddr("10.255.100.1"),
	}
	drv.probe = ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true}
	drv.onRenew = func(d *fakeDriver, adapter string) error {
		d.snap = healthySnap("aa:aa:aa:aa:aa:01")
		return nil
	}

	fixer := NewFixer(drv, DefaultConfig(), nil, nil, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep))
	res := fixer.Run(context.Background(), "HSE.Student", FixModeAuto)

	if res.State != StateHealthy {
		t.Fatalf("state = %s, want %s", res.State, StateHealthy)
	}
	calls := drv.Calls()
	if len(calls) != 2 || calls[0] != "release" || calls[1] != "renew" {
		t.Fatalf("calls = %v, want [release renew]", calls)
	}
}

func TestFixerPhase2NonAPIPATriesQuickRenewFirst(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
		IPv4:        netip.MustParseAddr("10.110.126.64"),
		Gateway:     netip.MustParseAddr("10.110.126.1"),
	}
	// Изначально шлюз и DNS не отвечают -> попытка 1 делает только быстрый renew.
	drv.probe = ProbeResult{GatewayARP: false, WifiDNS: false, ExternalOK: false}
	drv.onRenew = func(d *fakeDriver, adapter string) error {
		d.snap = healthySnap("aa:aa:aa:aa:aa:01")
		d.probe = ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true}
		return nil
	}

	fixer := NewFixer(drv, DefaultConfig(), nil, nil, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep))
	res := fixer.Run(context.Background(), "HSE.Student", FixModeAuto)

	if res.State != StateHealthy {
		t.Fatalf("state = %s, want %s", res.State, StateHealthy)
	}
	calls := drv.Calls()
	if len(calls) != 1 || calls[0] != "renew" {
		t.Fatalf("calls = %v, want [renew]", calls)
	}
}

func TestFixerEscalatesDHCPFailToAnotherBSSID(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.bssids = []BSSIDInfo{
		{BSSID: "aa:aa:aa:aa:aa:01", Signal: 95},
		{BSSID: "bb:bb:bb:bb:bb:02", Signal: 80},
	}
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
		IPv4:        netip.MustParseAddr("169.254.1.20"),
	}
	drv.onConnect = func(d *fakeDriver, ssid, preferred string) error {
		if preferred == "bb:bb:bb:bb:bb:02" {
			d.snap = healthySnap(preferred)
			d.probe = ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true}
			return nil
		}
		d.snap.LinkState = LinkConnected
		d.snap.SSID = ssid
		d.snap.BSSID = preferred
		return nil
	}

	cfg := DefaultConfig()
	cfg.FastAttempts = 5
	cfg.ConnectTimeoutSec = 1
	cfg.GracePeriodSec = 1
	fixer := NewFixer(drv, cfg, nil, nil, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep), WithFixerConnectPoll(500*time.Millisecond))
	res := fixer.Run(context.Background(), "HSE.Student", FixModeAuto)

	if res.State != StateHealthy {
		t.Fatalf("state = %s, want %s (msg=%q)", res.State, StateHealthy, res.Message)
	}
	if res.Snapshot.BSSID != "bb:bb:bb:bb:bb:02" {
		t.Fatalf("final BSSID = %s, want bb:bb:bb:bb:bb:02", res.Snapshot.BSSID)
	}
}

func TestFixerAutoStopsAtFastAttempts(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
	}

	cfg := DefaultConfig()
	cfg.FastAttempts = 3
	cfg.ConnectTimeoutSec = 1
	cfg.GracePeriodSec = 1
	fixer := NewFixer(drv, cfg, nil, nil, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep), WithFixerConnectPoll(500*time.Millisecond))
	res := fixer.Run(context.Background(), "HSE.Student", FixModeAuto)

	if res.State != StateUnhealthy {
		t.Fatalf("state = %s, want %s", res.State, StateUnhealthy)
	}
	if res.Attempt != 3 {
		t.Fatalf("attempt = %d, want 3", res.Attempt)
	}
}

func TestFixerManualEntersWaitingSlotAndRecovers(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
	}

	renewCount := 0
	drv.onConnect = func(d *fakeDriver, ssid, preferred string) error {
		d.snap.LinkState = LinkConnected
		d.snap.SSID = ssid
		d.snap.BSSID = "bb:bb:bb:bb:bb:02"
		return nil
	}
	drv.onRenew = func(d *fakeDriver, adapter string) error {
		renewCount++
		if renewCount >= 4 {
			d.snap = healthySnap("bb:bb:bb:bb:bb:02")
			d.probe = ProbeResult{GatewayARP: true, WifiDNS: true, ExternalOK: true}
		}
		return nil
	}

	var states []State
	cfg := DefaultConfig()
	cfg.FastAttempts = 2
	cfg.ConnectTimeoutSec = 1
	cfg.GracePeriodSec = 1
	cfg.WaitSlotIntervalSec = 10

	fixer := NewFixer(drv, cfg, nil, func(st Status) {
		states = append(states, st.State)
	}, WithFixerClock(clk.Now), WithFixerSleeper(clk.Sleep), WithFixerConnectPoll(500*time.Millisecond))

	res := fixer.Run(context.Background(), "HSE.Student", FixModeManual)
	if res.State != StateHealthy {
		t.Fatalf("state = %s, want %s", res.State, StateHealthy)
	}

	sawWait := false
	for _, s := range states {
		if s == StateWaitingSlot {
			sawWait = true
			break
		}
	}
	if !sawWait {
		t.Fatalf("expected StateWaitingSlot in transitions, got %v", states)
	}
}

func TestFixerManualStopsOnContextCancel(t *testing.T) {
	clk := newFakeClock()
	drv := newFakeDriver()
	drv.snap = WifiSnapshot{
		AdapterName: "Wi-Fi",
		LinkState:   LinkConnected,
		SSID:        "HSE.Student",
		BSSID:       "aa:aa:aa:aa:aa:01",
	}

	ctx, cancel := context.WithCancel(context.Background())
	waitEntered := make(chan struct{})
	var once sync.Once

	cfg := DefaultConfig()
	cfg.FastAttempts = 1
	cfg.WaitSlotIntervalSec = 10

	fixer := NewFixer(drv, cfg, nil, func(st Status) {
		if st.State == StateWaitingSlot {
			once.Do(func() { close(waitEntered) })
		}
	}, WithFixerClock(clk.Now), WithFixerSleeper(func(sCtx context.Context, d time.Duration) error {
		select {
		case <-waitEntered:
			cancel()
			return sCtx.Err()
		default:
			return clk.Sleep(sCtx, d)
		}
	}))

	res := fixer.Run(ctx, "HSE.Student", FixModeManual)
	if res.State != StateUnhealthy {
		t.Fatalf("state = %s, want %s", res.State, StateUnhealthy)
	}
}

func TestBSSIDTrackerPickBestFallbackWhenAllBanned(t *testing.T) {
	clk := newFakeClock()
	tr := NewBSSIDTracker()
	candidates := []BSSIDInfo{
		{BSSID: "aa:aa:aa:aa:aa:01", Signal: 60},
		{BSSID: "bb:bb:bb:bb:bb:02", Signal: 90},
	}
	until := clk.Now().Add(time.Minute)
	tr.Ban("aa:aa:aa:aa:aa:01", until)
	tr.Ban("bb:bb:bb:bb:bb:02", until)

	got := tr.PickBest(candidates, "", clk.Now())
	if got != "bb:bb:bb:bb:bb:02" {
		t.Fatalf("PickBest = %q, want strongest fallback bb:bb:bb:bb:bb:02", got)
	}
}
