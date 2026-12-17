//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Android Open Accessory sans adb (PROTOCOL.md 2.3), via WinUSB.
// Prérequis : un pilote WinUSB sur une interface du téléphone (mode normal)
// et sur l'interface accessoire (18D1:2D00/2D01), voir install_driver_usb.ps1.

var (
	dllWinUSB        = windows.NewLazySystemDLL("winusb.dll")
	pWinUsbInit      = dllWinUSB.NewProc("WinUsb_Initialize")
	pWinUsbFree      = dllWinUSB.NewProc("WinUsb_Free")
	pWinUsbControl   = dllWinUSB.NewProc("WinUsb_ControlTransfer")
	pWinUsbQueryIf   = dllWinUSB.NewProc("WinUsb_QueryInterfaceSettings")
	pWinUsbQueryPipe = dllWinUSB.NewProc("WinUsb_QueryPipe")
	pWinUsbRead      = dllWinUSB.NewProc("WinUsb_ReadPipe")
	pWinUsbWrite     = dllWinUSB.NewProc("WinUsb_WritePipe")
	pWinUsbPolicy    = dllWinUSB.NewProc("WinUsb_SetPipePolicy")
)

var aoaStrings = []string{
	"OpenDisplay", "OpenDisplay Receiver", "Second display over USB", "1", "https://opendisplay.app", "1",
}

type usbIface struct {
	file    windows.Handle
	h       uintptr
	vid     uint16
	pid     uint16
	path    string
	in, out byte
	maxPkt  int
}

func (u *usbIface) close() {
	if u.h != 0 {
		pWinUsbFree.Call(u.h)
		u.h = 0
	}
	if u.file != 0 && u.file != windows.InvalidHandle {
		windows.CloseHandle(u.file)
		u.file = 0
	}
}

