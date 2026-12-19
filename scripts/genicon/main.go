//go:build windows

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	winplatform "github.com/rypleshhh/wifi-revive/internal/platform/windows"
)

func main() {
	outPath := flag.String("out", "app.ico", "путь выходного .ico файла")
	size := flag.Int("size", 128, "размер иконки в пикселях")
	flag.Parse()

	pngBytes, err := winplatform.RenderTrayIconPNG(winplatform.TrayIconGreen, *size)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка рендера иконки: %v\n", err)
		os.Exit(1)
	}
	ico := winplatform.EncodeICOFromPNG(pngBytes, *size)

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка создания каталога: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, ico, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка записи %s: %v\n", *outPath, err)
		os.Exit(1)
	}
}
