//go:build windows

package windows

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"runtime"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"golang.org/x/sys/windows"
)

type TrayIconKind int

const (
	TrayIconGray TrayIconKind = iota
	TrayIconGreen
	TrayIconYellow
	TrayIconRed
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
)

func TrayIconForState(state core.State) TrayIconKind {
	switch state {
	case core.StateHealthy:
		return TrayIconGreen
	case core.StateVPNWarning, core.StateConnecting, core.StateFixing, core.StateWaitingSlot:
		return TrayIconYellow
	case core.StateUnhealthy:
		return TrayIconRed
	case core.StateDisconnected, core.StateOtherNetwork:
		return TrayIconGray
	default:
		return TrayIconGray
	}
}

func iconAccentColor(kind TrayIconKind) color.RGBA {
	switch kind {
	case TrayIconGreen:
		return color.RGBA{R: 0x22, G: 0xC5, B: 0x5E, A: 0xFF}
	case TrayIconYellow:
		return color.RGBA{R: 0xF5, G: 0x9E, B: 0x0B, A: 0xFF}
	case TrayIconRed:
		return color.RGBA{R: 0xEF, G: 0x44, B: 0x44, A: 0xFF}
	default:
		return color.RGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF}
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func blendOver(dst, src color.RGBA, alpha float64) color.RGBA {
	a := clamp01(alpha) * float64(src.A) / 255.0
	if a <= 0 {
		return dst
	}
	outA := a + float64(dst.A)/255.0*(1-a)
	if outA <= 0 {
		return color.RGBA{}
	}
	mix := func(d, s uint8) uint8 {
		v := (float64(s)*a + float64(d)*(float64(dst.A)/255.0)*(1-a)) / outA
		return uint8(math.Round(clamp01(v/255.0) * 255.0))
	}
	return color.RGBA{
		R: mix(dst.R, src.R),
		G: mix(dst.G, src.G),
		B: mix(dst.B, src.B),
		A: uint8(math.Round(clamp01(outA) * 255.0)),
	}
}

func RenderTrayIconPNG(kind TrayIconKind, size int) ([]byte, error) {
	if size <= 0 {
		size = 32
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	s := float64(size)
	cx := (s - 1) / 2.0
	cy := (s - 1) / 2.0
	badgeR := s * 0.46

	bg := color.RGBA{R: 0x18, G: 0x1C, B: 0x24, A: 0xFF}
	ring := color.RGBA{R: 0x2E, G: 0x36, B: 0x46, A: 0xFF}
	accent := iconAccentColor(kind)

	// Центр Wi-Fi дуг смещён вниз для визуального баланса внутри круга.
	ox := cx
	oy := s * 0.67
	stroke := math.Max(1.4, s*0.088)
	halfStroke := stroke / 2.0
	dotR := math.Max(1.4, s*0.095)
	arc1R := s * 0.24
	arc2R := s * 0.40
	maxAngle := math.Pi * 0.29 // ~52° от вертикали

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			fx := float64(x)
			fy := float64(y)

			dBadge := math.Hypot(fx-cx, fy-cy)
			bgAlpha := clamp01(badgeR + 0.6 - dBadge)
			if bgAlpha <= 0 {
				continue
			}
			px := blendOver(color.RGBA{}, bg, bgAlpha)

			// Тонкая внешняя рамка для читаемости на тёмной панели задач.
			ringDist := math.Abs(dBadge - (badgeR - s*0.025))
			ringAlpha := clamp01(s*0.032 + 0.5 - ringDist)
			if ringAlpha > 0 {
				px = blendOver(px, ring, ringAlpha*bgAlpha)
			}

			dx := fx - ox
			dy := fy - oy
			dist := math.Hypot(dx, dy)

			fgAlpha := clamp01(dotR + 0.6 - dist)

			if dy < 0 {
				angle := math.Abs(math.Atan2(dx, -dy))
				if angle <= maxAngle+0.12 {
					angFade := clamp01((maxAngle + 0.06 - angle) / 0.14)
					for _, r := range []float64{arc1R, arc2R} {
						radFade := clamp01(halfStroke + 0.6 - math.Abs(dist-r))
						a := radFade * angFade
						if a > fgAlpha {
							fgAlpha = a
						}
					}
				}
			}

			if fgAlpha > 0 {
				px = blendOver(px, accent, fgAlpha)
			}

			img.SetNRGBA(x, y, color.NRGBA{R: px.R, G: px.G, B: px.B, A: px.A})
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("кодирование иконки PNG: %w", err)
	}
	return buf.Bytes(), nil
}

func EncodeICOFromPNG(pngData []byte, size int) []byte {
	var dim byte
	if size > 0 && size < 256 {
		dim = byte(size)
	}
	ico := make([]byte, 22+len(pngData))
	// ICONDIR: reserved=0, type=1 (ICO), count=1.
	binary.LittleEndian.PutUint16(ico[0:2], 0)
	binary.LittleEndian.PutUint16(ico[2:4], 1)
	binary.LittleEndian.PutUint16(ico[4:6], 1)
	// ICONDIRENTRY.
	ico[6] = dim
	ico[7] = dim
	ico[8] = 0
	ico[9] = 0
	binary.LittleEndian.PutUint16(ico[10:12], 1)
	binary.LittleEndian.PutUint16(ico[12:14], 32)
	binary.LittleEndian.PutUint32(ico[14:18], uint32(len(pngData)))
	binary.LittleEndian.PutUint32(ico[18:22], 22)
	copy(ico[22:], pngData)
	return ico
}

type ICOImage struct {
	Size int
	PNG  []byte
}

func EncodeMultiICOFromPNGs(images []ICOImage) ([]byte, error) {
	if len(images) == 0 {
		return nil, fmt.Errorf("пустой список изображений для ICO")
	}
	headerSize := 6 + 16*len(images)
	totalSize := headerSize
	for _, img := range images {
		if img.Size < 1 || img.Size > 256 {
			return nil, fmt.Errorf("недопустимый размер иконки: %d (ожидается 1..256)", img.Size)
		}
		if len(img.PNG) == 0 {
			return nil, fmt.Errorf("пустые данные PNG для размера %d", img.Size)
		}
		totalSize += len(img.PNG)
	}

	ico := make([]byte, totalSize)
	// ICONDIR: reserved=0, type=1 (ICO), count=len(images).
	binary.LittleEndian.PutUint16(ico[0:2], 0)
	binary.LittleEndian.PutUint16(ico[2:4], 1)
	binary.LittleEndian.PutUint16(ico[4:6], uint16(len(images)))

	offset := headerSize
	for i, img := range images {
		var dim byte
		if img.Size < 256 {
			dim = byte(img.Size)
		}
		entry := ico[6+16*i : 6+16*(i+1)]
		entry[0] = dim
		entry[1] = dim
		entry[2] = 0
		entry[3] = 0
		binary.LittleEndian.PutUint16(entry[4:6], 1)
		binary.LittleEndian.PutUint16(entry[6:8], 32)
		binary.LittleEndian.PutUint32(entry[8:12], uint32(len(img.PNG)))
		binary.LittleEndian.PutUint32(entry[12:16], uint32(offset))
		copy(ico[offset:], img.PNG)
		offset += len(img.PNG)
	}
	return ico, nil
}

func createHICONFromPNG(pngData []byte) (windows.Handle, error) {
	if len(pngData) == 0 {
		return 0, fmt.Errorf("пустые данные иконки PNG")
	}
	const (
		isIcon = 1
		icoVer = 0x00030000
	)
	h, _, callErr := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&pngData[0])),
		uintptr(len(pngData)),
		isIcon,
		icoVer,
		0,
		0,
		0,
	)
	runtime.KeepAlive(pngData)
	if h == 0 {
		return 0, fmt.Errorf("CreateIconFromResourceEx: %w", callErr)
	}
	return windows.Handle(h), nil
}

func destroyIcon(h windows.Handle) error {
	if h == 0 {
		return nil
	}
	r, _, callErr := procDestroyIcon.Call(uintptr(h))
	if r == 0 {
		return fmt.Errorf("DestroyIcon: %w", callErr)
	}
	return nil
}