// winusbPaths liste les interfaces WinUSB présentes (chemins + VID/PID).
func winusbPaths() []usbIface {
	var res []usbIface
	root, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Enum\USB`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer root.Close()
	hw, _ := root.ReadSubKeyNames(-1)
	for _, h := range hw {
		var vid, pid uint16
		if _, e := fmt.Sscanf(strings.ToUpper(h), "VID_%04X&PID_%04X", &vid, &pid); e != nil {
			continue
		}
		hk, err := registry.OpenKey(root, h, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		insts, _ := hk.ReadSubKeyNames(-1)
		hk.Close()
		for _, inst := range insts {
			ik, err := registry.OpenKey(root, h+`\`+inst, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			svc, _, _ := ik.GetStringValue("Service")
			ik.Close()
			if !strings.EqualFold(svc, "WINUSB") {
				continue
			}
			pk, err := registry.OpenKey(root, h+`\`+inst+`\Device Parameters`, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			guids, _, _ := pk.GetStringsValue("DeviceInterfaceGUIDs")
			if len(guids) == 0 {
				if g, _, e := pk.GetStringValue("DeviceInterfaceGUID"); e == nil {
					guids = []string{g}
				}
			}
			pk.Close()
			for _, gs := range guids {
				guid, err := windows.GUIDFromString(gs)
				if err != nil {
					continue
				}
				list, err := windows.CM_Get_Device_Interface_List(`USB\`+h+`\`+inst, &guid, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
				if err != nil {
					continue
				}
				for _, p := range list {
					if p != "" {
						res = append(res, usbIface{vid: vid, pid: pid, path: p})
					}
				}
			}
		}
	}
	return res
}

func (u *usbIface) open() error {
	p16, err := windows.UTF16PtrFromString(u.path)
	if err != nil {
		return err
	}
	f, err := windows.CreateFile(p16, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return err
	}
	var h uintptr
	r, _, e := pWinUsbInit.Call(uintptr(f), uintptr(unsafe.Pointer(&h)))
	if r == 0 {
		windows.CloseHandle(f)
		return fmt.Errorf("WinUsb_Initialize: %v", e)
	}
	u.file, u.h = f, h
	return nil
}

func (u *usbIface) control(reqType, req byte, value, index uint16, data []byte) ([]byte, error) {
	pkt := uint64(reqType) | uint64(req)<<8 | uint64(value)<<16 | uint64(index)<<32 | uint64(len(data))<<48
	var n uint32
	var p uintptr
	if len(data) > 0 {
		p = uintptr(unsafe.Pointer(&data[0]))
	}
	r, _, e := pWinUsbControl.Call(u.h, uintptr(pkt), p, uintptr(len(data)), uintptr(unsafe.Pointer(&n)), 0)
	if r == 0 {
		return nil, fmt.Errorf("transfert de contrôle: %v", e)
	}
	return data[:n], nil
}

func (u *usbIface) setTimeout(pipe byte, ms uint32) {
	pWinUsbPolicy.Call(u.h, uintptr(pipe), 3, 4, uintptr(unsafe.Pointer(&ms)))
}

// startAccessory envoie la séquence AOA (GET_PROTOCOL, chaînes, START).
func (u *usbIface) startAccessory() error {
	u.setTimeout(0, 2000)
	v, err := u.control(0xC0, 51, 0, 0, make([]byte, 2))
	if err != nil || len(v) < 2 {
		return fmt.Errorf("GET_PROTOCOL: %v", err)
	}
	if int(v[0])|int(v[1])<<8 < 1 {
		return errors.New("AOA non pris en charge")
	}
	for i, s := range aoaStrings {
		if _, err := u.control(0x40, 52, 0, uint16(i), append([]byte(s), 0)); err != nil {
			return fmt.Errorf("SEND_STRING %d: %w", i, err)
		}
	}
	if _, err := u.control(0x40, 53, 0, 0, nil); err != nil {
		return fmt.Errorf("START: %w", err)
	}
	return nil
}

// findBulk trouve les points d'accès bulk de l'interface ouverte.
func (u *usbIface) findBulk() error {
	var desc [9]byte
	r, _, e := pWinUsbQueryIf.Call(u.h, 0, uintptr(unsafe.Pointer(&desc[0])))
	if r == 0 {
		return fmt.Errorf("QueryInterfaceSettings: %v", e)
	}
	if !(desc[5] == 0xFF && desc[6] == 0xFF) { // interface accessoire : classe FF, sous-classe FF
		return fmt.Errorf("ce n'est pas l'interface accessoire (classe %02x/%02x)", desc[5], desc[6])
	}
	n := int(desc[4])
	for i := 0; i < n; i++ {
		var pi struct {
			typ  uint32
			id   byte
			_    byte
			maxp uint16
			ivl  byte
			_    [3]byte
		}
		r, _, _ := pWinUsbQueryPipe.Call(u.h, 0, uintptr(i), uintptr(unsafe.Pointer(&pi)))
		if r == 0 || pi.typ != 2 { // 2 = bulk
			continue
		}
		if pi.id&0x80 != 0 {
			u.in = pi.id
		} else {
			u.out = pi.id
		}
		u.maxPkt = int(pi.maxp)
	}
	if u.in == 0 || u.out == 0 {
		return errors.New("interface accessoire sans points d'accès bulk")
	}
	u.setTimeout(u.in, 1000)
	u.setTimeout(u.out, 5000)
	return nil
}

func isAccessoryPID(pid uint16) bool { return pid == 0x2D00 || pid == 0x2D01 }

// openAOA ouvre un tube USB accessoire (bascule le téléphone si nécessaire).
func openAOA(timeout time.Duration) (net.Conn, error) {
	find := func(acc bool) *usbIface {
		for _, c := range winusbPaths() {
			c := c
			if (c.vid == 0x18D1 && isAccessoryPID(c.pid)) != acc {
				continue
			}
			if err := c.open(); err != nil {
				continue
			}
			if acc {
				if err := c.findBulk(); err != nil {
					c.close()
					continue
				}
			}
			return &c
		}
		return nil
	}
	if a := find(true); a != nil {
		return newAoaConn(a), nil
	}
	started := false
	for _, c := range winusbPaths() {
		c := c
		if c.vid == 0x18D1 && isAccessoryPID(c.pid) {
			continue
		}
		if err := c.open(); err != nil {
			continue
		}
		err := c.startAccessory()
		c.close()
		if err == nil {
			logf("AOA: mode accessoire demandé à %04x:%04x", c.vid, c.pid)
			started = true
			break
		}
		logf("AOA: %04x:%04x n'a pas répondu: %v", c.vid, c.pid, err)
	}
	if !started {
		return nil, errors.New("aucun téléphone avec pilote WinUSB (voir install_driver_usb.ps1)")
	}
	dl := time.Now().Add(timeout)
	for time.Now().Before(dl) {
		time.Sleep(300 * time.Millisecond)
		if a := find(true); a != nil {
			return newAoaConn(a), nil
		}
	}
	return nil, errors.New("accessoire introuvable après la bascule (pilote WinUSB pour 18D1:2D00/2D01 ?)")
}

type aoaConn struct {
	u    *usbIface
	mu   sync.Mutex
	buf  []byte
	rdl  time.Time
	done bool
}

func newAoaConn(u *usbIface) *aoaConn { return &aoaConn{u: u} }

func (c *aoaConn) Read(b []byte) (int, error) {
	for len(c.buf) == 0 {
		if c.done {
			return 0, io.EOF
		}
		if !c.rdl.IsZero() && time.Now().After(c.rdl) {
			return 0, timeoutErr{}
		}
		tmp := make([]byte, 16384)
		var n uint32
		r, _, e := pWinUsbRead.Call(c.u.h, uintptr(c.u.in), uintptr(unsafe.Pointer(&tmp[0])), uintptr(len(tmp)), uintptr(unsafe.Pointer(&n)), 0)
		if r == 0 {
			if en, ok := e.(windows.Errno); ok && (en == windows.ERROR_SEM_TIMEOUT || en == windows.ERROR_TIMEOUT) {
				continue
			}
			c.done = true
			return 0, fmt.Errorf("lecture accessoire: %v", e)
		}
		c.buf = append(c.buf, tmp[:n]...)
	}
	n := copy(b, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *aoaConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	const chunk = 64 * 1024
	for i := 0; i < len(b); i += chunk {
		end := i + chunk
		if end > len(b) {
			end = len(b)
		}
		var n uint32
		r, _, e := pWinUsbWrite.Call(c.u.h, uintptr(c.u.out), uintptr(unsafe.Pointer(&b[i])), uintptr(end-i), uintptr(unsafe.Pointer(&n)), 0)
		if r == 0 {
			return i, fmt.Errorf("écriture accessoire: %v", e)
		}
	}
	if len(b) > 0 && c.u.maxPkt > 0 && len(b)%c.u.maxPkt == 0 { // paquet de longueur nulle
		var n uint32
		pWinUsbWrite.Call(c.u.h, uintptr(c.u.out), 0, 0, uintptr(unsafe.Pointer(&n)), 0)
	}
	return len(b), nil
}

func (c *aoaConn) Close() error                       { c.done = true; c.u.close(); return nil }
func (c *aoaConn) LocalAddr() net.Addr                { return aoaAddr{} }
func (c *aoaConn) RemoteAddr() net.Addr               { return aoaAddr{} }
func (c *aoaConn) SetDeadline(t time.Time) error      { c.rdl = t; return nil }
func (c *aoaConn) SetReadDeadline(t time.Time) error  { c.rdl = t; return nil }
func (c *aoaConn) SetWriteDeadline(t time.Time) error { return nil }

type aoaAddr struct{}

func (aoaAddr) Network() string { return "usb" }
func (aoaAddr) String() string  { return "usb-accessory" }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "délai dépassé" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }
