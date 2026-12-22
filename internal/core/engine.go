package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultFastAttempts     = 5
	defaultFastRetryDelay   = 2 * time.Second
	defaultWaitSlotInterval = 10 * time.Second
	defaultConnectTimeout   = 10 * time.Second
	defaultGracePeriod      = 3 * time.Second
	defaultCooldown         = 20 * time.Second
	defaultPollInterval     = 2 * time.Second
	defaultConnectPoll      = 500 * time.Millisecond
	maxLogEntries           = 100
	maxAutoFixCycles        = 3
)

type Engine struct {
	driver           Driver
	fastAttempts     int
	fastRetryDelay   time.Duration
	waitSlotInterval time.Duration
	connectTimeout   time.Duration
	gracePeriod      time.Duration
	cooldown         time.Duration
	pollInterval     time.Duration
	connectPoll      time.Duration
	now              func() time.Time
	sleep            func(context.Context, time.Duration) error

	mu              sync.Mutex
	cfg             Config
	status          Status
	logs            []LogEntry
	started         bool
	stopping        bool
	runCtx          context.Context
	runCancel       context.CancelFunc
	fixing          bool
	fixSeq          uint64
	fixCancel       context.CancelFunc
	fixDone         chan struct{}
	cooldownUntil   time.Time
	connectingSince time.Time
	unhealthySince  time.Time
	wasHealthySSID  string
	autoFixFails    int
	onChange        func(Status)

	wg sync.WaitGroup
}

