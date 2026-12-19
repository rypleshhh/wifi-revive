//go:build windows

package windows

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"golang.org/x/sys/windows"
)

const (
	trayUID = 1

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	wmNull          = 0x0000
	wmDestroy       = 0x0002
	wmContextMenu = 0x007B
	wmLButtonUp   = 0x0202
	wmRButtonUp   = 0x0205
	wmApp         = 0x8000

	wmTrayCallback = wmApp + 1
	wmTrayUpdate   = wmApp + 2
	wmTrayQuit     = wmApp + 3

	mfString    = 0x00000000
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800

	tpmLeftAlign   = 0x0000
	tpmBottomAlign = 0x0020
	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	menuCmdOpen = 1
	menuCmdFix  = 2
	menuCmdAuto = 3
	menuCmdQuit = 4
)

var (
	shell32             = windows.NewLazySystemDLL("shell32.dll")
	kernel32            = windows.NewLazySystemDLL("kernel32.dll")
	procShellNotifyIcon = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandle = kernel32.NewProc("GetModuleHandleW")

	procRegisterClassEx     = user32.NewProc("RegisterClassExW")
	procUnregisterClass     = user32.NewProc("UnregisterClassW")
	procCreateWindowEx      = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProc       = user32.NewProc("DefWindowProcW")
	procGetMessage          = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessage     = user32.NewProc("DispatchMessageW")
	procPostMessage         = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procRegisterWindowMsg   = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenu          = user32.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
)

type notifyIconData struct {
	CbSize           uint32
	HWnd             windows.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	HWnd    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type TrayCallbacks struct {
	OnShow          func()
	OnFix           func()
	OnStopFix       func()
	OnToggleAutoFix func()
	OnQuit          func()
}

type TrayState struct {
	State   core.State
	Tooltip string
	Fixing  bool
	AutoFix bool
}

type Tray struct {
	cb TrayCallbacks

	mu       sync.Mutex
	state    TrayState
	hwnd     windows.Handle
	started  bool
	stopping bool
	done     chan struct{}

	// Поля ниже читаются и пишутся только в выделенном потоке трея.
	icons            map[TrayIconKind]windows.Handle
	wmTaskbarCreated uint32
	iconAdded        bool
	hwndDestroyed    bool
}

var (
	trayWndProcOnce sync.Once
	trayWndProcPtr  uintptr
	trayClassSeq    atomic.Uint64

	trayMapMu sync.RWMutex
	trayByWnd = make(map[windows.Handle]*Tray)
)

func NewTray(cb TrayCallbacks) *Tray {
	return &Tray{
		cb: cb,
		state: TrayState{
			State:   core.StateDisconnected,
			Tooltip: "WiFi Revive",
		},
	}
}

func (t *Tray) Start() error {
	t.mu.Lock()
	if t.started {
		t.mu.Unlock()
		return nil
	}
	if t.stopping {
		t.mu.Unlock()
		return fmt.Errorf("трей останавливается")
	}
	readyCh := make(chan error, 1)
	done := make(chan struct{})
	t.started = true
	t.done = done
	t.mu.Unlock()

	go t.runLoop(readyCh, done)

	if err := <-readyCh; err != nil {
		<-done
		t.mu.Lock()
		t.started = false
		t.stopping = false
		t.hwnd = 0
		t.done = nil
		t.mu.Unlock()
		return err
	}
	return nil
}

func (t *Tray) Update(st TrayState) {
	t.mu.Lock()
	t.state = st
	hwnd := t.hwnd
	stopping := t.stopping
	t.mu.Unlock()

	if hwnd != 0 && !stopping {
		_, _, _ = procPostMessage.Call(uintptr(hwnd), wmTrayUpdate, 0, 0)
	}
}

func (t *Tray) Stop() {
	t.mu.Lock()
	if !t.started {
		t.mu.Unlock()
		return
	}
	done := t.done
	hwnd := t.hwnd
	alreadyStopping := t.stopping
	t.stopping = true
	t.mu.Unlock()

	if !alreadyStopping && hwnd != 0 {
		_, _, _ = procPostMessage.Call(uintptr(hwnd), wmTrayQuit, 0, 0)
	}
	if done != nil {
		<-done
	}

	t.mu.Lock()
	t.started = false
	t.stopping = false
	t.hwnd = 0
	t.done = nil
	t.mu.Unlock()
}

func (t *Tray) currentState() TrayState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

func (t *Tray) isStopping() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopping
}

