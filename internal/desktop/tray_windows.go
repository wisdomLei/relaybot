//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Minimal Win32 tray implementation. No external module is used: the icon is
// the system application icon, the window is hidden, and the menu is a native
// popup built with user32.

var (
	user32DLL  = windows.NewLazySystemDLL("user32.dll")
	shell32DLL = windows.NewLazySystemDLL("shell32.dll")

	procRegisterClassEx     = user32DLL.NewProc("RegisterClassExW")
	procCreateWindowEx      = user32DLL.NewProc("CreateWindowExW")
	procDefWindowProc       = user32DLL.NewProc("DefWindowProcW")
	procGetMessage          = user32DLL.NewProc("GetMessageW")
	procTranslateMessage    = user32DLL.NewProc("TranslateMessage")
	procDispatchMessage     = user32DLL.NewProc("DispatchMessageW")
	procPostQuitMessage     = user32DLL.NewProc("PostQuitMessage")
	procDestroyWindow       = user32DLL.NewProc("DestroyWindow")
	procPostMessage         = user32DLL.NewProc("PostMessageW")
	procCreatePopupMenu     = user32DLL.NewProc("CreatePopupMenu")
	procAppendMenu          = user32DLL.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32DLL.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32DLL.NewProc("DestroyMenu")
	procGetCursorPos        = user32DLL.NewProc("GetCursorPos")
	procSetForegroundWindow = user32DLL.NewProc("SetForegroundWindow")
	procLoadIcon            = user32DLL.NewProc("LoadIconW")
	procLoadCursor          = user32DLL.NewProc("LoadCursorW")
	procGetModuleHandle     = kernel32DLL.NewProc("GetModuleHandleW")
	procShellNotifyIcon     = shell32DLL.NewProc("Shell_NotifyIconW")

	trayRegistry sync.Map // map[uintptr]*winTray
	trayClass    = "RelayBotDesktopTrayWindow"
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmCommand       = 0x0111
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B
	wmNull          = 0x0000
	wmApp           = 0x8000
	trayCallbackMsg = wmApp + 1
	idOpenPanel     = 1001
	idOpenDataDir   = 1002
	idOpenLogs      = 1003
	idSettings      = 1004
	idRestart       = 1005
	idExit          = 1006
	nimAdd          = 0
	nimDelete       = 2
	nimSetVersion   = 4
	nifMessage      = 0x00000001
	nifIcon         = 0x00000002
	nifTip          = 0x00000004
	notifyIconVer   = 4
	mfString        = 0x00000000
	mfSeparator     = 0x00000800
	tpmLeftAlign    = 0x0000
	tpmBottomAlign  = 0x0020
	tpmRightButton  = 0x0002
	idiApplication  = 32512
	idcArrow        = 32512
)

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type point struct {
	X int32
	Y int32
}

type windowMessage struct {
	hwnd     windows.HWND
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       point
	_private uint32
}

// notifyIconData mirrors NOTIFYICONDATAW (Vista+ layout, 64-bit: 976 bytes).
type notifyIconData struct {
	cbSize           uint32
	hWnd             windows.HWND
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            windows.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     windows.Handle
}

type winTray struct {
	actions TrayActions

	mu        sync.Mutex
	hwnd      uintptr
	hInstance windows.Handle
	icon      windows.Handle
	nid       notifyIconData
	ready     chan error
	done      chan struct{}
	stopOnce  sync.Once
	loopErr   error
}

func newPlatformTray() (Tray, error) {
	return &winTray{}, nil
}

func (t *winTray) Start(actions TrayActions) error {
	t.actions = actions
	t.ready = make(chan error, 1)
	t.done = make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := t.init(); err != nil {
			t.ready <- err
			close(t.done)
			return
		}
		t.ready <- nil
		t.loop()
		close(t.done)
	}()
	return <-t.ready
}

func (t *winTray) init() error {
	hInstance, _, _ := procGetModuleHandle.Call(0)
	t.hInstance = windows.Handle(hInstance)

	className, err := windows.UTF16PtrFromString(trayClass)
	if err != nil {
		return err
	}
	cursor, _, _ := procLoadCursor.Call(0, idcArrow)
	icon, _, _ := procLoadIcon.Call(0, idiApplication)
	t.icon = windows.Handle(icon)

	windowClass := wndClassEx{
		cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		lpfnWndProc:   windows.NewCallback(trayWndProc),
		hInstance:     t.hInstance,
		hIcon:         t.icon,
		hCursor:       windows.Handle(cursor),
		lpszClassName: className,
	}
	result, _, callErr := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&windowClass)))
	if result == 0 && !errors.Is(callErr, windows.ERROR_CLASS_ALREADY_EXISTS) {
		return fmt.Errorf("register tray window class: %w", callErr)
	}

	hwnd, _, createErr := procCreateWindowEx.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		0,
		0,
		0, 0, 0, 0,
		0,
		0,
		uintptr(t.hInstance),
		0,
	)
	if hwnd == 0 {
		return fmt.Errorf("create tray window: %w", createErr)
	}
	t.hwnd = hwnd
	trayRegistry.Store(hwnd, t)

	t.nid = notifyIconData{
		hWnd:             windows.HWND(hwnd),
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: trayCallbackMsg,
		hIcon:            t.icon,
	}
	t.nid.cbSize = uint32(unsafe.Sizeof(t.nid))
	copy(t.nid.szTip[:], windows.StringToUTF16("RelayBot"))
	if added, _, addErr := procShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid))); added == 0 {
		_ = t.deleteIcon()
		trayRegistry.Delete(hwnd)
		_ = t.destroyWindow()
		if addErr == nil {
			addErr = errors.New("Shell_NotifyIconW returned FALSE")
		}
		return fmt.Errorf("add notification icon: %w", addErr)
	}
	version := t.nid
	version.uVersion = notifyIconVer
	_, _, _ = procShellNotifyIcon.Call(nimSetVersion, uintptr(unsafe.Pointer(&version)))
	return nil
}

