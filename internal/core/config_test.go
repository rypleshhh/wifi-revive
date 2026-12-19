package core

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestConfigLoadDefaultSaveAndSanitize(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "config.json")
	defCfg, err := LoadConfig(missing)
	if err != nil {
		t.Fatalf("LoadConfig(missing) = %v", err)
	}
	if !reflect.DeepEqual(defCfg, DefaultConfig()) {
		t.Fatalf("got %+v, want %+v", defCfg, DefaultConfig())
	}

	path := filepath.Join(t.TempDir(), "wifi-revive", "config.json")
	in := Config{
		TargetSSIDs:    []string{" HSE.Student ", "Dorm2", "HSE.Student", ""},
		AutoFix:        false,
		MinimizeToTray: true,
		AutoStart:      true,
	}
	if err := SaveConfig(path, in); err != nil {
		t.Fatalf("SaveConfig = %v", err)
	}
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig = %v", err)
	}
	if !reflect.DeepEqual(got.TargetSSIDs, []string{"HSE.Student", "Dorm2"}) || got.AutoFix || !got.AutoStart {
		t.Fatalf("unexpected round-trip config: %+v", got)
	}

	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"target_ssids":["  "]}`), 0o644); err != nil {
		t.Fatalf("WriteFile = %v", err)
	}
	sanitized, err := LoadConfig(badPath)
	if err != nil {
		t.Fatalf("LoadConfig(bad) = %v", err)
	}
	if !reflect.DeepEqual(sanitized.TargetSSIDs, []string{"HSE.Student"}) {
		t.Fatalf("sanitized TargetSSIDs = %v", sanitized.TargetSSIDs)
	}
}
