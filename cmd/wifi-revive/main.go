package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"github.com/rypleshhh/wifi-revive/internal/platform"
)

func main() {
	statusFlag := flag.Bool("status", false, "показать текущее состояние Wi-Fi и результаты проб")
	profilesFlag := flag.Bool("profiles", false, "показать сохранённые профили Wi-Fi")
	fixFlag := flag.Bool("fix", false, "запустить восстановление Wi-Fi")
	waitFlag := flag.Bool("wait", false, "ждать свободный слот после быстрых попыток (с --fix)")
	ssidFlag := flag.String("ssid", "", "целевой SSID")
	jsonFlag := flag.Bool("json", false, "вывести --status в JSON")
	flag.Parse()

	cfg := loadRuntimeConfig()
	targetSSID := resolveTargetSSID(*ssidFlag, cfg)

	driver, err := platform.NewDriver()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка инициализации драйвера: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch {
	case *profilesFlag:
		opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		profiles, err := driver.ListProfiles(opCtx)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Ошибка чтения профилей: %v\n", err)
			os.Exit(1)
		}
		for _, p := range profiles {
			fmt.Println(p)
		}
	case *fixFlag:
		eng := core.NewEngine(driver, cfg)
		eng.SetOnChange(func(st core.Status) {
			if st.State == core.StateFixing || st.State == core.StateWaitingSlot {
				fmt.Printf("[%s] %s (%s)\n", st.State, st.Message, st.Phase)
			}
		})

		res := eng.RunFix(ctx, targetSSID, *waitFlag)
		fmt.Printf("Итог: State=%s | Message=%s\n", res.State, res.Message)
		if !core.IsHealthyState(res.State) {
			os.Exit(2)
		}
	default:
		if err := printStatus(ctx, driver, cfg, *ssidFlag, *jsonFlag); err != nil {
			fmt.Fprintf(os.Stderr, "Ошибка диагностики: %v\n", err)
			os.Exit(1)
		}
		if !*statusFlag && !*jsonFlag {
			fmt.Println("\nПодсказка: --status | --profiles | --fix [--wait]")
		}
	}
}

func loadRuntimeConfig() core.Config {
	path, err := core.DefaultConfigPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Предупреждение: путь конфига недоступен (%v), используются настройки по умолчанию\n", err)
		return core.DefaultConfig()
	}
	cfg, err := core.LoadConfig(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Предупреждение: конфиг не загружен (%v), используются настройки по умолчанию\n", err)
		return core.DefaultConfig()
	}
	return cfg
}

func resolveTargetSSID(explicit string, cfg core.Config) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	return cfg.TargetSSIDs[0]
}

func printStatus(ctx context.Context, driver core.Driver, cfg core.Config, explicitSSID string, asJSON bool) error {
	opCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	snap, err := driver.Snapshot(opCtx)
	if err != nil {
		return err
	}
	var probe core.ProbeResult
	if core.NeedsProbe(snap) {
		probe = driver.Probe(opCtx, snap)
	}
	targets := cfg.TargetSSIDs
	if s := strings.TrimSpace(explicitSSID); s != "" {
		targets = []string{s}
	}
	state, msg := core.EvaluateHealth(snap, probe, targets)

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"state":    state,
			"message":  msg,
			"snapshot": snap,
			"probe":    probe,
		})
	}

	fmt.Printf("State:      %s\nMessage:    %s\nAdapter:    %s\nLink:       %s\nSSID:       %s\nBSSID:      %s (%d%%)\nIPv4:       %v\nGateway:    %v\nDNS:        %v\nLeaseLeft:  %s\nVPNActive:  %v (%s)\nProbes:     GatewayARP=%v | WifiDNS=%v | ExternalOK=%v\n",
		state, msg, snap.AdapterName, snap.LinkState, snap.SSID, snap.BSSID, snap.Signal,
		snap.IPv4, snap.Gateway, snap.DNS, snap.LeaseRemaining, snap.VPNActive, snap.VPNName,
		probe.GatewayARP, probe.WifiDNS, probe.ExternalOK)
	return nil
}
