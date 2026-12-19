//go:build windows

package windows

import (
	"fmt"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

func TestFormatAutoStartCommand(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "path with spaces",
			input: `C:\Program Files\WiFi Revive\wifi-revive.exe`,
			want:  `"C:\Program Files\WiFi Revive\wifi-revive.exe" --minimized`,
		},
		{
			name:  "path with redundant separators",
			input: `  C:\tools\.\wifi-revive.exe  `,
			want:  `"C:\tools\wifi-revive.exe" --minimized`,
		},
		{
			name:    "empty",
			input:   "",
			wantErr: true,
		},
		{
			name:    "whitespace",
			input:   "   \t ",
			wantErr: true,
		},
		{
			name:    "quote in path",
			input:   `C:\bad"path\app.exe`,
			wantErr: true,
		},
		{
			name:    "newline in path",
			input:   "C:\\bad\npath\\app.exe",
			wantErr: true,
		},
		{
			name:    "nul in path",
			input:   "C:\\bad\x00path\\app.exe",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FormatAutoStartCommand(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAutoStartRegistryRoundTrip(t *testing.T) {
	parentKey := `Software\WiFiReviveTest`
	subName := fmt.Sprintf("run-%d", time.Now().UnixNano())
	fullKey := parentKey + `\` + subName

	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.CURRENT_USER, fullKey)
		// Удаляем родительский тестовый ключ, если он пуст.
		_ = registry.DeleteKey(registry.CURRENT_USER, parentKey)
	})

	exe := `C:\Portable Apps\wifi-revive.exe`
	as := &AutoStart{
		keyPath:   fullKey,
		valueName: "WiFiRevive",
		exePath:   func() (string, error) { return exe, nil },
	}

	readValue := func() string {
		t.Helper()
		k, err := registry.OpenKey(registry.CURRENT_USER, fullKey, registry.QUERY_VALUE)
		if err != nil {
			t.Fatalf("open test key: %v", err)
		}
		defer k.Close()
		val, _, err := k.GetStringValue("WiFiRevive")
		if err != nil {
			t.Fatalf("read test value: %v", err)
		}
		return val
	}

	enabled, err := as.Enabled()
	if err != nil {
		t.Fatalf("initial Enabled(): %v", err)
	}
	if enabled {
		t.Fatal("expected Enabled() == false before SetEnabled(true)")
	}

	if err := as.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	if got, want := readValue(), `"C:\Portable Apps\wifi-revive.exe" --minimized`; got != want {
		t.Fatalf("registry value = %q, want %q", got, want)
	}
	enabled, err = as.Enabled()
	if err != nil || !enabled {
		t.Fatalf("Enabled() = (%v, %v), want (true, nil)", enabled, err)
	}

	// Проверяем обновление пути после переноса portable exe.
	exe = `D:\New Folder\wifi-revive.exe`
	if err := as.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) after move: %v", err)
	}
	if got, want := readValue(), `"D:\New Folder\wifi-revive.exe" --minimized`; got != want {
		t.Fatalf("updated registry value = %q, want %q", got, want)
	}

	if err := as.SetEnabled(false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	enabled, err = as.Enabled()
	if err != nil || enabled {
		t.Fatalf("Enabled() after disable = (%v, %v), want (false, nil)", enabled, err)
	}

	if err := as.SetEnabled(false); err != nil {
		t.Fatalf("second SetEnabled(false): %v", err)
	}
}