func NewEngine(driver Driver, cfg Config) *Engine {
	return &Engine{
		driver:           driver,
		cfg:              cfg.Sanitize(),
		fastAttempts:     defaultFastAttempts,
		fastRetryDelay:   defaultFastRetryDelay,
		waitSlotInterval: defaultWaitSlotInterval,
		connectTimeout:   defaultConnectTimeout,
		gracePeriod:      defaultGracePeriod,
		cooldown:         defaultCooldown,
		pollInterval:     defaultPollInterval,
		connectPoll:      defaultConnectPoll,
		now:              time.Now,
		sleep:            sleepWithContext,
		status: Status{
			State:   StateDisconnected,
			Message: "Инициализация...",
		},
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	if e.started || e.stopping {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.runCtx, e.runCancel = context.WithCancel(ctx)
	runCtx := e.runCtx
	e.wg.Add(1)
	e.mu.Unlock()

	go func() {
		defer e.wg.Done()
		for runCtx.Err() == nil {
			e.pollOnce(runCtx)
			if err := e.sleep(runCtx, e.pollInterval); err != nil {
				return
			}
		}
	}()
}

func (e *Engine) Stop() {
	e.mu.Lock()
	if !e.started && !e.fixing {
		e.mu.Unlock()
		return
	}
	e.stopping = true
	cancelRun := e.runCancel
	cancelFix := e.fixCancel
	e.mu.Unlock()

	if cancelFix != nil {
		cancelFix()
	}
	if cancelRun != nil {
		cancelRun()
	}
	e.wg.Wait()

	e.mu.Lock()
	e.started = false
	e.stopping = false
	e.runCtx = nil
	e.runCancel = nil
	e.mu.Unlock()
}

func (e *Engine) pollOnce(ctx context.Context) {
	e.mu.Lock()
	if e.fixing || e.stopping {
		e.mu.Unlock()
		return
	}
	cfg := e.cfg
	seq := e.fixSeq
	e.mu.Unlock()

	snap, err := e.driver.Snapshot(ctx)
	if err != nil {
		e.publishIfSeq(seq, Status{State: StateDisconnected, Message: fmt.Sprintf("Ошибка Wi-Fi: %v", err)})
		return
	}

	var probe ProbeResult
	if NeedsProbe(snap) {
		probe = e.driver.Probe(ctx, snap)
	}
	state, msg := EvaluateHealth(snap, probe, cfg.TargetSSIDs)
	target := snap.SSID
	if target == "" {
		target = cfg.TargetSSIDs[0]
	}

	if !e.publishIfSeq(seq, Status{
		State:      state,
		Message:    msg,
		TargetSSID: target,
		Snapshot:   snap,
	}) {
		return
	}
	e.maybeAutoFix(cfg, snap, state, seq)
}

func (e *Engine) maybeAutoFix(cfg Config, snap WifiSnapshot, state State, seq uint64) {
	now := e.now()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fixing || e.stopping || e.fixSeq != seq {
		return
	}

	switch state {
	case StateHealthy, StateVPNWarning:
		e.connectingSince = time.Time{}
		e.unhealthySince = time.Time{}
		e.wasHealthySSID = snap.SSID
		e.autoFixFails = 0
		return
	case StateDisconnected, StateOtherNetwork:
		e.connectingSince = time.Time{}
		e.unhealthySince = time.Time{}
		e.wasHealthySSID = ""
		e.autoFixFails = 0
		return
	}

	if !cfg.AutoFix || now.Before(e.cooldownUntil) || e.autoFixFails >= maxAutoFixCycles {
		return
	}

	var target string
	switch state {
	case StateConnecting:
		e.unhealthySince = time.Time{}
		e.wasHealthySSID = ""
		if e.connectingSince.IsZero() {
			e.connectingSince = now
		}
		if !now.Before(e.connectingSince.Add(e.connectTimeout)) {
			target = snap.SSID
			if target == "" {
				target = cfg.TargetSSIDs[0]
			}
			e.connectingSince = time.Time{}
		}

	case StateUnhealthy:
		e.connectingSince = time.Time{}
		if !IsTargetSSID(snap.SSID, cfg.TargetSSIDs) {
			return
		}
		if e.wasHealthySSID == snap.SSID {
			// Работавшая сеть отвалилась — не ждём grace period.
			target = snap.SSID
		} else {
			if e.unhealthySince.IsZero() {
				e.unhealthySince = now
			}
			if !now.Before(e.unhealthySince.Add(e.gracePeriod)) {
				target = snap.SSID
			}
		}
		if target != "" {
			e.unhealthySince = time.Time{}
			e.wasHealthySSID = ""
		}
	}

	if target != "" {
		e.startFixLocked(target, false)
	}
}

func (e *Engine) TriggerManualFix(ssid string) error {
	target := strings.TrimSpace(ssid)

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.stopping {
		return errors.New("движок останавливается")
	}
	for e.fixing {
		cancel := e.fixCancel
		done := e.fixDone
		e.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
		e.mu.Lock()
		if e.stopping {
			return errors.New("движок останавливается")
		}
	}

	if target == "" {
		if e.status.Snapshot.LinkState == LinkConnected && IsTargetSSID(e.status.Snapshot.SSID, e.cfg.TargetSSIDs) {
			target = e.status.Snapshot.SSID
		} else {
			target = e.cfg.TargetSSIDs[0]
		}
	}

	e.autoFixFails = 0
	e.startFixLocked(target, true)
	return nil
}

func (e *Engine) StopFix() {
	e.mu.Lock()
	cancel := e.fixCancel
	done := e.fixDone
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (e *Engine) startFixLocked(targetSSID string, waitSlot bool) {
	parent := e.runCtx
	if parent == nil {
		parent = context.Background()
	}
	fixCtx, fixCancel := context.WithCancel(parent)
	doneCh := make(chan struct{})
	e.fixing = true
	e.fixSeq++
	e.fixCancel = fixCancel
	e.fixDone = doneCh
	e.wg.Add(1)

	go func() {
		defer e.wg.Done()
		defer close(doneCh)

		res := e.RunFix(fixCtx, targetSSID, waitSlot)

		e.mu.Lock()
		e.fixing = false
		e.fixCancel = nil
		e.fixDone = nil
		if fixCtx.Err() == nil && res.Attempt > 0 {
			e.cooldownUntil = e.now().Add(e.cooldown)
			if !waitSlot {
				if IsHealthyState(res.State) {
					e.autoFixFails = 0
				} else {
					e.autoFixFails++
				}
			}
		}
		e.mu.Unlock()
	}()
}

// RunFix запускает двухфазное восстановление (используется и движком, и CLI).
func (e *Engine) RunFix(ctx context.Context, targetSSID string, waitSlot bool) Status {
	targetSSID = strings.TrimSpace(targetSSID)
	if targetSSID == "" {
		return e.publish(Status{State: StateUnhealthy, Message: "Не задан целевой SSID"})
	}

	e.addLog("info", fmt.Sprintf("Запуск восстановления для %s", targetSSID))
	snap, state, msg, err := e.inspect(ctx, targetSSID)
	if err != nil {
		e.addLog("error", err.Error())
		return e.publish(Status{State: StateUnhealthy, Message: err.Error(), TargetSSID: targetSSID})
	}

	if snap.LinkState != LinkConnected || snap.SSID != targetSSID {
		if ok, pErr := e.hasProfile(ctx, targetSSID); pErr != nil {
			e.addLog("warn", fmt.Sprintf("Ошибка чтения профилей: %v", pErr))
		} else if !ok {
			noProf := fmt.Sprintf("Профиль %s не сохранён. Подключись один раз вручную через Wi-Fi.", targetSSID)
			e.addLog("warn", noProf)
			return e.publish(Status{State: StateUnhealthy, Message: noProf, TargetSSID: targetSSID, Snapshot: snap})
		}
	}

	if IsHealthyState(state) {
		return e.publish(Status{State: state, Message: msg, TargetSSID: targetSSID, Snapshot: snap})
	}

	dhcpFails := 0
	lastMsg := msg
	lastSnap := snap

	for attempt := 1; attempt <= e.fastAttempts; attempt++ {
		if ctx.Err() != nil {
			return e.stoppedStatus(targetSSID, lastSnap)
		}

		sr := e.fixStep(ctx, targetSSID, attempt, dhcpFails, true)
		lastSnap = sr.snap
		lastMsg = sr.msg
		dhcpFails = sr.dhcpFails
		if sr.done {
			return sr.status
		}
		if ctx.Err() != nil {
			return e.stoppedStatus(targetSSID, lastSnap)
		}
		if attempt < e.fastAttempts {
			if err := e.sleep(ctx, e.fastRetryDelay); err != nil {
				return e.stoppedStatus(targetSSID, lastSnap)
			}
		}
	}

	if !waitSlot {
		finalMsg := fmt.Sprintf("Авто-фикс не поднял сеть за %d попыток: %s", e.fastAttempts, lastMsg)
		e.addLog("warn", finalMsg)
		return e.publish(Status{State: StateUnhealthy, Message: finalMsg, Attempt: e.fastAttempts, TargetSSID: targetSSID, Snapshot: lastSnap})
	}

	e.addLog("info", "Переход в режим ожидания слота")
	for waitAttempt := 1; ctx.Err() == nil; waitAttempt++ {
		e.publish(Status{
			State:      StateWaitingSlot,
			Message:    fmt.Sprintf("Ждём слот в сети (%s)", lastMsg),
			Phase:      "wait",
			Attempt:    waitAttempt,
			TargetSSID: targetSSID,
			Snapshot:   lastSnap,
		})
		if err := e.sleep(ctx, e.waitSlotInterval); err != nil {
			return e.stoppedStatus(targetSSID, lastSnap)
		}

		sr := e.fixStep(ctx, targetSSID, waitAttempt, dhcpFails, false)
		lastSnap = sr.snap
		lastMsg = sr.msg
		dhcpFails = sr.dhcpFails
		if sr.done {
			return sr.status
		}
	}
	return e.stoppedStatus(targetSSID, lastSnap)
}

type stepResult struct {
	status    Status
	snap      WifiSnapshot
	msg       string
	dhcpFails int
	done      bool
}

func (e *Engine) fixStep(ctx context.Context, targetSSID string, attempt, dhcpFails int, allowQuickRenew bool) stepResult {
	snap, state, msg, err := e.inspect(ctx, targetSSID)
	if err != nil {
		e.addLog("error", fmt.Sprintf("Попытка %d: %v", attempt, err))
		return stepResult{snap: snap, msg: err.Error(), dhcpFails: dhcpFails}
	}
	if IsHealthyState(state) {
		st := e.publish(Status{State: state, Message: msg, Attempt: attempt, TargetSSID: targetSSID, Snapshot: snap})
		e.addLog("info", fmt.Sprintf("Сеть %s работает", targetSSID))
		return stepResult{status: st, snap: snap, msg: msg, done: true}
	}

	// Если 2 попытки DHCP подряд не сработали, сбрасываем L2 и сразу переподключаемся в этой же итерации.
	if snap.LinkState == LinkConnected && snap.SSID == targetSSID && dhcpFails >= 2 {
		e.addLog("warn", "DHCP не отвечает 2 раза подряд — переподключаю Wi-Fi")
		_ = e.driver.Disconnect(ctx)
		if err := e.sleep(ctx, time.Second); err != nil {
			return stepResult{snap: snap, msg: "Восстановление остановлено"}
		}
		snap.LinkState = LinkDisconnected
		dhcpFails = 0
	}

	if snap.LinkState != LinkConnected || snap.SSID != targetSSID {
		res := e.connectPhase(ctx, snap, targetSSID, attempt)
		if res.done || !res.ok {
			return stepResult{status: res.status, snap: res.snap, msg: res.msg, done: res.done}
		}
		snap = res.snap
		msg = res.msg
	}

	e.publish(Status{
		State:      StateFixing,
		Message:    fmt.Sprintf("Попытка %d: обновляем DHCP (%s)...", attempt, msg),
		Phase:      "dhcp",
		Attempt:    attempt,
		TargetSSID: targetSSID,
		Snapshot:   snap,
	})

	quickOnly := allowQuickRenew && attempt == 1 && snap.IPv4.IsValid() && !snap.IPv4.IsLinkLocalUnicast()
	if quickOnly {
		e.addLog("info", fmt.Sprintf("Попытка %d: быстрый DHCP renew", attempt))
		if err := e.driver.RenewDHCP(ctx, snap.AdapterName); err != nil {
			e.addLog("warn", fmt.Sprintf("DHCP renew: %v", err))
		}
	} else {
		e.addLog("info", fmt.Sprintf("Попытка %d: сброс DHCP (release + renew)", attempt))
		if err := e.driver.ReleaseDHCP(ctx, snap.AdapterName); err != nil {
			e.addLog("warn", fmt.Sprintf("DHCP release: %v", err))
		}
		if err := e.driver.RenewDHCP(ctx, snap.AdapterName); err != nil {
			e.addLog("warn", fmt.Sprintf("DHCP renew: %v", err))
		}
	}

	afterSnap, afterState, afterMsg, err := e.inspect(ctx, targetSSID)
	if err != nil {
		return stepResult{snap: snap, msg: err.Error(), dhcpFails: dhcpFails + 1}
	}
	if IsHealthyState(afterState) {
		st := e.publish(Status{State: afterState, Message: afterMsg, Attempt: attempt, TargetSSID: targetSSID, Snapshot: afterSnap})
		e.addLog("info", fmt.Sprintf("DHCP обновлён, IP %s", afterSnap.IPv4))
		return stepResult{status: st, snap: afterSnap, msg: afterMsg, done: true}
	}

	e.addLog("warn", fmt.Sprintf("Попытка %d: %s", attempt, afterMsg))
	return stepResult{snap: afterSnap, msg: afterMsg, dhcpFails: dhcpFails + 1}
}

type connectOutcome struct {
	status Status
	snap   WifiSnapshot
	msg    string
	ok     bool
	done   bool
}

func (e *Engine) connectPhase(ctx context.Context, snap WifiSnapshot, targetSSID string, attempt int) connectOutcome {
	e.publish(Status{
		State:      StateFixing,
		Message:    fmt.Sprintf("Попытка %d: подключаемся к %s (802.1X)...", attempt, targetSSID),
		Phase:      "wifi",
		Attempt:    attempt,
		TargetSSID: targetSSID,
		Snapshot:   snap,
	})

	if snap.LinkState == LinkConnecting {
		_ = e.driver.Disconnect(ctx)
	}
	if err := e.driver.Connect(ctx, targetSSID); err != nil {
		e.addLog("warn", fmt.Sprintf("Попытка %d: ошибка Connect: %v", attempt, err))
		return connectOutcome{snap: snap, msg: err.Error()}
	}

	linkSnap, ok := e.waitForLink(ctx, targetSSID)
	if ctx.Err() != nil {
		// Отмена ожидания не должна отключать текущее соединение адаптера.
		return connectOutcome{snap: linkSnap}
	}
	if !ok {
		e.addLog("warn", fmt.Sprintf("Попытка %d: таймаут 802.1X, сбрасываю", attempt))
		_ = e.driver.Disconnect(ctx)
		return connectOutcome{snap: linkSnap, msg: "Нет ответа от точки доступа / 802.1X"}
	}

	gSnap, gState, gMsg, healthy := e.waitForGrace(ctx, targetSSID)
	if healthy {
		st := e.publish(Status{State: gState, Message: gMsg, Attempt: attempt, TargetSSID: targetSSID, Snapshot: gSnap})
		e.addLog("info", fmt.Sprintf("Сеть %s подключена", targetSSID))
		return connectOutcome{status: st, snap: gSnap, msg: gMsg, ok: true, done: true}
	}
	return connectOutcome{snap: gSnap, msg: gMsg, ok: ctx.Err() == nil}
}

func (e *Engine) inspect(ctx context.Context, targetSSID string) (WifiSnapshot, State, string, error) {
	snap, err := e.driver.Snapshot(ctx)
	if err != nil {
		return WifiSnapshot{}, StateDisconnected, "Ошибка адаптера", err
	}
	var probe ProbeResult
	if NeedsProbe(snap) {
		probe = e.driver.Probe(ctx, snap)
	}
	state, msg := EvaluateHealth(snap, probe, []string{targetSSID})
	return snap, state, msg, nil
}

func (e *Engine) hasProfile(ctx context.Context, targetSSID string) (bool, error) {
	profiles, err := e.driver.ListProfiles(ctx)
	if err != nil {
		return false, err
	}
	for _, p := range profiles {
		if strings.TrimSpace(p) == targetSSID {
			return true, nil
		}
	}
	return false, nil
}

func (e *Engine) waitForLink(ctx context.Context, targetSSID string) (WifiSnapshot, bool) {
	deadline := e.now().Add(e.connectTimeout)
	for {
		snap, err := e.driver.Snapshot(ctx)
		if err == nil && snap.LinkState == LinkConnected && snap.SSID == targetSSID {
			return snap, true
		}
		if !e.now().Before(deadline) || ctx.Err() != nil {
			return snap, false
		}
		if err := e.sleep(ctx, e.connectPoll); err != nil {
			return snap, false
		}
	}
}

func (e *Engine) waitForGrace(ctx context.Context, targetSSID string) (WifiSnapshot, State, string, bool) {
	deadline := e.now().Add(e.gracePeriod)
	for {
		snap, state, msg, err := e.inspect(ctx, targetSSID)
		if err == nil && IsHealthyState(state) {
			return snap, state, msg, true
		}
		if !e.now().Before(deadline) || ctx.Err() != nil {
			return snap, state, msg, false
		}
		if err := e.sleep(ctx, e.connectPoll); err != nil {
			return snap, state, msg, false
		}
	}
}

func (e *Engine) stoppedStatus(targetSSID string, snap WifiSnapshot) Status {
	return e.publish(Status{
		State:      StateUnhealthy,
		Message:    "Восстановление остановлено",
		TargetSSID: targetSSID,
		Snapshot:   snap,
	})
}

func (e *Engine) addLog(level, msg string) {
	entry := LogEntry{Time: e.now(), Level: level, Message: msg}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.logs) >= maxLogEntries {
		copy(e.logs, e.logs[1:])
		e.logs[len(e.logs)-1] = entry
		return
	}
	e.logs = append(e.logs, entry)
}

func (e *Engine) publish(st Status) Status {
	st.UpdatedAt = e.now()
	e.mu.Lock()
	e.status = st
	cb := e.onChange
	e.mu.Unlock()

	if cb != nil {
		cb(st)
	}
	return st
}

func (e *Engine) publishIfSeq(seq uint64, st Status) bool {
	st.UpdatedAt = e.now()
	e.mu.Lock()
	if e.fixing || e.stopping || e.fixSeq != seq {
		e.mu.Unlock()
		return false
	}
	e.status = st
	cb := e.onChange
	e.mu.Unlock()

	if cb != nil {
		cb(st)
	}
	return true
}

func (e *Engine) SetOnChange(fn func(Status)) {
	e.mu.Lock()
	e.onChange = fn
	e.mu.Unlock()
}

func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func (e *Engine) Logs() []LogEntry {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]LogEntry, len(e.logs))
	copy(out, e.logs)
	return out
}

