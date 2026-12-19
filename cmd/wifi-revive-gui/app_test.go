//go:build windows

package main

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/rypleshhh/wifi-revive/internal/core"
	winplatform "github.com/rypleshhh/wifi-revive/internal/platform/windows"
)

type fakeAutoStart struct {
	enabled bool
	calls   []bool
	err     error
}

func (f *fakeAutoStart) Enabled() (bool, error) {
	return f.enabled, f.err
}

func (f *fakeAutoStart) SetEnabled(enabled bool) error {
	f.calls = append(f.calls, enabled)
	if f.err != nil {
		return f.err
	}
	f.enabled = enabled
	return nil
}

func TestToUIStatusAndLeaseFormatting(t *testing.T) {
	leaseTests := []struct {
		d    time.Duration
		want string
	}{
		{0, "—"},
		{-time.Second, "—"},
		{30 * time.Second, "<1м"},
		{12 * time.Minute, "12м"},
		{2*time.Hour + 15*time.Minute, "2ч 15м"},
	}
	for _, tc := range leaseTests {
		if got := formatLease(tc.d); got != tc.want {
			t.Fatalf("formatLease(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}

	st := core.Status{
		State:      core.StateFixing,
		Message:    "Обновляем DHCP",
		Phase:      "dhcp",
		Attempt:    2,
		TargetSSID: "HSE.Student",
		UpdatedAt:  time.Date(2026, 12, 19, 15, 4, 5, 0, time.UTC),
		Snapshot: core.WifiSnapshot{
			AdapterName:    "Wi-Fi",
			LinkState:      core.LinkConnected,
			SSID:           "HSE.Student",
			Signal:         82,
			IPv4:           netip.MustParseAddr("10.255.100.12"),
			Gateway:        netip.MustParseAddr("10.255.100.1"),
			DNS:            []netip.Addr{netip.MustParseAddr("77.88.8.7"), {}},
			LeaseRemaining: 90 * time.Minute,
			VPNActive:      true,
			VPNName:        "happ-tun",
		},
	}

	ui := toUIStatus(st)
	if ui.StateLabel != "Восстановление..." || !ui.Fixing {
		t.Fatalf("unexpected state/fixing: %+v", ui)
	}
	if ui.IPv4 != "10.255.100.12" || ui.Gateway != "10.255.100.1" {
		t.Fatalf("unexpected IP/GW: %+v", ui)
	}
	if !reflect.DeepEqual(ui.DNS, []string{"77.88.8.7"}) {
		t.Fatalf("unexpected DNS: %v", ui.DNS)
	}
	if ui.LeaseText != "1ч 30м" || ui.UpdatedAt != "15:04:05" {
		t.Fatalf("unexpected Lease/UpdatedAt: %q / %q", ui.LeaseText, ui.UpdatedAt)
	}

	if got, want := trayTooltip(st), "WiFi Revive — HSE.Student: Восстановление..."; got != want {
		t.Fatalf("trayTooltip = %q, want %q", got, want)
	}
}

func TestBeforeCloseBehavior(t *testing.T) {
	newTestApp := func(minimize, trayActive, quitting bool) (*App, *int) {
		cfg := core.DefaultConfig()
		cfg.MinimizeToTray = minimize
		eng := core.NewEngine(nil, cfg)
		app := NewApp(nil, eng, nil, "")
		hidden := 0
		app.hideWindow = func(context.Context) { hidden++ }
		if trayActive {
			app.tray.Store(winplatform.NewTray(winplatform.TrayCallbacks{}))
		}
		app.quitting.Store(quitting)
		return app, &hidden
	}

	t.Run("hide when tray active and minimize enabled", func(t *testing.T) {
		app, hidden := newTestApp(true, true, false)
		if !app.beforeClose(context.Background()) || *hidden != 1 {
			t.Fatalf("expected prevent=true and hidden=1, got hidden=%d", *hidden)
		}
	})
	t.Run("allow close when tray inactive", func(t *testing.T) {
		app, hidden := newTestApp(true, false, false)
		if app.beforeClose(context.Background()) || *hidden != 0 {
			t.Fatalf("expected prevent=false and hidden=0, got hidden=%d", *hidden)
		}
	})
	t.Run("allow close when minimize disabled", func(t *testing.T) {
		app, hidden := newTestApp(false, true, false)
		if app.beforeClose(context.Background()) || *hidden != 0 {
			t.Fatalf("expected prevent=false and hidden=0, got hidden=%d", *hidden)
		}
	})
	t.Run("allow close when quitting", func(t *testing.T) {
		app, hidden := newTestApp(true, true, true)
		if app.beforeClose(context.Background()) || *hidden != 0 {
			t.Fatalf("expected prevent=false and hidden=0, got hidden=%d", *hidden)
		}
	})
}

func TestSaveConfigAppliesAutoStartAndPersists(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	eng := core.NewEngine(nil, core.DefaultConfig())
	as := &fakeAutoStart{}
	app := NewApp(nil, eng, as, cfgPath)

	next := core.Config{
		TargetSSIDs:    []string{"  HSE.Student  ", "HSE.Staff", "HSE.Student"},
		AutoFix:        false,
		MinimizeToTray: true,
		AutoStart:      true,
	}
	saved, err := app.SaveConfig(next)
	if err != nil {
		t.Fatalf("SaveConfig(): %v", err)
	}
	if !reflect.DeepEqual(saved.TargetSSIDs, []string{"HSE.Student", "HSE.Staff"}) {
		t.Fatalf("unexpected sanitized SSIDs: %v", saved.TargetSSIDs)
	}
	if !as.enabled || len(as.calls) != 1 || !as.calls[0] {
		t.Fatalf("unexpected autoStart calls: enabled=%v calls=%v", as.enabled, as.calls)
	}
	onDisk, err := core.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(): %v", err)
	}
	if !reflect.DeepEqual(onDisk, saved) || !reflect.DeepEqual(eng.Config(), saved) {
		t.Fatalf("config mismatch: disk=%+v engine=%+v saved=%+v", onDisk, eng.Config(), saved)
	}

	as.err = errors.New("access denied")
	failCfg := saved
	failCfg.AutoFix = true
	failCfg.AutoStart = false
	if _, err := app.SaveConfig(failCfg); err == nil {
		t.Fatal("expected error when autoStart fails")
	}
	if eng.Config().AutoFix != false || eng.Config().AutoStart != true {
		t.Fatalf("engine config mutated on failed SaveConfig: %+v", eng.Config())
	}

	// Сохранение без изменения AutoStart не должно обращаться к реестру.
	callsBefore := len(as.calls)
	noAutoStartChange := saved
	noAutoStartChange.AutoFix = true
	saved2, err := app.SaveConfig(noAutoStartChange)
	if err != nil {
		t.Fatalf("SaveConfig without AutoStart change failed: %v", err)
	}
	if len(as.calls) != callsBefore {
		t.Fatalf("autoStart.SetEnabled called unexpectedly: got %d calls, want %d", len(as.calls), callsBefore)
	}
	if !saved2.AutoFix || eng.Config().AutoFix != true {
		t.Fatalf("expected AutoFix=true, got saved=%+v engine=%+v", saved2, eng.Config())
	}
}

func TestSaveConfigRollsBackAutoStartOnSaveError(t *testing.T) {
	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	badCfgPath := filepath.Join(blockerFile, "config.json")

	eng := core.NewEngine(nil, core.DefaultConfig())
	as := &fakeAutoStart{enabled: false}
	app := NewApp(nil, eng, as, badCfgPath)

	next := eng.Config()
	next.AutoStart = true
	if _, err := app.SaveConfig(next); err == nil {
		t.Fatal("expected error when core.SaveConfig fails")
	}
	if !reflect.DeepEqual(as.calls, []bool{true, false}) {
		t.Fatalf("expected rollback calls [true false], got %v", as.calls)
	}
	if as.enabled {
		t.Fatal("expected autoStart to be rolled back to false")
	}
	if eng.Config().AutoStart {
		t.Fatal("expected engine config AutoStart to remain false")
	}
}

func TestIsPathInDirAndSyncAutoStart(t *testing.T) {
	if !isPathInDir(`C:\Users\Test\AppData\Local\Temp\go-build123\exe.exe`, `c:\users\test\appdata\local\temp`) {
		t.Fatal("expected path inside temp dir to match case-insensitively")
	}
	if isPathInDir(`C:\Users\Test\AppData\Local\Temp2\exe.exe`, `C:\Users\Test\AppData\Local\Temp`) {
		t.Fatal("expected sibling prefix dir not to match")
	}
	if isPathInDir(`C:\Portable\wifi-revive.exe`, `C:\Users\Test\AppData\Local\Temp`) {
		t.Fatal("expected portable path not to match temp dir")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := core.DefaultConfig()
	cfg.AutoStart = true
	if err := core.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig seed: %v", err)
	}

	eng := core.NewEngine(nil, cfg)
	// В реестре автозапуск выключен (например, пользователь отключил в Диспетчере задач).
	as := &fakeAutoStart{enabled: false}
	app := NewApp(nil, eng, as, cfgPath)
	app.syncAutoStart()

	if len(as.calls) != 0 {
		t.Fatalf("expected no SetEnabled calls when disabled in registry, got %v", as.calls)
	}
	if eng.Config().AutoStart {
		t.Fatal("expected engine AutoStart to be reconciled to false")
	}
	reloaded, err := core.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig after sync: %v", err)
	}
	if reloaded.AutoStart {
		t.Fatal("expected persisted config AutoStart to be reconciled to false")
	}
}
