//go:build windows

package windows

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"golang.org/x/sys/windows"
)

var _ core.Driver = (*Driver)(nil)

type Driver struct {
	ipconfigPath string
	arpSem       chan struct{}
}

func NewDriver() (*Driver, error) {
	if err := ensureWlanLoaded(); err != nil {
		return nil, err
	}
	if err := ensureIphlpapiLoaded(); err != nil {
		return nil, err
	}
	sysDir, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, fmt.Errorf("получение System32: %w", err)
	}
	return &Driver{
		ipconfigPath: filepath.Join(sysDir, "ipconfig.exe"),
		arpSem:       make(chan struct{}, 1),
	}, nil
}

func (d *Driver) Snapshot(_ context.Context) (core.WifiSnapshot, error) {
	ad, err := readAdapters()
	if err != nil {
		return core.WifiSnapshot{}, err
	}
	wState, err := wlanCurrentState(ad.GUID, ad.HasGUID)
	if err != nil {
		return core.WifiSnapshot{}, err
	}
	return core.WifiSnapshot{
		AdapterName:    ad.FriendlyName,
		LinkState:      wState.LinkState,
		SSID:           wState.SSID,
		BSSID:          wState.BSSID,
		Signal:         wState.Signal,
		IPv4:           ad.IPv4,
		Gateway:        ad.Gateway,
		DNS:            ad.DNS,
		LeaseRemaining: ad.LeaseRemaining,
		VPNActive:      ad.VPNActive,
		VPNName:        ad.VPNName,
	}, nil
}

func (d *Driver) ListProfiles(_ context.Context) ([]string, error) {
	ad, err := readAdapters()
	if err != nil {
		return nil, err
	}
	return wlanListProfiles(ad.GUID, ad.HasGUID)
}

func (d *Driver) Connect(_ context.Context, ssid string) error {
	ad, err := readAdapters()
	if err != nil {
		return err
	}
	return wlanConnect(ssid, ad.GUID, ad.HasGUID)
}

func (d *Driver) Disconnect(_ context.Context) error {
	ad, err := readAdapters()
	if err != nil {
		return err
	}
	return wlanDisconnect(ad.GUID, ad.HasGUID)
}

func (d *Driver) RenewDHCP(ctx context.Context, adapterName string) error {
	return d.runIPConfig(ctx, "/renew", adapterName)
}

func (d *Driver) ReleaseDHCP(ctx context.Context, adapterName string) error {
	return d.runIPConfig(ctx, "/release", adapterName)
}

func (d *Driver) Probe(ctx context.Context, snap core.WifiSnapshot) core.ProbeResult {
	return probeAll(ctx, d.arpSem, snap)
}

func validateAdapterName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fmt.Errorf("пустое имя адаптера")
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("недопустимый префикс в имени адаптера %q", name)
	}
	for _, r := range trimmed {
		if r < 0x20 || r == '*' || r == '?' || r == '"' {
			return fmt.Errorf("недопустимый символ в имени адаптера %q", name)
		}
	}
	return nil
}

func (d *Driver) runIPConfig(ctx context.Context, flag, adapterName string) error {
	if err := validateAdapterName(adapterName); err != nil {
		return fmt.Errorf("отмена ipconfig %s: %w", flag, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(opCtx, d.ipconfigPath, flag, strings.TrimSpace(adapterName))
	cmd.SysProcAttr = &windows.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("ipconfig %s %q: %w (%s)", flag, adapterName, err, msg)
		}
		return fmt.Errorf("ipconfig %s %q: %w", flag, adapterName, err)
	}
	return nil
}