func (t *Tray) runLoop(readyCh chan<- error, done chan<- struct{}) {
	defer close(done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	t.iconAdded = false
	t.hwndDestroyed = false

	icons := make(map[TrayIconKind]windows.Handle, 4)
	defer func() {
		for _, h := range icons {
			_ = destroyIcon(h)
		}
	}()
	for _, kind := range []TrayIconKind{TrayIconGray, TrayIconGreen, TrayIconYellow, TrayIconRed} {
		pngBytes, err := RenderTrayIconPNG(kind, 32)
		if err != nil {
			readyCh <- err
			return
		}
		h, err := createHICONFromPNG(pngBytes)
		if err != nil {
			readyCh <- err
			return
		}
		icons[kind] = h
	}
	t.icons = icons

	hInstRaw, _, _ := procGetModuleHandle.Call(0)
	hInst := windows.Handle(hInstRaw)

	trayWndProcOnce.Do(func() {
		trayWndProcPtr = syscall.NewCallback(trayWndProc)
	})

	classNameStr := fmt.Sprintf("WiFiReviveTray_%d", trayClassSeq.Add(1))
	className, err := windows.UTF16PtrFromString(classNameStr)
	if err != nil {
		readyCh <- err
		return
	}
	title, err := windows.UTF16PtrFromString("WiFi Revive")
	if err != nil {
		readyCh <- err
		return
	}

	wc := wndClassEx{
		CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		LpfnWndProc:   trayWndProcPtr,
		HInstance:     hInst,
		LpszClassName: className,
	}
	atom, _, regErr := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
	runtime.KeepAlive(&wc)
	runtime.KeepAlive(className)
	if atom == 0 {
		readyCh <- fmt.Errorf("RegisterClassExW: %w", regErr)
		return
	}
	defer func() {
		_, _, _ = procUnregisterClass.Call(uintptr(unsafe.Pointer(className)), uintptr(hInst))
		runtime.KeepAlive(className)
	}()

	tbName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbMsg, _, _ := procRegisterWindowMsg.Call(uintptr(unsafe.Pointer(tbName)))
	runtime.KeepAlive(tbName)
	t.wmTaskbarCreated = uint32(tbMsg)

	// Скрытое top-level окно вместо HWND_MESSAGE: только оно получает TaskbarCreated.
	hwndRaw, _, createErr := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		0,
		0, 0, 0, 0,
		0,
		0,
		uintptr(hInst),
		0,
	)
	runtime.KeepAlive(className)
	runtime.KeepAlive(title)
	if hwndRaw == 0 {
		readyCh <- fmt.Errorf("CreateWindowExW: %w", createErr)
		return
	}
	hwnd := windows.Handle(hwndRaw)

	trayMapMu.Lock()
	trayByWnd[hwnd] = t
	trayMapMu.Unlock()
	defer func() {
		trayMapMu.Lock()
		delete(trayByWnd, hwnd)
		trayMapMu.Unlock()
	}()
	defer func() {
		if !t.hwndDestroyed {
			_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		}
	}()

	t.mu.Lock()
	if t.stopping {
		t.mu.Unlock()
		readyCh <- fmt.Errorf("трей остановлен во время запуска")
		return
	}
	t.hwnd = hwnd
	t.mu.Unlock()

	var addErr error
	for attempt := 0; attempt < 3; attempt++ {
		if t.isStopping() {
			addErr = fmt.Errorf("трей остановлен во время запуска")
			break
		}
		if addErr = t.notifyIcon(hwnd, nimAdd, t.currentState()); addErr == nil {
			break
		}
		if attempt < 2 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if addErr != nil {
		readyCh <- addErr
		return
	}
	t.iconAdded = true
	defer func() {
		if t.iconAdded {
			_ = t.deleteIcon(hwnd)
			t.iconAdded = false
		}
	}()

	readyCh <- nil

	var msg winMsg
	for {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func trayWndProc(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	trayMapMu.RLock()
	t := trayByWnd[hwnd]
	trayMapMu.RUnlock()

	if t == nil {
		ret, _, _ := procDefWindowProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		return ret
	}

	switch msg {
	case wmTrayCallback:
		switch uint32(lParam) {
		case wmLButtonUp:
			dispatchAsync(t.cb.OnShow)
		case wmRButtonUp, wmContextMenu:
			t.showMenu(hwnd)
		}
		return 0

	case wmTrayUpdate:
		_ = t.notifyIcon(hwnd, nimModify, t.currentState())
		return 0

	case wmTrayQuit:
		if t.iconAdded {
			_ = t.deleteIcon(hwnd)
			t.iconAdded = false
		}
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0

	case wmDestroy:
		t.hwndDestroyed = true
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	if t.wmTaskbarCreated != 0 && msg == t.wmTaskbarCreated {
		if err := t.notifyIcon(hwnd, nimAdd, t.currentState()); err == nil {
			t.iconAdded = true
		}
		return 0
	}

	ret, _, _ := procDefWindowProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func (t *Tray) notifyIcon(hwnd windows.Handle, action uint32, st TrayState) error {
	kind := TrayIconForState(st.State)
	hIcon := t.icons[kind]
	nid := notifyIconData{
		CbSize:           uint32(unsafe.Sizeof(notifyIconData{})),
		HWnd:             hwnd,
		UID:              trayUID,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayCallback,
		HIcon:            hIcon,
	}
	tip := st.Tooltip
	if tip == "" {
		tip = "WiFi Revive"
	}
	copyUTF16Tooltip(&nid.SzTip, tip)

	ok, _, err := procShellNotifyIcon.Call(uintptr(action), uintptr(unsafe.Pointer(&nid)))
	runtime.KeepAlive(&nid)
	if ok == 0 {
		return fmt.Errorf("Shell_NotifyIconW(%d): %w", action, err)
	}
	return nil
}

func (t *Tray) deleteIcon(hwnd windows.Handle) error {
	nid := notifyIconData{
		CbSize: uint32(unsafe.Sizeof(notifyIconData{})),
		HWnd:   hwnd,
		UID:    trayUID,
	}
	ok, _, err := procShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	runtime.KeepAlive(&nid)
	if ok == 0 {
		return fmt.Errorf("Shell_NotifyIconW(NIM_DELETE): %w", err)
	}
	return nil
}

func (t *Tray) showMenu(hwnd windows.Handle) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer func() {
		_, _, _ = procDestroyMenu.Call(menu)
	}()

	st := t.currentState()
	appendMenuItem(menu, mfString, menuCmdOpen, "Открыть")
	_, _, _ = procAppendMenu.Call(menu, mfSeparator, 0, 0)

	if st.Fixing {
		appendMenuItem(menu, mfString, menuCmdFix, "Остановить восстановление")
	} else {
		appendMenuItem(menu, mfString, menuCmdFix, "Починить Wi-Fi")
	}

	autoFlags := uintptr(mfString)
	if st.AutoFix {
		autoFlags |= mfChecked
	}
	appendMenuItem(menu, autoFlags, menuCmdAuto, "Авто-фикс")
	_, _, _ = procAppendMenu.Call(menu, mfSeparator, 0, 0)
	appendMenuItem(menu, mfString, menuCmdQuit, "Выход")

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	runtime.KeepAlive(&pt)
	_, _, _ = procSetForegroundWindow.Call(uintptr(hwnd))

	cmd, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmLeftAlign|tpmBottomAlign|tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		uintptr(hwnd),
		0,
	)
	// Сбрасываем фокус меню по документации MSDN для Taskbar Notification Area.
	_, _, _ = procPostMessage.Call(uintptr(hwnd), wmNull, 0, 0)

	switch cmd {
	case menuCmdOpen:
		dispatchAsync(t.cb.OnShow)
	case menuCmdFix:
		if st.Fixing {
			dispatchAsync(t.cb.OnStopFix)
		} else {
			dispatchAsync(t.cb.OnFix)
		}
	case menuCmdAuto:
		dispatchAsync(t.cb.OnToggleAutoFix)
	case menuCmdQuit:
		dispatchAsync(t.cb.OnQuit)
	}
}

func appendMenuItem(menu, flags, id uintptr, label string) {
	text, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	_, _, _ = procAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(text)))
	runtime.KeepAlive(text)
}

func dispatchAsync(fn func()) {
	if fn != nil {
		go fn()
	}
}

func copyUTF16Tooltip(dst *[128]uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	units := utf16.Encode([]rune(s))
	maxLen := len(dst) - 1
	if len(units) > maxLen {
		units = units[:maxLen]
		// Не режем суррогатную пару пополам.
		if len(units) > 0 && units[len(units)-1] >= 0xD800 && units[len(units)-1] <= 0xDBFF {
			units = units[:len(units)-1]
		}
	}
	copy(dst[:], units)
}
