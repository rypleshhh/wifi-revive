//go:build windows

package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rypleshhh/wifi-revive/internal/core"
	winplatform "github.com/rypleshhh/wifi-revive/internal/platform/windows"
	"github.com/wailsapp/wails/v2/pkg/options"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type autoStarter interface {
	Enabled() (bool, error)
	SetEnabled(enabled bool) error
}

type UIState struct {
	Status UIStatus     `json:"status"`
	Config core.Config  `json:"config"`
	Logs   []UILogEntry `json:"logs"`
}

type UIStatus struct {
	State       string   `json:"state"`
	StateLabel  string   `json:"state_label"`
	Message     string   `json:"message"`
	Phase       string   `json:"phase"`
	Attempt     int      `json:"attempt"`
	TargetSSID  string   `json:"target_ssid"`
	Fixing      bool     `json:"fixing"`
	AdapterName string   `json:"adapter_name"`
	LinkState   string   `json:"link_state"`
	SSID        string   `json:"ssid"`
	BSSID       string   `json:"bssid"`
	Signal      int      `json:"signal"`
	IPv4        string   `json:"ipv4"`
	Gateway     string   `json:"gateway"`
	DNS         []string `json:"dns"`
	LeaseText   string   `json:"lease_text"`
	VPNActive   bool     `json:"vpn_active"`
	VPNName     string   `json:"vpn_name"`
	UpdatedAt   string   `json:"updated_at"`
}

type UILogEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type App struct {
	driver     core.Driver
	engine     *core.Engine
	autoStart  autoStarter
	cfgPath    string
	tray       *winplatform.Tray
	ctxMu      sync.RWMutex
	ctx        context.Context
	cfgMu      sync.Mutex
	quitting   atomic.Bool
	trayActive atomic.Bool
	hideWindow func(context.Context)
	emitStatus func(context.Context, UIState)
}

func (a *App) appCtx() context.Context {
	a.ctxMu.RLock()
	defer a.ctxMu.RUnlock()
	return a.ctx
}

func (a *App) emitCurrent(payload UIState) {
	if a.quitting.Load() || a.emitStatus == nil {
		return
	}
	if ctx := a.appCtx(); ctx != nil {
		a.emitStatus(ctx, payload)
	}
}

