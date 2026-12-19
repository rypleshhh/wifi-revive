//go:build windows

package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/rypleshhh/wifi-revive/internal/core"
	winplatform "github.com/rypleshhh/wifi-revive/internal/platform/windows"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	windowsopts "github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend
var embeddedAssets embed.FS

func main() {
	minimized := flag.Bool("minimized", false, "запустить свёрнутым в трей")
	flag.Parse()

	cfgPath, err := core.DefaultConfigPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Предупреждение: путь конфига недоступен: %v\n", err)
	}
	cfg := core.DefaultConfig()
	if cfgPath != "" {
		loaded, loadErr := core.LoadConfig(cfgPath)
		if loadErr != nil {
			fmt.Fprintf(os.Stderr, "Предупреждение: ошибка загрузки конфига: %v\n", loadErr)
		} else {
			cfg = loaded
		}
	}

	driver, err := winplatform.NewDriver()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка инициализации драйвера: %v\n", err)
		os.Exit(1)
	}

	engine := core.NewEngine(driver, cfg)
	app := NewApp(driver, engine, winplatform.NewAutoStart(), cfgPath)

	webViewDataDir := ""
	if cacheDir, err := os.UserCacheDir(); err == nil {
		dir := filepath.Join(cacheDir, "wifi-revive", "webview2")
		if mkErr := os.MkdirAll(dir, 0o700); mkErr == nil {
			webViewDataDir = dir
		}
	}

	assets, err := fs.Sub(embeddedAssets, "frontend")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка загрузки ресурсов интерфейса: %v\n", err)
		os.Exit(1)
	}

	err = wails.Run(&options.App{
		Title:       "WiFi Revive",
		Width:       440,
		Height:      660,
		MinWidth:    380,
		MinHeight:   540,
		StartHidden: *minimized,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:     app.startup,
		OnBeforeClose: app.beforeClose,
		OnShutdown:    app.shutdown,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "wifi-revive-a7b4f5c1-8d2e-4f93",
			OnSecondInstanceLaunch: app.onSecondInstance,
		},
		Bind: []any{
			app,
		},
		Windows: &windowsopts.Options{
			WebviewUserDataPath: webViewDataDir,
			Theme:               windowsopts.SystemDefault,
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка запуска GUI: %v\n", err)
		os.Exit(1)
	}
}
