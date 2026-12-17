//go:build windows

package main

import (
	"image"
	"image/color"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	wmApp       = 0x8001
	wmDestroy   = 0x0002
	wmRButtonUp = 0x0205
	wmLButtonUp = 0x0202
	wmCommand   = 0x0111
	nimAdd      = 0
	nimModify   = 1
	nimDelete   = 2
	nifMessage  = 1
	nifIcon     = 2
	nifTip      = 4
)

type notifyIconData struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

type wndClass struct {
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
}

type point struct{ x, y int32 }
type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

var (
	trayMu   sync.Mutex
	trayNID  notifyIconData
	trayOn   bool
	trayQuit func()
)

// startTray affiche une icône dans la zone de notification (clic droit : journal / quitter).
func startTray(onQuit func()) {
	trayQuit = onQuit
	go func() {
		runtime.LockOSThread()
		u := syscall.NewLazyDLL("user32.dll")
		s := syscall.NewLazyDLL("shell32.dll")
		k := syscall.NewLazyDLL("kernel32.dll")
		hInst, _, _ := k.NewProc("GetModuleHandleW").Call(0)
		cls, _ := syscall.UTF16PtrFromString("OpenDisplaySenderTray")
		wndProc := syscall.NewCallback(func(h, m, wp, lp uintptr) uintptr {
			switch m {
			case wmApp:
				if lp == wmRButtonUp || lp == wmLButtonUp {
					showTrayMenu(h)
				}
				return 0
			case wmCommand:
				switch wp & 0xffff {
				case 1:
					if d := os.Getenv("LOCALAPPDATA"); d != "" {
						exec.Command("notepad.exe", filepath.Join(d, "OpenDisplaySender", "sender.log")).Start()
					}
				case 11, 12, 13, 14:
					setMode(map[uintptr]string{11: "auto", 12: "tcp", 13: "aoa", 14: "wifi"}[wp&0xffff])
				case 2:
					trayRemove()
					if trayQuit != nil {
						trayQuit()
					}
					os.Exit(0)
				}
				return 0
			}
			r, _, _ := u.NewProc("DefWindowProcW").Call(h, m, wp, lp)
			return r
		})
		icon := makeIcon(false)
		wc := wndClass{lpfnWndProc: wndProc, hInstance: hInst, hIcon: icon, lpszClassName: cls}
		u.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&wc)))
		hwnd, _, _ := u.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, 0, hInst, 0)
		trayMu.Lock()
		trayNID = notifyIconData{hWnd: hwnd, uID: 1, uFlags: nifMessage | nifIcon | nifTip, uCallbackMessage: wmApp, hIcon: icon}
		trayNID.cbSize = uint32(unsafe.Sizeof(trayNID))
		copyTip(&trayNID, "OpenDisplay Sender : en attente")
		s.NewProc("Shell_NotifyIconW").Call(nimAdd, uintptr(unsafe.Pointer(&trayNID)))
		trayOn = true
		trayMu.Unlock()
		var mm msg
		for {
			r, _, _ := u.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&mm)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			u.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&mm)))
			u.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&mm)))
		}
	}()
}

func copyTip(n *notifyIconData, t string) {
	u, _ := syscall.UTF16FromString(t)
	if len(u) > 127 {
		u = append(u[:127], 0)
	}
	n.szTip = [128]uint16{}
	copy(n.szTip[:], u)
}

func setTrayStatus(t string) {
	trayMu.Lock()
	defer trayMu.Unlock()
	if !trayOn {
		return
	}
	copyTip(&trayNID, "OpenDisplay Sender : "+t)
	trayNID.hIcon = makeIcon(strings.HasPrefix(t, "connecté"))
	syscall.NewLazyDLL("shell32.dll").NewProc("Shell_NotifyIconW").Call(nimModify, uintptr(unsafe.Pointer(&trayNID)))
}

func trayRemove() {
	trayMu.Lock()
	defer trayMu.Unlock()
	if trayOn {
		syscall.NewLazyDLL("shell32.dll").NewProc("Shell_NotifyIconW").Call(nimDelete, uintptr(unsafe.Pointer(&trayNID)))
	}
}