func NewApp(driver core.Driver, engine *core.Engine, autoStart autoStarter, cfgPath string) *App {
	return &App{
		driver:    driver,
		engine:    engine,
		autoStart: autoStart,
		cfgPath:   cfgPath,
		hideWindow: func(ctx context.Context) {
			wailsruntime.WindowHide(ctx)
		},
		emitStatus: func(ctx context.Context, payload UIState) {
			wailsruntime.EventsEmit(ctx, "wifi:status", payload)
		},
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctxMu.Lock()
	a.ctx = ctx
	a.ctxMu.Unlock()

	if a.autoStart != nil && a.engine.Config().AutoStart {
		// Обновляем путь в реестре при переносе portable .exe.
		_ = a.autoStart.SetEnabled(true)
	}

	a.engine.SetOnChange(a.handleEngineChange)

	tray := winplatform.NewTray(winplatform.TrayCallbacks{
		OnShow:          a.showWindow,
		OnFix:           a.trayFix,
		OnStopFix:       a.StopFix,
		OnToggleAutoFix: a.toggleAutoFix,
		OnQuit:          a.requestQuit,
	})
	if err := tray.Start(); err == nil {
		a.tray = tray
		a.trayActive.Store(true)
		a.updateTray(a.engine.Status(), a.engine.Config())
	}

	a.engine.Start(ctx)
}

func (a *App) beforeClose(ctx context.Context) bool {
	if !a.quitting.Load() && a.trayActive.Load() && a.engine.Config().MinimizeToTray {
		if a.hideWindow != nil {
			a.hideWindow(ctx)
		}
		return true
	}
	return false
}

func (a *App) shutdown(_ context.Context) {
	a.quitting.Store(true)

	// Сначала снимаем иконку трея, чтобы она исчезла сразу при выходе.
	if a.tray != nil {
		a.tray.Stop()
	}

	done := make(chan struct{})
	go func() {
		a.engine.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

func (a *App) onSecondInstance(_ options.SecondInstanceData) {
	a.showWindow()
}

func (a *App) showWindow() {
	ctx := a.appCtx()
	if ctx == nil {
		return
	}
	wailsruntime.WindowShow(ctx)
	wailsruntime.WindowUnminimise(ctx)
	wailsruntime.WindowSetAlwaysOnTop(ctx, true)
	wailsruntime.WindowSetAlwaysOnTop(ctx, false)
}

func (a *App) requestQuit() {
	a.quitting.Store(true)
	if ctx := a.appCtx(); ctx != nil {
		wailsruntime.Quit(ctx)
	}
}

func (a *App) trayFix() {
	_ = a.StartFix("")
}

func (a *App) toggleAutoFix() {
	a.cfgMu.Lock()
	cfg := a.engine.Config()
	cfg.AutoFix = !cfg.AutoFix
	if a.cfgPath != "" {
		if err := core.SaveConfig(a.cfgPath, cfg); err != nil {
			a.cfgMu.Unlock()
			return
		}
	}
	a.engine.UpdateConfig(cfg)
	a.cfgMu.Unlock()

	a.updateTray(a.engine.Status(), cfg)
	a.emitCurrent(a.GetState())
}

func (a *App) handleEngineChange(st core.Status) {
	cfg := a.engine.Config()
	a.updateTray(st, cfg)
	a.emitCurrent(UIState{
		Status: toUIStatus(st),
		Config: cfg,
		Logs:   toUILogs(a.engine.Logs()),
	})
}

func (a *App) updateTray(st core.Status, cfg core.Config) {
	if a.tray == nil || !a.trayActive.Load() {
		return
	}
	a.tray.Update(winplatform.TrayState{
		State:   st.State,
		Tooltip: trayTooltip(st),
		Fixing:  isFixingState(st.State),
		AutoFix: cfg.AutoFix,
	})
}

func (a *App) GetState() UIState {
	return UIState{
		Status: toUIStatus(a.engine.Status()),
		Config: a.engine.Config(),
		Logs:   toUILogs(a.engine.Logs()),
	}
}

func (a *App) GetProfiles() ([]string, error) {
	parent := a.appCtx()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	return a.driver.ListProfiles(ctx)
}

func (a *App) StartFix(ssid string) error {
	return a.engine.TriggerManualFix(ssid)
}

func (a *App) StopFix() {
	a.engine.StopFix()
}

func (a *App) SaveConfig(cfg core.Config) (core.Config, error) {
	clean := cfg.Sanitize()

	a.cfgMu.Lock()
	if a.autoStart != nil {
		if err := a.autoStart.SetEnabled(clean.AutoStart); err != nil {
			cur := a.engine.Config()
			a.cfgMu.Unlock()
			return cur, fmt.Errorf("настройка автозапуска: %w", err)
		}
	}
	if a.cfgPath != "" {
		if err := core.SaveConfig(a.cfgPath, clean); err != nil {
			cur := a.engine.Config()
			a.cfgMu.Unlock()
			return cur, err
		}
	}
	a.engine.UpdateConfig(clean)
	a.cfgMu.Unlock()

	a.updateTray(a.engine.Status(), clean)
	a.emitCurrent(a.GetState())
	return clean, nil
}

func (a *App) CopyDiagnostics() error {
	ctx := a.appCtx()
	if ctx == nil {
		return fmt.Errorf("контекст окна ещё не готов")
	}
	return wailsruntime.ClipboardSetText(ctx, a.engine.FormatDiagnostics())
}

func isFixingState(s core.State) bool {
	return s == core.StateFixing || s == core.StateWaitingSlot
}

func stateLabel(s core.State) string {
	switch s {
	case core.StateHealthy:
		return "Интернет работает"
	case core.StateVPNWarning:
		return "Проверь VPN"
	case core.StateFixing:
		return "Восстановление..."
	case core.StateWaitingSlot:
		return "Ожидание слота"
	case core.StateUnhealthy:
		return "Проблема Wi-Fi"
	case core.StateConnecting:
		return "Подключение..."
	case core.StateOtherNetwork:
		return "Другая сеть"
	default:
		return "Отключено"
	}
}

func formatLease(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	if d < time.Minute {
		return "<1м"
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h > 0 {
		return fmt.Sprintf("%dч %dм", h, m)
	}
	return fmt.Sprintf("%dм", m)
}

func toUIStatus(st core.Status) UIStatus {
	dns := make([]string, 0, len(st.Snapshot.DNS))
	for _, addr := range st.Snapshot.DNS {
		if addr.IsValid() {
			dns = append(dns, addr.String())
		}
	}
	ipv4 := ""
	if st.Snapshot.IPv4.IsValid() {
		ipv4 = st.Snapshot.IPv4.String()
	}
	gw := ""
	if st.Snapshot.Gateway.IsValid() {
		gw = st.Snapshot.Gateway.String()
	}
	updated := ""
	if !st.UpdatedAt.IsZero() {
		updated = st.UpdatedAt.Format("15:04:05")
	}
	return UIStatus{
		State:       string(st.State),
		StateLabel:  stateLabel(st.State),
		Message:     st.Message,
		Phase:       st.Phase,
		Attempt:     st.Attempt,
		TargetSSID:  st.TargetSSID,
		Fixing:      isFixingState(st.State),
		AdapterName: st.Snapshot.AdapterName,
		LinkState:   string(st.Snapshot.LinkState),
		SSID:        st.Snapshot.SSID,
		BSSID:       st.Snapshot.BSSID,
		Signal:      st.Snapshot.Signal,
		IPv4:        ipv4,
		Gateway:     gw,
		DNS:         dns,
		LeaseText:   formatLease(st.Snapshot.LeaseRemaining),
		VPNActive:   st.Snapshot.VPNActive,
		VPNName:     st.Snapshot.VPNName,
		UpdatedAt:   updated,
	}
}

func toUILogs(entries []core.LogEntry) []UILogEntry {
	out := make([]UILogEntry, len(entries))
	for i, e := range entries {
		out[i] = UILogEntry{
			Time:    e.Time.Format("15:04:05"),
			Level:   e.Level,
			Message: e.Message,
		}
	}
	return out
}

func trayTooltip(st core.Status) string {
	label := stateLabel(st.State)
	ssid := st.Snapshot.SSID
	if ssid == "" {
		ssid = st.TargetSSID
	}
	if ssid != "" {
		return fmt.Sprintf("WiFi Revive — %s: %s", ssid, label)
	}
	return fmt.Sprintf("WiFi Revive — %s", label)
}
