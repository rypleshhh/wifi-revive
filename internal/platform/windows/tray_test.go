//go:build windows

package windows

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
)

func TestTrayStructSizes(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("struct size assertions target amd64")
	}
	tests := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{name: "notifyIconData", got: unsafe.Sizeof(notifyIconData{}), want: 976},
		{name: "wndClassEx", got: unsafe.Sizeof(wndClassEx{}), want: 80},
		{name: "winMsg", got: unsafe.Sizeof(winMsg{}), want: 48},
		{name: "winPoint", got: unsafe.Sizeof(winPoint{}), want: 8},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("%s = %d, want %d", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestTrayIconForState(t *testing.T) {
	tests := []struct {
		state core.State
		want  TrayIconKind
	}{
		{core.StateHealthy, TrayIconGreen},
		{core.StateVPNWarning, TrayIconYellow},
		{core.StateConnecting, TrayIconYellow},
		{core.StateFixing, TrayIconYellow},
		{core.StateWaitingSlot, TrayIconYellow},
		{core.StateUnhealthy, TrayIconRed},
		{core.StateDisconnected, TrayIconGray},
		{core.StateOtherNetwork, TrayIconGray},
		{core.State("unknown"), TrayIconGray},
	}
	for _, tc := range tests {
		if got := TrayIconForState(tc.state); got != tc.want {
			t.Fatalf("TrayIconForState(%q) = %v, want %v", tc.state, got, tc.want)
		}
	}
}

func TestRenderTrayIconsAndHICON(t *testing.T) {
	for _, kind := range []TrayIconKind{TrayIconGray, TrayIconGreen, TrayIconYellow, TrayIconRed} {
		data, err := RenderTrayIconPNG(kind, 32)
		if err != nil {
			t.Fatalf("RenderTrayIconPNG(%v): %v", kind, err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("png.Decode(%v): %v", kind, err)
		}
		if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
			t.Fatalf("bounds = %v, want 32x32", b)
		}

		ico := EncodeICOFromPNG(data, 32)
		wantHeader := []byte{0, 0, 1, 0, 1, 0}
		if len(ico) != 22+len(data) || !bytes.Equal(ico[:6], wantHeader) {
			t.Fatalf("invalid ICO header/len for kind %v: len=%d header=%v", kind, len(ico), ico[:6])
		}

		h, err := createHICONFromPNG(data)
		if err != nil {
			t.Fatalf("createHICONFromPNG(%v): %v", kind, err)
		}
		if h == 0 {
			t.Fatalf("createHICONFromPNG(%v) returned nil handle", kind)
		}
		if err := destroyIcon(h); err != nil {
			t.Fatalf("destroyIcon(%v): %v", kind, err)
		}
	}
}

func TestCopyUTF16Tooltip(t *testing.T) {
	var buf [128]uint16

	copyUTF16Tooltip(&buf, "WiFi Revive")
	if got := decodeZUTF16(buf[:]); got != "WiFi Revive" {
		t.Fatalf("ASCII tooltip = %q", got)
	}

	copyUTF16Tooltip(&buf, "Сеть HSE.Student работает")
	if got := decodeZUTF16(buf[:]); got != "Сеть HSE.Student работает" {
		t.Fatalf("Cyrillic tooltip = %q", got)
	}

	long := strings.Repeat("A", 200)
	copyUTF16Tooltip(&buf, long)
	if buf[127] != 0 {
		t.Fatal("expected trailing NUL terminator")
	}
	if got := decodeZUTF16(buf[:]); len(got) != 127 {
		t.Fatalf("truncated len = %d, want 127", len(got))
	}

	// 126 символов + эмодзи (2 UTF-16 code units): суррогатная пара не должна разрезаться.
	surrogate := strings.Repeat("x", 126) + "🟢"
	copyUTF16Tooltip(&buf, surrogate)
	if buf[127] != 0 {
		t.Fatal("expected trailing NUL terminator for surrogate case")
	}
	if buf[126] != 0 {
		t.Fatalf("expected high surrogate to be dropped, got 0x%04x", buf[126])
	}
}

func decodeZUTF16(in []uint16) string {
	for i, v := range in {
		if v == 0 {
			return string(utf16.Decode(in[:i]))
		}
	}
	return string(utf16.Decode(in))
}

func TestEncodeMultiICOFromPNGs(t *testing.T) {
	sizes := []int{16, 32, 48, 256}
	images := make([]ICOImage, 0, len(sizes))
	for _, sz := range sizes {
		data, err := RenderTrayIconPNG(TrayIconGreen, sz)
		if err != nil {
			t.Fatalf("RenderTrayIconPNG(%d): %v", sz, err)
		}
		images = append(images, ICOImage{Size: sz, PNG: data})
	}

	ico, err := EncodeMultiICOFromPNGs(images)
	if err != nil {
		t.Fatalf("EncodeMultiICOFromPNGs: %v", err)
	}
	if reserved := binary.LittleEndian.Uint16(ico[0:2]); reserved != 0 {
		t.Fatalf("reserved = %d, want 0", reserved)
	}
	if typ := binary.LittleEndian.Uint16(ico[2:4]); typ != 1 {
		t.Fatalf("type = %d, want 1", typ)
	}
	if count := binary.LittleEndian.Uint16(ico[4:6]); count != uint16(len(sizes)) {
		t.Fatalf("count = %d, want %d", count, len(sizes))
	}

	wantOffset := uint32(6 + 16*len(sizes))
	for i, img := range images {
		entry := ico[6+16*i : 6+16*(i+1)]
		wantDim := byte(img.Size)
		if img.Size == 256 {
			wantDim = 0
		}
		if entry[0] != wantDim || entry[1] != wantDim {
			t.Fatalf("entry %d dims = (%d,%d), want (%d,%d)", i, entry[0], entry[1], wantDim, wantDim)
		}
		gotLen := binary.LittleEndian.Uint32(entry[8:12])
		gotOff := binary.LittleEndian.Uint32(entry[12:16])
		if gotLen != uint32(len(img.PNG)) || gotOff != wantOffset {
			t.Fatalf("entry %d len/off = (%d,%d), want (%d,%d)", i, gotLen, gotOff, len(img.PNG), wantOffset)
		}
		if !bytes.Equal(ico[gotOff:gotOff+gotLen], img.PNG) {
			t.Fatalf("entry %d payload mismatch", i)
		}
		wantOffset += gotLen
	}

	invalidCases := []struct {
		name string
		in   []ICOImage
	}{
		{name: "empty slice", in: nil},
		{name: "size zero", in: []ICOImage{{Size: 0, PNG: []byte{1}}}},
		{name: "size too big", in: []ICOImage{{Size: 257, PNG: []byte{1}}}},
		{name: "empty png", in: []ICOImage{{Size: 32, PNG: nil}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := EncodeMultiICOFromPNGs(tc.in); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestTrayLifecycle(t *testing.T) {
	tray := NewTray(TrayCallbacks{})
	if err := tray.Start(); err != nil {
		t.Fatalf("Start(): %v", err)
	}

	tray.Update(TrayState{
		State:   core.StateHealthy,
		Tooltip: "WiFi Revive — HSE.Student",
		AutoFix: true,
	})
	tray.Update(TrayState{
		State:   core.StateFixing,
		Tooltip: "WiFi Revive — Восстановление",
		Fixing:  true,
		AutoFix: true,
	})

	done := make(chan struct{})
	go func() {
		tray.Stop()
		tray.Stop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop() timed out")
	}
}

func TestTrayConcurrentStartStop(t *testing.T) {
	tray := NewTray(TrayCallbacks{})
	if err := tray.Start(); err != nil {
		t.Fatalf("first Start(): %v", err)
	}
	if err := tray.Start(); err != nil {
		t.Fatalf("idempotent second Start(): %v", err)
	}

	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				tray.Stop()
			}()
		}
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent Stop() timed out")
	}

	// Повторный Start и одновременный Stop не должны приводить к deadlock/race.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = tray.Start()
	}()
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		tray.Stop()
	}()

	raceDone := make(chan struct{})
	go func() {
		wg.Wait()
		tray.Stop()
		close(raceDone)
	}()

	select {
	case <-raceDone:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent Start()/Stop() timed out")
	}
}
