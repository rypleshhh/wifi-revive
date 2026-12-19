//go:build windows

package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
	winplatform "github.com/rypleshhh/wifi-revive/internal/platform/windows"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	windowsopts "github.com/wailsapp/wails/v2/pkg/options/windows"
	"golang.org/x/sys/windows"
)

var procMessageBoxW = windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")

func showFatalError(title, msg string) {
	fmt.Fprintf(os.Stderr, "%s: %s\n", title, msg)
	tPtr, err1 := windows.UTF16PtrFromString(title)
	mPtr, err2 := windows.UTF16PtrFromString(msg)
	if err1 != nil || err2 != nil {
		return
	}
	const mbOKIconError = 0x00000010
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(mPtr)), uintptr(unsafe.Pointer(tPtr)), mbOKIconError)
	runtime.KeepAlive(tPtr)
	runtime.KeepAlive(mPtr)
}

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
		showFatalError("WiFi Revive", fmt.Sprintf("Ошибка инициализации драйвера: %v", err))
		os.Exit(1)
	}

	engine := core.NewEngine(driver, cfg)
	app := NewApp(driver, engine, winplatform.NewAutoStart(), cfgPath)
	app.startedMinimized = *minimized

	webViewDataDir := ""
	if cacheDir, err := os.UserCacheDir(); err == nil {
		dir := filepath.Join(cacheDir, "wifi-revive", "webview2")
		if mkErr := os.MkdirAll(dir, 0o700); mkErr == nil {
			webViewDataDir = dir
		}
	}

	assets, err := fs.Sub(embeddedAssets, "frontend")
	if err != nil {
		showFatalError("WiFi Revive", fmt.Sprintf("Ошибка загрузки ресурсов интерфейса: %v", err))
		os.Exit(1)
	}

	err = wails.Run(&options.App{
		Title:       "WiFi Revive",
		Width:       440,
		Height:      660,
		MinWidth:         380,
		MinHeight:        540,
		StartHidden:      *minimized,
		BackgroundColour: &options.RGBA{R: 9, G: 11, B: 14, A: 255},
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
			Theme:               windowsopts.Dark,
		},
	})
	if err != nil {
		showFatalError("WiFi Revive", fmt.Sprintf("Ошибка запуска GUI: %v", err))
		os.Exit(1)
	}
}
