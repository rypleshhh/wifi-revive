package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// EngineOption настраивает внутренние зависимости Engine для тестирования.
type EngineOption func(*Engine)

// WithClock подменяет функцию получения времени.
func WithClock(fn func() time.Time) EngineOption {
	return func(e *Engine) {
		if fn != nil {
			e.now = fn
		}
	}
}

// WithSleeper подменяет функцию ожидания в Engine и запускаемом Fixer.
func WithSleeper(fn func(context.Context, time.Duration) error) EngineOption {
	return func(e *Engine) {
		if fn != nil {
			e.sleep = fn
		}
	}
}

// WithConnectPollInterval задаёт шаг опроса при подключении в Fixer.
func WithConnectPollInterval(d time.Duration) EngineOption {
	return func(e *Engine) {
		if d > 0 {
			e.connectPoll = d
		}
	}
}

// Engine управляет фоновым мониторингом, ручным восстановлением и подписчиками статуса.
type Engine struct {
	driver      Driver
	log         *LogBuffer
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error
	connectPoll time.Duration

	mu              sync.Mutex
	cfg             Config
	status          Status
	started         bool
	runCtx          context.Context
	runCancel       context.CancelFunc
	fixing          bool
	fixCancel       context.CancelFunc
	fixDone         chan struct{}
	cooldownUntil   time.Time
	connectingSince time.Time
	unhealthySince  time.Time
	wasHealthySSID  string

	subMu       sync.Mutex
	nextSubID   int
	subscribers map[int]chan Status

	wg sync.WaitGroup
}

// NewEngine создаёт движок мониторинга и восстановления Wi-Fi.
func NewEngine(driver Driver, cfg Config, opts ...EngineOption) *Engine {
	cleanCfg := cfg.Sanitize()
	e := &Engine{
		driver:      driver,
		cfg:         cleanCfg,
		log:         NewLogBuffer(0),
		now:         time.Now,
		sleep:       sleepWithContext,
		connectPoll: defaultConnectPollInterval,
		subscribers: make(map[int]chan Status),
		status: Status{
			State:           StateDisconnected,
			Reason:          ReasonNotConnected,
			Message:         "Инициализация...",
			MaxFastAttempts: cleanCfg.FastAttempts,
		},
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// Start запускает фоновый цикл опроса адаптера.
func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.runCtx, e.runCancel = context.WithCancel(ctx)
	runCtx := e.runCtx
	e.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.loop(runCtx)
	}()
}

// Stop останавливает фоновый мониторинг и активный процесс восстановления.
func (e *Engine) Stop() {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return
	}
	cancelRun := e.runCancel
	cancelFix := e.fixCancel
	e.started = false
	e.mu.Unlock()

	if cancelFix != nil {
		cancelFix()
	}
	if cancelRun != nil {
		cancelRun()
	}
	e.wg.Wait()
}

func (e *Engine) loop(ctx context.Context) {
	for ctx.Err() == nil {
		e.pollOnce(ctx)
		if err := e.sleep(ctx, e.Config().PollInterval()); err != nil {
			return
		}
	}
}

func (e *Engine) pollOnce(ctx context.Context) {
	e.mu.Lock()
	if e.fixing {
		e.mu.Unlock()
		return
	}
	cfg := e.cfg
	e.mu.Unlock()

	snap, err := e.driver.Snapshot(ctx)
	if err != nil {
		e.publishStatus(Status{
			State:           StateDisconnected,
			Reason:          ReasonNotConnected,
			Message:         fmt.Sprintf("Ошибка чтения Wi-Fi: %v", err),
			MaxFastAttempts: cfg.FastAttempts,
			UpdatedAt:       e.now(),
		})
		return
	}

	var probe ProbeResult
	if NeedsProbe(snap) {
		probe = e.driver.Probe(ctx, snap)
	}
	state, reason, msg := EvaluateHealth(snap, probe, cfg.TargetSSIDs)

	target := snap.SSID
	if target == "" && len(cfg.TargetSSIDs) > 0 {
		target = cfg.TargetSSIDs[0]
	}

	st := Status{
		State:           state,
		Reason:          reason,
		Message:         msg,
		MaxFastAttempts: cfg.FastAttempts,
		TargetSSID:      target,
		Snapshot:        snap,
		UpdatedAt:       e.now(),
	}
	e.publishStatus(st)

	e.maybeAutoFix(cfg, snap, state)
}

func (e *Engine) maybeAutoFix(cfg Config, snap WifiSnapshot, state State) {
	now := e.now()

	e.mu.Lock()
	if e.fixing {
		e.mu.Unlock()
		return
	}

	switch state {
	case StateHealthy, StateHealthyVPNWarning:
		e.connectingSince = time.Time{}
		e.unhealthySince = time.Time{}
		e.wasHealthySSID = snap.SSID
		e.mu.Unlock()
		return

	case StateDisconnected, StateOtherNetwork:
		e.connectingSince = time.Time{}
		e.unhealthySince = time.Time{}
		e.wasHealthySSID = ""
		e.mu.Unlock()
		return
	}

	if !cfg.AutoFix || now.Before(e.cooldownUntil) {
		e.mu.Unlock()
		return
	}

	var shouldTrigger bool
	var targetSSID string

	switch state {
	case StateConnecting:
		e.unhealthySince = time.Time{}
		if e.connectingSince.IsZero() {
			e.connectingSince = now
		}
		if !now.Before(e.connectingSince.Add(cfg.ConnectTimeout())) {
			shouldTrigger = true
			targetSSID = snap.SSID
			if targetSSID == "" && len(cfg.TargetSSIDs) > 0 {
				targetSSID = cfg.TargetSSIDs[0]
			}
			e.connectingSince = time.Time{}
		}

	case StateUnhealthy:
		e.connectingSince = time.Time{}
		if IsTargetSSID(snap.SSID, cfg.TargetSSIDs) {
			if e.wasHealthySSID == snap.SSID {
				// Сеть уже работала и внезапно отвалилась — не ждём GracePeriod.
				shouldTrigger = true
				targetSSID = snap.SSID
			} else {
				if e.unhealthySince.IsZero() {
					e.unhealthySince = now
				}
				if !now.Before(e.unhealthySince.Add(cfg.GracePeriod())) {
					shouldTrigger = true
					targetSSID = snap.SSID
				}
			}
			if shouldTrigger {
				e.unhealthySince = time.Time{}
				e.wasHealthySSID = ""
			}
		}
	}

	if !shouldTrigger || targetSSID == "" {
		e.mu.Unlock()
		return
	}

	e.startFixLocked(targetSSID, FixModeAuto)
	e.mu.Unlock()
}

