//go:build windows

package windows

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	defaultAutoStartKeyPath   = `Software\Microsoft\Windows\CurrentVersion\Run`
	defaultAutoStartValueName = "WiFiRevive"
)

type AutoStart struct {
	keyPath   string
	valueName string
	exePath   func() (string, error)
}

func NewAutoStart() *AutoStart {
	return &AutoStart{
		keyPath:   defaultAutoStartKeyPath,
		valueName: defaultAutoStartValueName,
		exePath:   os.Executable,
	}
}

func FormatAutoStartCommand(exePath string) (string, error) {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return "", errors.New("пустой путь к исполняемому файлу")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n\"") {
		return "", fmt.Errorf("недопустимые символы в пути %q", exePath)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("приведение пути %q к абсолютному: %w", trimmed, err)
	}
	return fmt.Sprintf(`"%s" --minimized`, filepath.Clean(abs)), nil
}

func (a *AutoStart) Enabled() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, a.keyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("открытие ключа автозапуска: %w", err)
	}
	defer k.Close()

	val, _, err := k.GetStringValue(a.valueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("чтение значения автозапуска: %w", err)
	}
	return strings.TrimSpace(val) != "", nil
}

func (a *AutoStart) SetEnabled(enabled bool) error {
	if !enabled {
		k, err := registry.OpenKey(registry.CURRENT_USER, a.keyPath, registry.SET_VALUE)
		if err != nil {
			if errors.Is(err, registry.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("открытие ключа автозапуска: %w", err)
		}
		defer k.Close()

		if err := k.DeleteValue(a.valueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("удаление значения автозапуска: %w", err)
		}
		return nil
	}

	exe, err := a.exePath()
	if err != nil {
		return fmt.Errorf("определение пути исполняемого файла: %w", err)
	}
	cmd, err := FormatAutoStartCommand(exe)
	if err != nil {
		return err
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, a.keyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("создание ключа автозапуска: %w", err)
	}
	defer k.Close()

	if cur, _, err := k.GetStringValue(a.valueName); err == nil && cur == cmd {
		return nil
	}
	if err := k.SetStringValue(a.valueName, cmd); err != nil {
		return fmt.Errorf("запись значения автозапуска: %w", err)
	}
	return nil
}
