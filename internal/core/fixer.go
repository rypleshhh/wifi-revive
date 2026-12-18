package core

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

const defaultConnectPollInterval = 500 * time.Millisecond

// BSSIDTracker отслеживает временно проблемные точки доступа.
type BSSIDTracker struct {
	mu     sync.Mutex
	banned map[string]time.Time
}

// NewBSSIDTracker создаёт трекер BSSID.
func NewBSSIDTracker() *BSSIDTracker {
	return &BSSIDTracker{
		banned: make(map[string]time.Time),
	}
}

func normalizeBSSID(bssid string) string {
	return strings.ToLower(strings.TrimSpace(bssid))
}

// Ban временно исключает BSSID до указанного момента времени.
func (t *BSSIDTracker) Ban(bssid string, until time.Time) {
	norm := normalizeBSSID(bssid)
	if norm == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.banned[norm] = until
}

// IsBanned проверяет, действует ли бан на точку доступа в момент now.
func (t *BSSIDTracker) IsBanned(bssid string, now time.Time) bool {
	norm := normalizeBSSID(bssid)
	if norm == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	until, ok := t.banned[norm]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(t.banned, norm)
		return false
	}
	return true
}

// PickBest выбирает лучшую незабаненную BSSID с приоритетом отличной от avoid.
func (t *BSSIDTracker) PickBest(candidates []BSSIDInfo, avoid string, now time.Time) string {
	avoidNorm := normalizeBSSID(avoid)
	bestOther := BSSIDInfo{Signal: -1}
	bestAvoid := BSSIDInfo{Signal: -1}

	for _, c := range candidates {
		norm := normalizeBSSID(c.BSSID)
		if norm == "" || t.IsBanned(norm, now) {
			continue
		}
		if avoidNorm != "" && norm == avoidNorm {
			if bestAvoid.BSSID == "" || c.Signal > bestAvoid.Signal {
				bestAvoid = BSSIDInfo{BSSID: norm, Signal: c.Signal, Channel: c.Channel}
			}
			continue
		}
		if bestOther.BSSID == "" || c.Signal > bestOther.Signal {
			bestOther = BSSIDInfo{BSSID: norm, Signal: c.Signal, Channel: c.Channel}
		}
	}

	if bestOther.BSSID != "" {
		return bestOther.BSSID
	}
	if bestAvoid.BSSID != "" {
		return bestAvoid.BSSID
	}

	// Если все кандидаты временно в бане, выбираем точку с лучшим сигналом.
	bestAny := BSSIDInfo{Signal: -1}
	for _, c := range candidates {
		norm := normalizeBSSID(c.BSSID)
		if norm == "" {
			continue
		}
		if bestAny.BSSID == "" || c.Signal > bestAny.Signal {
			bestAny = BSSIDInfo{BSSID: norm, Signal: c.Signal, Channel: c.Channel}
		}
	}
	return bestAny.BSSID
}

// FixerOption настраивает внутренние примитивы Fixer для тестирования.
type FixerOption func(*Fixer)

// WithFixerClock подменяет источник времени для Fixer.
func WithFixerClock(fn func() time.Time) FixerOption {
	return func(f *Fixer) {
		if fn != nil {
			f.now = fn
		}
	}
}

// WithFixerSleeper подменяет ожидание с поддержкой отмены контекста.
func WithFixerSleeper(fn func(context.Context, time.Duration) error) FixerOption {
	return func(f *Fixer) {
		if fn != nil {
			f.sleep = fn
		}
	}
}

// WithFixerConnectPoll задаёт интервал опроса состояния при ожидании L2/GracePeriod.
func WithFixerConnectPoll(d time.Duration) FixerOption {
	return func(f *Fixer) {
		if d > 0 {
			f.connectPoll = d
		}
	}
}

// Fixer реализует двухфазный алгоритм восстановления Wi-Fi (802.1X + DHCP).
type Fixer struct {
	driver      Driver
	cfg         Config
	log         *LogBuffer
	tracker     *BSSIDTracker
	onUpdate    func(Status)
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error
	connectPoll time.Duration
}

