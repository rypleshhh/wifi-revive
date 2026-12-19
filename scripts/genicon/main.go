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
	size := flag.Int("size", 0, "размер иконки в пикселях (0 — набор 16/32/48/128/256)")
	flag.Parse()

	var sizes []int
	if *size == 0 {
		sizes = []int{16, 32, 48, 128, 256}
	} else {
		if *size < 16 || *size > 256 {
			fmt.Fprintf(os.Stderr, "Недопустимый размер иконки: %d (ожидается 0 или 16..256)\n", *size)
			os.Exit(1)
		}
		sizes = []int{*size}
	}

	images := make([]winplatform.ICOImage, 0, len(sizes))
	for _, sz := range sizes {
		pngBytes, err := winplatform.RenderTrayIconPNG(winplatform.TrayIconGreen, sz)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Ошибка рендера иконки (%dpx): %v\n", sz, err)
			os.Exit(1)
		}
		images = append(images, winplatform.ICOImage{Size: sz, PNG: pngBytes})
	}

	ico, err := winplatform.EncodeMultiICOFromPNGs(images)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка кодирования ICO: %v\n", err)
		os.Exit(1)
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка создания каталога: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, ico, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "Ошибка записи %s: %v\n", *outPath, err)
		os.Exit(1)
	}
}
