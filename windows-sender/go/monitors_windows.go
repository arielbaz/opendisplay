//go:build windows

package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

type monitor struct {
	name       string
	x, y, w, h int
	primary    bool
}

type rect struct{ left, top, right, bottom int32 }
type monitorInfoEx struct {
	size    uint32
	monitor rect
	work    rect
	flags   uint32
	device  [32]uint16
}

func enumMonitors() []monitor {
	var res []monitor
	user32 := syscall.NewLazyDLL("user32.dll")
	enum := user32.NewProc("EnumDisplayMonitors")
	getInfo := user32.NewProc("GetMonitorInfoW")
	cb := syscall.NewCallback(func(h, hdc uintptr, r *rect, _ uintptr) uintptr {
		mi := monitorInfoEx{}
		mi.size = uint32(unsafe.Sizeof(mi))
		getInfo.Call(h, uintptr(unsafe.Pointer(&mi)))
		res = append(res, monitor{
			name: syscall.UTF16ToString(mi.device[:]),
			x:    int(mi.monitor.left), y: int(mi.monitor.top),
			w: int(mi.monitor.right - mi.monitor.left), h: int(mi.monitor.bottom - mi.monitor.top),
			primary: mi.flags&1 != 0,
		})
		return 1
	})
	enum.Call(0, 0, cb, 0)
	return res
}

func hideWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

type devmode struct {
	deviceName    [32]uint16
	specVersion   uint16
	driverVersion uint16
	size          uint16
	driverExtra   uint16
	fields        uint32
	posX, posY    int32
	orientation   uint32
	fixedOutput   uint32
	color, duplex int16
	yRes, ttOpt   int16
	collate       int16
	formName      [32]uint16
	logPixels     uint16
	bitsPerPel    uint32
	pelsW, pelsH  uint32
	dispFlags     uint32
	freq          uint32
	icmMethod     uint32
	icmIntent     uint32
	mediaType     uint32
	ditherType    uint32
	reserved1     uint32
	reserved2     uint32
	panW, panH    uint32
}

var _ [220 - unsafe.Sizeof(devmode{})]byte
var _ [unsafe.Sizeof(devmode{}) - 220]byte

type displayDevice struct {
	cb         uint32
	deviceName [32]uint16
	deviceStr  [128]uint16
	stateFlags uint32
	deviceID   [128]uint16
	deviceKey  [128]uint16
}

// setVirtualMode fixe la résolution du moniteur virtuel (VDD) et le place à droite de l'écran principal.
func setVirtualMode(w, h int) error {
	user32 := syscall.NewLazyDLL("user32.dll")
	enumDev := user32.NewProc("EnumDisplayDevicesW")
	change := user32.NewProc("ChangeDisplaySettingsExW")
	var name *uint16
	var dn string
	for i := uint32(0); i < 32; i++ {
		var dd displayDevice
		dd.cb = uint32(unsafe.Sizeof(dd))
		r, _, _ := enumDev.Call(0, uintptr(i), uintptr(unsafe.Pointer(&dd)), 0)
		if r == 0 {
			break
		}
		if strings.Contains(syscall.UTF16ToString(dd.deviceStr[:]), "Virtual Display Driver") {
			dn = syscall.UTF16ToString(dd.deviceName[:])
			name = &dd.deviceName[0]
			break
		}
	}
	if name == nil {
		return fmt.Errorf("moniteur virtuel introuvable")
	}
	px := 0
	for _, m := range enumMonitors() {
		if m.primary {
			px = m.x + m.w
		}
	}
	var dm devmode
	dm.size = uint16(unsafe.Sizeof(dm))
	dm.fields = 0x20 | 0x80000 | 0x100000 | 0x400000 // position | width | height | (bits ignored)
	dm.fields = 0x20 | 0x80000 | 0x100000
	dm.posX = int32(px)
	dm.pelsW = uint32(w)
	dm.pelsH = uint32(h)
	var codes []int32
	for _, fl := range []uintptr{0x1, 0x0, 0x1 | 0x10000} {
		r, _, _ := change.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&dm)), 0, fl, 0)
		codes = append(codes, int32(r))
		if int32(r) == 0 {
			if fl&0x10000 != 0 {
				change.Call(0, 0, 0, 0, 0)
			}
			return nil
		}
	}
	return fmt.Errorf("ChangeDisplaySettingsEx %s %dx%d: codes %v", dn, w, h, codes)
}

func init() {
	// coordonnées physiques (sinon l'écran est « virtualisé » par le zoom Windows)
	syscall.NewLazyDLL("user32.dll").NewProc("SetProcessDPIAware").Call()
}

// injectMouse déplace le curseur et gère le bouton gauche. phase: began|moved|ended|cancelled.
func injectMouse(phase string, px, py int) {
	u := syscall.NewLazyDLL("user32.dll")
	u.NewProc("SetCursorPos").Call(uintptr(px), uintptr(py))
	me := u.NewProc("mouse_event")
	switch phase {
	case "began":
		me.Call(0x0002, 0, 0, 0, 0) // LEFTDOWN
	case "ended", "cancelled":
		me.Call(0x0004, 0, 0, 0, 0) // LEFTUP
	}
}

func injectWheel(dx, dy float64) {
	me := syscall.NewLazyDLL("user32.dll").NewProc("mouse_event")
	if dy != 0 {
		me.Call(0x0800, 0, 0, uintptr(int32(dy*3)), 0) // WHEEL
	}
	if dx != 0 {
		me.Call(0x1000, 0, 0, uintptr(int32(-dx*3)), 0) // HWHEEL
	}
}