func showTrayMenu(hwnd uintptr) {
	u := syscall.NewLazyDLL("user32.dll")
	menu, _, _ := u.NewProc("CreatePopupMenu").Call()
	cur := getMode()
	for i, it := range []struct {
		id       uintptr
		m, label string
	}{
		{11, "auto", "Automatique (câble d'abord)"},
		{12, "tcp", "USB — débogage (ADB)"},
		{13, "aoa", "USB — accessoire (sans débogage)"},
		{14, "wifi", "Wi-Fi uniquement"},
	} {
		_ = i
		tx, _ := syscall.UTF16PtrFromString(it.label)
		fl := uintptr(0)
		if it.m == cur {
			fl = 0x8 // MF_CHECKED
		}
		u.NewProc("AppendMenuW").Call(menu, fl, it.id, uintptr(unsafe.Pointer(tx)))
	}
	u.NewProc("AppendMenuW").Call(menu, 0x800, 0, 0) // séparateur
	t1, _ := syscall.UTF16PtrFromString("Ouvrir le journal")
	t2, _ := syscall.UTF16PtrFromString("Quitter")
	u.NewProc("AppendMenuW").Call(menu, 0, 1, uintptr(unsafe.Pointer(t1)))
	u.NewProc("AppendMenuW").Call(menu, 0, 2, uintptr(unsafe.Pointer(t2)))
	var p point
	u.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&p)))
	u.NewProc("SetForegroundWindow").Call(hwnd)
	u.NewProc("TrackPopupMenu").Call(menu, 0, uintptr(p.x), uintptr(p.y), 0, hwnd, 0)
	u.NewProc("DestroyMenu").Call(menu)
}

// makeIcon dessine l'icône (écran + téléphone, pastille verte quand c'est connecté).
func makeIcon(connected bool) uintptr {
	const n = 32
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	inRound := func(x, y, x0, y0, x1, y1, r float64) bool {
		if x < x0 || x > x1 || y < y0 || y > y1 {
			return false
		}
		cx := math.Min(math.Max(x, x0+r), x1-r)
		cy := math.Min(math.Max(y, y0+r), y1-r)
		return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r
	}
	bg := color.NRGBA{0x1d, 0x4e, 0xd8, 255}
	white := color.NRGBA{255, 255, 255, 255}
	dark := color.NRGBA{0x0f, 0x2a, 0x6b, 255}
	ok := color.NRGBA{0x22, 0xc5, 0x5e, 255}
	idle := color.NRGBA{0xf5, 0x9e, 0x0b, 255}
	dot := idle
	if connected {
		dot = ok
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			var c color.NRGBA
			switch {
			case !inRound(fx, fy, 0, 0, n, n, 7):
				continue
			default:
				c = bg
			}
			if inRound(fx, fy, 5, 7, 24, 21, 2) { // écran
				c = white
				if inRound(fx, fy, 7, 9, 22, 19, 1) {
					c = dark
				}
			}
			if fx >= 12 && fx <= 17 && fy >= 21 && fy <= 24 { // pied
				c = white
			}
			if inRound(fx, fy, 10, 24, 19, 26, 1) {
				c = white
			}
			if inRound(fx, fy, 19, 12, 28, 28, 2) { // téléphone
				c = white
				if inRound(fx, fy, 20.5, 14, 26.5, 25.5, 1) {
					c = dark
				}
			}
			if (fx-26)*(fx-26)+(fy-6)*(fy-6) <= 20 { // pastille d'état
				c = dot
			}
			img.SetNRGBA(x, y, c)
		}
	}
	pix := make([]byte, n*n*4)
	for i := 0; i < n*n; i++ {
		c := img.Pix[i*4 : i*4+4]
		a := uint32(c[3])
		pix[i*4+0] = byte(uint32(c[2]) * a / 255)
		pix[i*4+1] = byte(uint32(c[1]) * a / 255)
		pix[i*4+2] = byte(uint32(c[0]) * a / 255)
		pix[i*4+3] = c[3]
	}
	g := syscall.NewLazyDLL("gdi32.dll")
	u := syscall.NewLazyDLL("user32.dll")
	color_, _, _ := g.NewProc("CreateBitmap").Call(n, n, 1, 32, uintptr(unsafe.Pointer(&pix[0])))
	mask, _, _ := g.NewProc("CreateBitmap").Call(n, n, 1, 1, 0)
	ii := struct {
		fIcon    uint32
		xHot     uint32
		yHot     uint32
		hbmMask  uintptr
		hbmColor uintptr
	}{1, 0, 0, mask, color_}
	h, _, _ := u.NewProc("CreateIconIndirect").Call(uintptr(unsafe.Pointer(&ii)))
	return h
}
