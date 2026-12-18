package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config хранит пользовательские настройки и параметры таймингов.
type Config struct {
	TargetSSIDs         []string `json:"target_ssids"`
	AutoFix             bool     `json:"auto_fix"`
	MinimizeToTray      bool     `json:"minimize_to_tray"`
	AutoStart           bool     `json:"auto_start"`
	FastAttempts        int      `json:"fast_attempts"`
	FastRetryDelaySec   int      `json:"fast_retry_delay_sec"`
	WaitSlotIntervalSec int      `json:"wait_slot_interval_sec"`
	ConnectTimeoutSec   int      `json:"connect_timeout_sec"`
	GracePeriodSec      int      `json:"grace_period_sec"`
	CooldownSec         int      `json:"cooldown_sec"`
	BSSIDBanSec         int      `json:"bssid_ban_sec"`
	PollIntervalSec     int      `json:"poll_interval_sec"`
}

// DefaultConfig возвращает конфигурацию с дефолтными таймингами под HSE.Student.
func DefaultConfig() Config {
	return Config{
		TargetSSIDs:         []string{"HSE.Student"},
		AutoFix:             true,
		MinimizeToTray:      true,
		AutoStart:           false,
		FastAttempts:        5,
		FastRetryDelaySec:   2,
		WaitSlotIntervalSec: 10,
		ConnectTimeoutSec:   10,
		GracePeriodSec:      3,
		CooldownSec:         20,
		BSSIDBanSec:         120,
		PollIntervalSec:     2,
	}
}

func (c Config) FastRetryDelay() time.Duration {
	return time.Duration(c.FastRetryDelaySec) * time.Second
}

func (c Config) WaitSlotInterval() time.Duration {
	return time.Duration(c.WaitSlotIntervalSec) * time.Second
}

func (c Config) ConnectTimeout() time.Duration {
	return time.Duration(c.ConnectTimeoutSec) * time.Second
}

func (c Config) GracePeriod() time.Duration {
	return time.Duration(c.GracePeriodSec) * time.Second
}

func (c Config) Cooldown() time.Duration {
	return time.Duration(c.CooldownSec) * time.Second
}

func (c Config) BSSIDBanDuration() time.Duration {
	return time.Duration(c.BSSIDBanSec) * time.Second
}

func (c Config) PollInterval() time.Duration {
	return time.Duration(c.PollIntervalSec) * time.Second
}

// Sanitize приводит некорректные или пустые числовые поля и список SSID к допустимым значениям.
func (c Config) Sanitize() Config {
	def := DefaultConfig()

	cleanSSIDs := make([]string, 0, len(c.TargetSSIDs))
	seen := make(map[string]struct{}, len(c.TargetSSIDs))
	for _, s := range c.TargetSSIDs {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		cleanSSIDs = append(cleanSSIDs, trimmed)
	}
	if len(cleanSSIDs) == 0 {
		c.TargetSSIDs = def.TargetSSIDs
	} else {
		c.TargetSSIDs = cleanSSIDs
	}

	if c.FastAttempts <= 0 {
		c.FastAttempts = def.FastAttempts
	}
	if c.FastRetryDelaySec <= 0 {
		c.FastRetryDelaySec = def.FastRetryDelaySec
	}
	if c.WaitSlotIntervalSec <= 0 {
		c.WaitSlotIntervalSec = def.WaitSlotIntervalSec
	}
	if c.ConnectTimeoutSec <= 0 {
		c.ConnectTimeoutSec = def.ConnectTimeoutSec
	}
	if c.GracePeriodSec <= 0 {
		c.GracePeriodSec = def.GracePeriodSec
	}
	if c.CooldownSec <= 0 {
		c.CooldownSec = def.CooldownSec
	}
	if c.BSSIDBanSec <= 0 {
		c.BSSIDBanSec = def.BSSIDBanSec
	}
	if c.PollIntervalSec <= 0 {
		c.PollIntervalSec = def.PollIntervalSec
	}
	return c
}

// DefaultConfigPath возвращает стандартный путь к файлу настроек пользователя.
func DefaultConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("получение каталога конфигурации: %w", err)
	}
	return filepath.Join(dir, "wifi-revive", "config.json"), nil
}

// LoadConfig читает JSON-конфиг с диска или возвращает DefaultConfig при отсутствии файла.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return Config{}, fmt.Errorf("чтение конфига %s: %w", path, err)
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("разбор конфига %s: %w", path, err)
	}
	return cfg.Sanitize(), nil
}

// SaveConfig атомарно сохраняет конфиг на диск через временный файл.
func SaveConfig(path string, cfg Config) error {
	clean := cfg.Sanitize()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("создание каталога конфига %s: %w", dir, err)
	}

	payload, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return fmt.Errorf("сериализация конфига: %w", err)
	}
	payload = append(payload, '\n')

	tmpFile, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("создание временного файла конфига: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("запись временного файла конфига: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("закрытие временного файла конфига: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("сохранение конфига %s: %w", path, err)
	}
	cleanupTmp = false
	return nil
}