func (e *Engine) FormatDiagnostics() string {
	st := e.Status()
	logs := e.Logs()
	var sb strings.Builder
	fmt.Fprintf(&sb, "State: %s | Target: %s | Message: %s\n", st.State, st.TargetSSID, st.Message)
	fmt.Fprintf(&sb, "Adapter: %s | Link: %s | SSID: %s | BSSID: %s | Signal: %d%%\n",
		st.Snapshot.AdapterName, st.Snapshot.LinkState, st.Snapshot.SSID, st.Snapshot.BSSID, st.Snapshot.Signal)
	fmt.Fprintf(&sb, "IPv4: %v | Gateway: %v | LeaseLeft: %s | VPN: %v (%s)\n",
		st.Snapshot.IPv4, st.Snapshot.Gateway, st.Snapshot.LeaseRemaining, st.Snapshot.VPNActive, st.Snapshot.VPNName)
	for _, l := range logs {
		fmt.Fprintf(&sb, "%s [%s] %s\n", l.Time.Format("15:04:05"), l.Level, l.Message)
	}
	return sb.String()
}

func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.cfg
	out.TargetSSIDs = append([]string(nil), e.cfg.TargetSSIDs...)
	return out
}

func (e *Engine) UpdateConfig(cfg Config) {
	clean := cfg.Sanitize()
	e.mu.Lock()
	e.cfg = clean
	e.mu.Unlock()
}