// NewFixer создаёт экземпляр двухфазного восстановителя.
func NewFixer(driver Driver, cfg Config, log *LogBuffer, onUpdate func(Status), opts ...FixerOption) *Fixer {
	if log == nil {
		log = NewLogBuffer(0)
	}
	f := &Fixer{
		driver:      driver,
		cfg:         cfg.Sanitize(),
		log:         log,
		tracker:     NewBSSIDTracker(),
		onUpdate:    onUpdate,
		now:         time.Now,
		sleep:       sleepWithContext,
		connectPoll: defaultConnectPollInterval,
	}
	for _, opt := range opts {
		opt(f)
	}
	return f
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (f *Fixer) emit(st Status) {
	st.UpdatedAt = f.now()
	if f.onUpdate != nil {
		f.onUpdate(st)
	}
}

func (f *Fixer) addLog(level, msg string) {
	f.log.Add(f.now(), level, msg)
}

func (f *Fixer) inspect(ctx context.Context, targetSSID string) (WifiSnapshot, State, UnhealthyReason, string, error) {
	snap, err := f.driver.Snapshot(ctx)
	if err != nil {
		return WifiSnapshot{}, StateDisconnected, ReasonNotConnected, "Ошибка чтения состояния адаптера", err
	}
	var probe ProbeResult
	if NeedsProbe(snap) {
		probe = f.driver.Probe(ctx, snap)
	}
	state, reason, msg := EvaluateHealth(snap, probe, []string{targetSSID})
	return snap, state, reason, msg, nil
}

// Run выполняет восстановление подключения к targetSSID.
func (f *Fixer) Run(ctx context.Context, targetSSID string, mode FixMode) Status {
	targetSSID = strings.TrimSpace(targetSSID)
	if targetSSID == "" {
		return Status{
			State:           StateUnhealthy,
			Reason:          ReasonNoProfile,
			Message:         "Не задан целевой SSID",
			MaxFastAttempts: f.cfg.FastAttempts,
			UpdatedAt:       f.now(),
		}
	}

	snap, _, reason, msg, err := f.inspect(ctx, targetSSID)
	if err != nil {
		f.addLog("error", fmt.Sprintf("Сбой чтения адаптера: %v", err))
		return Status{
			State:           StateUnhealthy,
			Reason:          ReasonNotConnected,
			Message:         err.Error(),
			MaxFastAttempts: f.cfg.FastAttempts,
			TargetSSID:      targetSSID,
			UpdatedAt:       f.now(),
		}
	}

	if snap.LinkState != LinkConnected || snap.SSID != targetSSID {
		hasProf, profErr := f.driver.HasProfile(ctx, targetSSID)
		if profErr != nil {
			f.addLog("error", fmt.Sprintf("Не удалось проверить профиль %s: %v", targetSSID, profErr))
		} else if !hasProf {
			noProfMsg := fmt.Sprintf("Профиль %s не сохранён в системе. Подключись один раз вручную через Wi-Fi.", targetSSID)
			f.addLog("warn", noProfMsg)
			st := Status{
				State:           StateUnhealthy,
				Reason:          ReasonNoProfile,
				Message:         noProfMsg,
				MaxFastAttempts: f.cfg.FastAttempts,
				TargetSSID:      targetSSID,
				Snapshot:        snap,
				UpdatedAt:       f.now(),
			}
			f.emit(st)
			return st
		}
	}

	var lastFailedBSSID string
	dhcpFailsOnCurrentBSSID := 0
	lastReason := reason
	lastMsg := msg
	lastSnap := snap

	for attempt := 1; attempt <= f.cfg.FastAttempts; attempt++ {
		if ctx.Err() != nil {
			return f.cancelledStatus(targetSSID, lastSnap)
		}

		sr := f.runOneStep(ctx, targetSSID, attempt, f.cfg.FastAttempts, lastFailedBSSID, dhcpFailsOnCurrentBSSID, true)
		lastSnap = sr.snap
		lastReason = sr.reason
		lastMsg = sr.msg
		lastFailedBSSID = sr.lastFailedBSSID
		dhcpFailsOnCurrentBSSID = sr.dhcpFails
		if sr.done {
			return sr.status
		}
		if ctx.Err() != nil {
			return f.cancelledStatus(targetSSID, lastSnap)
		}

		if attempt < f.cfg.FastAttempts {
			if err := f.sleep(ctx, f.cfg.FastRetryDelay()); err != nil {
				return f.cancelledStatus(targetSSID, lastSnap)
			}
		}
	}

	if mode == FixModeAuto {
		finalMsg := fmt.Sprintf("Авто-фикс исчерпал %d попыток: %s", f.cfg.FastAttempts, lastMsg)
		f.addLog("warn", finalMsg)
		st := Status{
			State:           StateUnhealthy,
			Reason:          lastReason,
			Message:         finalMsg,
			Attempt:         f.cfg.FastAttempts,
			MaxFastAttempts: f.cfg.FastAttempts,
			TargetSSID:      targetSSID,
			Snapshot:        lastSnap,
		}
		f.emit(st)
		return st
	}

	// В ручном режиме переходим в щадящее ожидание слота до успеха или остановки.
	f.addLog("info", fmt.Sprintf("Быстрые попытки исчерпаны, перехожу в режим ожидания слота (каждые %d с)", f.cfg.WaitSlotIntervalSec))
	waitAttempt := 0
	for ctx.Err() == nil {
		waitAttempt++
		stWait := Status{
			State:           StateWaitingSlot,
			Reason:          lastReason,
			Message:         fmt.Sprintf("Ждём слот в сети (%s)", lastMsg),
			Phase:           "wait",
			Attempt:         waitAttempt,
			MaxFastAttempts: f.cfg.FastAttempts,
			TargetSSID:      targetSSID,
			Snapshot:        lastSnap,
		}
		f.emit(stWait)

		if err := f.sleep(ctx, f.cfg.WaitSlotInterval()); err != nil {
			return f.cancelledStatus(targetSSID, lastSnap)
		}

		sr := f.runOneStep(ctx, targetSSID, waitAttempt, f.cfg.FastAttempts, lastFailedBSSID, dhcpFailsOnCurrentBSSID, false)
		lastSnap = sr.snap
		lastReason = sr.reason
		lastMsg = sr.msg
		lastFailedBSSID = sr.lastFailedBSSID
		dhcpFailsOnCurrentBSSID = sr.dhcpFails
		if sr.done {
			return sr.status
		}
	}

	return f.cancelledStatus(targetSSID, lastSnap)
}

type stepResult struct {
	status          Status
	snap            WifiSnapshot
	reason          UnhealthyReason
	msg             string
	lastFailedBSSID string
	dhcpFails       int
	done            bool
}

func (f *Fixer) runOneStep(
	ctx context.Context,
	targetSSID string,
	attempt int,
	maxFast int,
	lastFailedBSSID string,
	dhcpFails int,
	allowQuickRenew bool,
) stepResult {
	snap, state, reason, msg, err := f.inspect(ctx, targetSSID)
	if err != nil {
		f.addLog("error", fmt.Sprintf("Попытка %d: ошибка чтения состояния: %v", attempt, err))
		return stepResult{snap: snap, reason: ReasonNotConnected, msg: err.Error(), lastFailedBSSID: lastFailedBSSID, dhcpFails: dhcpFails}
	}

	if IsHealthyState(state) {
		st := Status{
			State:           state,
			Reason:          ReasonNone,
			Message:         msg,
			Attempt:         attempt,
			MaxFastAttempts: maxFast,
			TargetSSID:      targetSSID,
			Snapshot:        snap,
		}
		f.emit(st)
		f.addLog("info", fmt.Sprintf("Сеть %s восстановлена", targetSSID))
		return stepResult{status: st, snap: snap, reason: ReasonNone, msg: msg, lastFailedBSSID: lastFailedBSSID, done: true}
	}

	// Фаза 1: L2 / 802.1X — адаптер не подключён к целевой сети.
	if snap.LinkState != LinkConnected || snap.SSID != targetSSID {
		f.emit(Status{
			State:           StateFixing,
			Reason:          reason,
			Message:         fmt.Sprintf("Попытка %d: подключаемся к %s (802.1X)...", attempt, targetSSID),
			Phase:           "wifi",
			Attempt:         attempt,
			MaxFastAttempts: maxFast,
			TargetSSID:      targetSSID,
			Snapshot:        snap,
		})

		if snap.LinkState == LinkConnecting {
			f.addLog("info", "Сброс зависшего подключения Wi-Fi")
			_ = f.driver.Disconnect(ctx)
		}

		bssids, scanErr := f.driver.ScanBSSIDs(ctx, targetSSID)
		if scanErr != nil {
			f.addLog("warn", fmt.Sprintf("Не удалось просканировать BSSID: %v", scanErr))
		}
		preferred := f.tracker.PickBest(bssids, lastFailedBSSID, f.now())

		f.addLog("info", fmt.Sprintf("Попытка %d: подключение к %s (BSSID=%s)", attempt, targetSSID, valueOrAny(preferred)))
		if err := f.driver.Connect(ctx, targetSSID, preferred); err != nil {
			f.addLog("warn", fmt.Sprintf("Ошибка запуска подключения: %v", err))
			if preferred != "" {
				f.tracker.Ban(preferred, f.now().Add(f.cfg.BSSIDBanDuration()))
				lastFailedBSSID = preferred
			}
			return stepResult{snap: snap, reason: ReasonAuthStuck, msg: fmt.Sprintf("Не удалось начать подключение: %v", err), lastFailedBSSID: lastFailedBSSID}
		}

		connectedSnap, ok := f.waitForLink(ctx, targetSSID)
		if !ok {
			if ctx.Err() != nil {
				return stepResult{snap: snap, reason: ReasonAuthStuck, msg: "Отменено пользователем", lastFailedBSSID: lastFailedBSSID}
			}
			failedBSSID := preferred
			if failedBSSID == "" {
				failedBSSID = connectedSnap.BSSID
			}
			if failedBSSID != "" {
				f.tracker.Ban(failedBSSID, f.now().Add(f.cfg.BSSIDBanDuration()))
				lastFailedBSSID = failedBSSID
			}
			f.addLog("warn", fmt.Sprintf("Таймаут 802.1X на %s, сбрасываю подключение", valueOrAny(failedBSSID)))
			_ = f.driver.Disconnect(ctx)
			return stepResult{snap: connectedSnap, reason: ReasonAuthStuck, msg: "Нет ответа от точки доступа / 802.1X", lastFailedBSSID: lastFailedBSSID}
		}

		// Даём Windows/драйверу короткое время на получение DHCP без лишнего сброса.
		graceSnap, graceState, graceReason, graceMsg, healthy := f.waitForGrace(ctx, targetSSID)
		if healthy {
			st := Status{
				State:           graceState,
				Reason:          ReasonNone,
				Message:         graceMsg,
				Attempt:         attempt,
				MaxFastAttempts: maxFast,
				TargetSSID:      targetSSID,
				Snapshot:        graceSnap,
			}
			f.emit(st)
			f.addLog("info", fmt.Sprintf("Сеть %s подключена и работает", targetSSID))
			return stepResult{status: st, snap: graceSnap, reason: ReasonNone, msg: graceMsg, lastFailedBSSID: lastFailedBSSID, done: true}
		}
		if ctx.Err() != nil {
			return stepResult{snap: graceSnap, reason: graceReason, msg: graceMsg, lastFailedBSSID: lastFailedBSSID}
		}

		// L2 поднялся, но DHCP не выдал рабочий адрес — переходим в Фазу 2 на этой же попытке.
		snap = graceSnap
		reason = graceReason
		msg = graceMsg
	}

	// Фаза 2: L3 / DHCP — точка подключена, но IP/шлюз/DNS нерабочие.
	if dhcpFails >= 2 {
		badBSSID := snap.BSSID
		if badBSSID != "" {
			f.tracker.Ban(badBSSID, f.now().Add(f.cfg.BSSIDBanDuration()))
			lastFailedBSSID = badBSSID
		}
		f.addLog("warn", fmt.Sprintf("DHCP не отвечает 2 раза подряд на BSSID=%s, меняю точку", valueOrAny(badBSSID)))
		_ = f.driver.Disconnect(ctx)
		return stepResult{snap: snap, reason: reason, msg: "DHCP не отвечает на текущей точке доступа", lastFailedBSSID: lastFailedBSSID}
	}

	f.emit(Status{
		State:           StateFixing,
		Reason:          reason,
		Message:         fmt.Sprintf("Попытка %d: обновление DHCP (%s)...", attempt, msg),
		Phase:           "dhcp",
		Attempt:         attempt,
		MaxFastAttempts: maxFast,
		TargetSSID:      targetSSID,
		Snapshot:        snap,
	})

	useQuickOnly := allowQuickRenew && attempt == 1 && reason != ReasonAPIPA && reason != ReasonNoIP
	if useQuickOnly {
		f.addLog("info", fmt.Sprintf("Попытка %d: быстрый DHCP renew на %s", attempt, snap.AdapterName))
		if err := f.driver.RenewDHCP(ctx, snap.AdapterName); err != nil {
			f.addLog("warn", fmt.Sprintf("Ошибка DHCP renew: %v", err))
		}
	} else {
		f.addLog("info", fmt.Sprintf("Попытка %d: полный сброс DHCP (release + renew) на %s", attempt, snap.AdapterName))
		if err := f.driver.ReleaseDHCP(ctx, snap.AdapterName); err != nil {
			f.addLog("warn", fmt.Sprintf("Ошибка DHCP release: %v", err))
		}
		if err := f.driver.RenewDHCP(ctx, snap.AdapterName); err != nil {
			f.addLog("warn", fmt.Sprintf("Ошибка DHCP renew: %v", err))
		}
	}

	afterSnap, afterState, afterReason, afterMsg, err := f.inspect(ctx, targetSSID)
	if err != nil {
		return stepResult{snap: snap, reason: reason, msg: err.Error(), lastFailedBSSID: lastFailedBSSID, dhcpFails: dhcpFails + 1}
	}
	if IsHealthyState(afterState) {
		st := Status{
			State:           afterState,
			Reason:          ReasonNone,
			Message:         afterMsg,
			Attempt:         attempt,
			MaxFastAttempts: maxFast,
			TargetSSID:      targetSSID,
			Snapshot:        afterSnap,
		}
		f.emit(st)
		f.addLog("info", fmt.Sprintf("DHCP обновлён, сеть %s работает (IP %s)", targetSSID, afterSnap.IPv4))
		return stepResult{status: st, snap: afterSnap, reason: ReasonNone, msg: afterMsg, lastFailedBSSID: lastFailedBSSID, done: true}
	}

	f.addLog("warn", fmt.Sprintf("Попытка %d: после DHCP состояние всё ещё %s (%s)", attempt, afterState, afterMsg))
	return stepResult{snap: afterSnap, reason: afterReason, msg: afterMsg, lastFailedBSSID: lastFailedBSSID, dhcpFails: dhcpFails + 1}
}

func (f *Fixer) waitForLink(ctx context.Context, targetSSID string) (WifiSnapshot, bool) {
	deadline := f.now().Add(f.cfg.ConnectTimeout())
	for {
		snap, err := f.driver.Snapshot(ctx)
		if err == nil && snap.LinkState == LinkConnected && snap.SSID == targetSSID {
			return snap, true
		}
		if !f.now().Before(deadline) || ctx.Err() != nil {
			return snap, false
		}
		if err := f.sleep(ctx, f.connectPoll); err != nil {
			return snap, false
		}
	}
}

func (f *Fixer) waitForGrace(ctx context.Context, targetSSID string) (WifiSnapshot, State, UnhealthyReason, string, bool) {
	deadline := f.now().Add(f.cfg.GracePeriod())
	for {
		snap, state, reason, msg, err := f.inspect(ctx, targetSSID)
		if err == nil && IsHealthyState(state) {
			return snap, state, reason, msg, true
		}
		if !f.now().Before(deadline) || ctx.Err() != nil {
			return snap, state, reason, msg, false
		}
		if err := f.sleep(ctx, f.connectPoll); err != nil {
			return snap, state, reason, msg, false
		}
	}
}

func (f *Fixer) cancelledStatus(targetSSID string, snap WifiSnapshot) Status {
	st := Status{
		State:           StateUnhealthy,
		Reason:          ReasonNotConnected,
		Message:         "Восстановление остановлено",
		MaxFastAttempts: f.cfg.FastAttempts,
		TargetSSID:      targetSSID,
		Snapshot:        snap,
		UpdatedAt:       f.now(),
	}
	f.emit(st)
	return st
}

func valueOrAny(s string) string {
	if s == "" {
		return "auto"
	}
	return s
}