// TriggerManualFix запускает восстановление по кнопке пользователя.
func (e *Engine) TriggerManualFix(ssid string) error {
	target := strings.TrimSpace(ssid)

	e.mu.Lock()
	defer e.mu.Unlock()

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
	}

	cfg := e.cfg
	snap := e.status.Snapshot
	if target == "" {
		if snap.LinkState == LinkConnected && snap.SSID != "" {
			target = snap.SSID
		} else if len(cfg.TargetSSIDs) > 0 {
			target = cfg.TargetSSIDs[0]
		}
	}
	if target == "" {
		return errors.New("не указана целевая Wi-Fi сеть")
	}

	e.startFixLocked(target, FixModeManual)
	return nil
}

// StopFix прерывает активную операцию восстановления и ждёт её остановки.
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

func (e *Engine) startFixLocked(targetSSID string, mode FixMode) {
	parentCtx := e.runCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	fixCtx, fixCancel := context.WithCancel(parentCtx)
	doneCh := make(chan struct{})
	e.fixing = true
	e.fixCancel = fixCancel
	e.fixDone = doneCh
	cfg := e.cfg

	e.log.Add(e.now(), "info", fmt.Sprintf("Запуск восстановления (%s) для %s", mode, targetSSID))

	fixer := NewFixer(
		e.driver,
		cfg,
		e.log,
		func(st Status) {
			e.publishStatus(st)
		},
		WithFixerClock(e.now),
		WithFixerSleeper(e.sleep),
		WithFixerConnectPoll(e.connectPoll),
	)

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer close(doneCh)
		finalStatus := fixer.Run(fixCtx, targetSSID, mode)

		e.mu.Lock()
		e.fixing = false
		e.fixCancel = nil
		e.fixDone = nil
		e.cooldownUntil = e.now().Add(e.cfg.Cooldown())
		e.mu.Unlock()

		e.publishStatus(finalStatus)
	}()
}

func (e *Engine) publishStatus(st Status) {
	e.mu.Lock()
	e.status = st
	e.mu.Unlock()

	e.subMu.Lock()
	defer e.subMu.Unlock()
	for _, ch := range e.subscribers {
		select {
		case ch <- st:
		default:
			// Вытесняем устаревший снимок статуса, чтобы не блокировать движок.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- st:
			default:
			}
		}
	}
}

// Status возвращает последний известный статус движка.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// Logs возвращает копию последних записей лога.
func (e *Engine) Logs() []LogEntry {
	return e.log.Entries()
}

// FormatDiagnostics формирует текстовую диагностику (статус + лог) для буфера обмена.
func (e *Engine) FormatDiagnostics() string {
	st := e.Status()
	var sb strings.Builder
	fmt.Fprintf(&sb, "State: %s | Reason: %s | Target: %s\n", st.State, st.Reason, st.TargetSSID)
	fmt.Fprintf(&sb, "Adapter: %s | Link: %s | SSID: %s | BSSID: %s | Signal: %d%%\n",
		st.Snapshot.AdapterName, st.Snapshot.LinkState, st.Snapshot.SSID, st.Snapshot.BSSID, st.Snapshot.Signal)
	fmt.Fprintf(&sb, "IPv4: %v | Gateway: %v | LeaseRemaining: %s\n",
		st.Snapshot.IPv4, st.Snapshot.Gateway, st.Snapshot.LeaseRemaining)
	fmt.Fprintf(&sb, "VPNActive: %v (%s)\n", st.Snapshot.VPNActive, st.Snapshot.VPNName)
	logs := e.log.FormatText()
	if logs != "" {
		sb.WriteString("--- Logs ---\n")
		sb.WriteString(logs)
	}
	return sb.String()
}

// Config возвращает копию текущей конфигурации.
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.cfg
	out.TargetSSIDs = append([]string(nil), e.cfg.TargetSSIDs...)
	return out
}

// UpdateConfig обновляет конфигурацию движка на лету.
func (e *Engine) UpdateConfig(cfg Config) {
	clean := cfg.Sanitize()
	e.mu.Lock()
	e.cfg = clean
	e.mu.Unlock()
}

// Subscribe регистрирует подписчика на обновления статуса.
func (e *Engine) Subscribe() (<-chan Status, func()) {
	ch := make(chan Status, 16)

	e.subMu.Lock()
	id := e.nextSubID
	e.nextSubID++
	e.subscribers[id] = ch
	e.subMu.Unlock()

	cancel := func() {
		e.subMu.Lock()
		if subCh, ok := e.subscribers[id]; ok {
			delete(e.subscribers, id)
			close(subCh)
		}
		e.subMu.Unlock()
	}
	return ch, cancel
}
