package core

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadConfigDefaultWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "config.json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig error = %v", err)
	}
	def := DefaultConfig()
	if !reflect.DeepEqual(cfg, def) {
		t.Fatalf("cfg = %+v, want %+v", cfg, def)
	}
}

func TestSaveAndLoadConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wifi-revive", "config.json")
	in := Config{
		TargetSSIDs:         []string{" HSE.Student ", "Dorm2", "HSE.Student", ""},
		AutoFix:             false,
		MinimizeToTray:      false,
		AutoStart:           true,
		FastAttempts:        7,
		FastRetryDelaySec:   3,
		WaitSlotIntervalSec: 15,
		ConnectTimeoutSec:   12,
		GracePeriodSec:      4,
		CooldownSec:         25,
		BSSIDBanSec:         90,
		PollIntervalSec:     5,
	}

	if err := SaveConfig(path, in); err != nil {
		t.Fatalf("SaveConfig error = %v", err)
	}
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig error = %v", err)
	}

	wantSSIDs := []string{"HSE.Student", "Dorm2"}
	if !reflect.DeepEqual(got.TargetSSIDs, wantSSIDs) {
		t.Fatalf("TargetSSIDs = %v, want %v", got.TargetSSIDs, wantSSIDs)
	}
	if got.AutoFix != false || got.AutoStart != true || got.FastAttempts != 7 {
		t.Fatalf("unexpected loaded config: %+v", got)
	}
}

func TestLoadConfigSanitizesInvalidValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"target_ssids":["  "],"fast_attempts":-1,"grace_period_sec":0,"poll_interval_sec":-5}`)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}

	got, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig error = %v", err)
	}
	def := DefaultConfig()
	if !reflect.DeepEqual(got.TargetSSIDs, def.TargetSSIDs) {
		t.Fatalf("TargetSSIDs = %v, want %v", got.TargetSSIDs, def.TargetSSIDs)
	}
	if got.FastAttempts != def.FastAttempts || got.GracePeriodSec != def.GracePeriodSec || got.PollIntervalSec != def.PollIntervalSec {
		t.Fatalf("invalid numeric fields were not sanitized: %+v", got)
	}
}
