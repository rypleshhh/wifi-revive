package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	TargetSSIDs    []string `json:"target_ssids"`
	AutoFix        bool     `json:"auto_fix"`
	MinimizeToTray bool     `json:"minimize_to_tray"`
	AutoStart      bool     `json:"auto_start"`
}

func DefaultConfig() Config {
	return Config{
		TargetSSIDs:    []string{"HSE.Student"},
		AutoFix:        true,
		MinimizeToTray: true,
		AutoStart:      false,
	}
}

func (c Config) Sanitize() Config {
	clean := make([]string, 0, len(c.TargetSSIDs))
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
		clean = append(clean, trimmed)
	}
	if len(clean) == 0 {
		c.TargetSSIDs = []string{"HSE.Student"}
	} else {
		c.TargetSSIDs = clean
	}
	return c
}

func DefaultConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("получение каталога конфига: %w", err)
	}
	return filepath.Join(dir, "wifi-revive", "config.json"), nil
}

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

func SaveConfig(path string, cfg Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("создание каталога %s: %w", dir, err)
	}
	payload, err := json.MarshalIndent(cfg.Sanitize(), "", "  ")
	if err != nil {
		return fmt.Errorf("сериализация конфига: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("временный файл конфига: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("запись конфига: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("закрытие конфига: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("сохранение конфига %s: %w", path, err)
	}
	return nil
}