func (t *winTray) loop() {
	var message windowMessage
	for {
		result, _, callErr := procGetMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		switch int32(result) {
		case 0:
			t.cleanup()
			return
		case -1:
			t.loopErr = fmt.Errorf("tray message loop: %w", callErr)
			t.cleanup()
			return
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
		_, _, _ = procDispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
	}
}

func (t *winTray) cleanup() {
	_ = t.deleteIcon()
	trayRegistry.Delete(t.hwnd)
	_ = t.destroyWindow()
}

func (t *winTray) deleteIcon() error {
	t.mu.Lock()
	hwnd := t.hwnd
	nid := t.nid
	t.mu.Unlock()
	if hwnd == 0 {
		return nil
	}
	_, _, err := procShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	if err != nil {
		return err
	}
	return nil
}

func (t *winTray) destroyWindow() error {
	t.mu.Lock()
	hwnd := t.hwnd
	t.hwnd = 0
	t.mu.Unlock()
	if hwnd == 0 {
		return nil
	}
	_, _, err := procDestroyWindow.Call(hwnd)
	if err != nil {
		return err
	}
	return nil
}

// Stop removes the icon and tears down the hidden window. It is safe to call
// from any goroutine.
func (t *winTray) Stop() error {
	t.mu.Lock()
	hwnd := t.hwnd
	done := t.done
	t.mu.Unlock()
	t.stopOnce.Do(func() {
		if hwnd != 0 {
			_, _, _ = procPostMessage.Call(hwnd, wmClose, 0, 0)
		}
	})
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return t.loopErr
	case <-time.After(3 * time.Second):
		return errors.New("tray message loop did not stop")
	}
}

func trayWndProc(hwnd uintptr, message uintptr, wparam uintptr, lparam uintptr) uintptr {
	value, ok := trayRegistry.Load(hwnd)
	if !ok {
		return defWindowProc(hwnd, message, wparam, lparam)
	}
	tray := value.(*winTray)
	switch uint32(message) {
	case trayCallbackMsg:
		mouse := uint32(lparam) & 0xffff
		switch mouse {
		case wmRButtonUp, wmContextMenu:
			tray.showMenu(hwnd)
		case wmLButtonDblClk:
			tray.invoke(tray.actions.OpenPanel)
		}
		return 0
	case wmCommand:
		tray.handleCommand(uint32(wparam) & 0xffff)
		return 0
	case wmClose:
		// Remove the icon before the window is destroyed so Explorer does not
		// leave a ghost icon behind.
		_ = tray.deleteIcon()
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		trayRegistry.Delete(hwnd)
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	return defWindowProc(hwnd, message, wparam, lparam)
}

func defWindowProc(hwnd, message, wparam, lparam uintptr) uintptr {
	result, _, _ := procDefWindowProc.Call(hwnd, message, wparam, lparam)
	return result
}

func (t *winTray) showMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer func() { _, _, _ = procDestroyMenu.Call(menu) }()
	t.appendMenu(menu, mfString, idOpenPanel, "打开面板")
	t.appendMenu(menu, mfString, idOpenDataDir, "打开数据目录")
	t.appendMenu(menu, mfString, idOpenLogs, "查看日志")
	t.appendMenu(menu, mfString, idSettings, "设置端口")
	t.appendMenu(menu, mfString, idRestart, "重启")
	t.appendMenu(menu, mfSeparator, 0, "")
	t.appendMenu(menu, mfString, idExit, "退出")

	var cursor point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&cursor)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procTrackPopupMenu.Call(
		menu,
		tpmLeftAlign|tpmBottomAlign|tpmRightButton,
		uintptr(int(cursor.X)),
		uintptr(int(cursor.Y)),
		0,
		hwnd,
		0,
	)
	// Post a benign message so the menu dismisses when clicking elsewhere.
	_, _, _ = procPostMessage.Call(hwnd, wmNull, 0, 0)
}

func (t *winTray) appendMenu(menu, flags, id uintptr, label string) {
	if label == "" {
		_, _, _ = procAppendMenu.Call(menu, flags, id, 0)
		return
	}
	text, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	_, _, _ = procAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(text)))
}

func (t *winTray) handleCommand(id uint32) {
	switch id {
	case idOpenPanel:
		t.invoke(t.actions.OpenPanel)
	case idOpenDataDir:
		t.invoke(t.actions.OpenDataDir)
	case idOpenLogs:
		t.invoke(t.actions.OpenLogs)
	case idSettings:
		t.invoke(t.actions.Settings)
	case idRestart:
		t.invoke(t.actions.Restart)
	case idExit:
		t.invoke(t.actions.Exit)
	}
}

func (t *winTray) invoke(action func()) {
	if action == nil {
		return
	}
	go func() {
		defer func() { _ = recover() }()
		action()
	}()
}
