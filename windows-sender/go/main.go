// OpenDisplay sender for Windows (Go port). Speaks OpenDisplay pv 3 to the Android receiver.
// Transports: adb tunnel (USB debugging), Wi-Fi (Bonjour discovery or --wifi IP).
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var startCode = []byte{0, 0, 0, 1}
var audPattern = []byte{0, 0, 1, 9}

const tcpPort = 9000
const maxPayload = 1 << 24
const adbActivity = "com.peetzweg.opendisplay/app.opendisplay.android.ui.MainActivity"

var logFile *os.File

func logf(format string, a ...any) {
	line := time.Now().Format("15:04:05.000") + " " + fmt.Sprintf(format, a...)
	fmt.Fprintln(os.Stderr, line)
	if logFile != nil {
		fmt.Fprintln(logFile, line)
	}
}

func initLog() {
	dir := os.Getenv("LOCALAPPDATA")
	if dir == "" {
		h, _ := os.UserHomeDir()
		dir = h
	}
	dir = filepath.Join(dir, "OpenDisplaySender")
	if os.MkdirAll(dir, 0o755) == nil {
		logFile, _ = os.OpenFile(filepath.Join(dir, "sender.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	}
}

func fileExists(p string) bool { st, err := os.Stat(p); return err == nil && !st.IsDir() }

func nowMs() float64 { return float64(time.Now().UnixNano()) / 1e6 }

// ---- framing ----

type link struct {
	c  net.Conn
	mu sync.Mutex
}

func (l *link) readFrame() ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(l.c, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n > maxPayload {
		return nil, fmt.Errorf("frame too large: %d", n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(l.c, b)
	return b, err
}

func (l *link) sendFrame(p []byte) error {
	buf := make([]byte, 4+len(p))
	binary.BigEndian.PutUint32(buf, uint32(len(p)))
	copy(buf[4:], p)
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.c.Write(buf)
	return err
}

func (l *link) sendJSON(v any) error {
	b, _ := json.Marshal(v)
	return l.sendFrame(b)
}

// ---- Annex B ----

// annexbNALs splits a stream with 3- or 4-byte start codes into NAL payloads.
func annexbNALs(d []byte) [][]byte {
	var starts []int
	for i := 0; ; {
		j := bytes.Index(d[i:], []byte{0, 0, 1})
		if j < 0 {
			break
		}
		starts = append(starts, i+j)
		i += j + 3
	}
	var out [][]byte
	for k, s := range starts {
		end := len(d)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		nal := bytes.TrimRight(d[s+3:end], "\x00")
		if len(nal) > 0 {
			out = append(out, nal)
		}
	}
	return out
}

// wireAU: 4-byte start codes only, AUD (type 9) removed (PROTOCOL.md 5.1).
func wireAU(au []byte) []byte {
	var out []byte
	for _, n := range annexbNALs(au) {
		if n[0]&0x1f == 9 {
			continue
		}
		out = append(out, startCode...)
		out = append(out, n...)
	}
	return out
}

// splitAUs reads r and emits access units, each beginning at an AUD.
func splitAUs(r io.Reader, emit func([]byte) error) error {
	var buf []byte
	tmp := make([]byte, 65536)
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		for {
			a := bytes.Index(buf, audPattern)
			if a < 0 {
				break
			}
			b := bytes.Index(buf[a+len(audPattern):], audPattern)
			if b < 0 {
				break
			}
			b += a + len(audPattern)
			au := append([]byte(nil), buf[a:b]...)
			buf = append([]byte(nil), buf[b:]...)
			if e := emit(au); e != nil {
				return e
			}
		}
		if err != nil {
			return err
		}
	}
}

func telemetry() []byte {
	t := nowMs()
	return []byte(fmt.Sprintf(`{"cap":%.3f,"snd":%.3f}`, t, t))
}

// ---- ffmpeg ----

var toolsDir string

func findFFmpeg() (string, error) {
	if toolsDir != "" {
		p := filepath.Join(toolsDir, "ffmpeg.exe")
		if _, e := os.Stat(p); e == nil {
			return p, nil
		}
	}
	if exe, err := os.Executable(); err == nil {
		for _, n := range []string{"ffmpeg.exe", "ffmpeg"} {
			p := filepath.Join(filepath.Dir(exe), n)
			if st, e := os.Stat(p); e == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("ffmpeg introuvable : place ffmpeg.exe à côté de l'exécutable")
}

type region struct{ x, y, w, h int }

type config struct {
	transport, host, wifi, wifiName, regionArg, source, bitrate string
	port, fps, gop, width, height                               int
	monitorTimeout, discoverTimeout                             time.Duration
	once                                                        bool
}

func ffmpegArgs(c config, w, h int, r *region) ([]string, error) {
	ff, err := findFFmpeg()
	if err != nil {
		return nil, err
	}
	a := []string{ff, "-hide_banner", "-loglevel", "error"}
	if c.source == "test" {
		a = append(a, "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", w, h, c.fps))
	} else {
		a = append(a, "-fflags", "nobuffer", "-f", "gdigrab", "-framerate", strconv.Itoa(c.fps), "-draw_mouse", "1")
		if r != nil {
			a = append(a, "-offset_x", strconv.Itoa(r.x), "-offset_y", strconv.Itoa(r.y),
				"-video_size", fmt.Sprintf("%dx%d", r.w, r.h))
		}
		a = append(a, "-i", "desktop")
	}
	x264 := fmt.Sprintf("aud=1:repeat-headers=1:keyint=%d:min-keyint=%d:scenecut=0", c.gop, c.gop)
	a = append(a, "-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1", w, h, w, h), "-c:v", "libx264", "-preset", "ultrafast",
		"-tune", "zerolatency", "-x264-params", x264, "-b:v", c.bitrate, "-maxrate", c.bitrate,
		"-bufsize", "3M", "-pix_fmt", "yuv420p", "-f", "h264", "-")
	return a, nil
}

// ---- virtual display driver ----

var resRe = regexp.MustCompile(`(?s)<resolution>(.*?)</resolution>`)

func vddDir() string {
	if d := os.Getenv("OPENDISPLAY_VDD_DIR"); d != "" {
		return d
	}
	return `C:\VirtualDisplayDriver`
}
func vddSettings() string { return filepath.Join(vddDir(), "vdd_settings.xml") }

// withResolution returns xml with WxH added, or "" when already listed.
func withResolution(xml string, w, h int) (string, error) {
	for _, b := range resRe.FindAllStringSubmatch(xml, -1) {
		if strings.Contains(b[1], fmt.Sprintf("<width>%d</width>", w)) &&
			strings.Contains(b[1], fmt.Sprintf("<height>%d</height>", h)) {
			return "", nil
		}
	}
	i := strings.LastIndex(xml, "</resolutions>")
	if i < 0 {
		return "", fmt.Errorf("vdd_settings.xml : balise </resolutions> absente")
	}
	blk := fmt.Sprintf("        <resolution>\n            <width>%d</width>\n            <height>%d</height>\n            <refresh_rate>60</refresh_rate>\n        </resolution>\n", w, h)
	return xml[:i] + blk + xml[i:], nil
}

func ensureResolution(w, h int) (bool, error) {
	b, err := os.ReadFile(vddSettings())
	if err != nil {
		return false, err
	}
	nx, err := withResolution(string(b), w, h)
	if err != nil || nx == "" {
		return false, err
	}
	if err := os.WriteFile(vddSettings(), []byte(nx), 0o644); err != nil {
		return false, fmt.Errorf("écriture impossible (%v) : lance le sender une fois en administrateur", err)
	}
	return true, nil
}

func reloadDriver() error {
	f, err := os.OpenFile(`\\.\pipe\MTTVirtualDisplayPipe`, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	u := []byte{}
	for _, r := range "RELOAD_DRIVER" {
		u = append(u, byte(r), 0)
	}
	_, err = f.Write(u)
	return err
}

func pickExtra(mons []monitor, w, h int) *monitor {
	var extra []monitor
	for _, m := range mons {
		if !m.primary {
			extra = append(extra, m)
		}
	}
	if len(extra) == 0 {
		return nil
	}
	for i := range extra {
		if extra[i].w == w && extra[i].h == h {
			return &extra[i]
		}
	}
	return &extra[0]
}

func waitExtra(w, h int, timeout time.Duration) *monitor {
	dl := time.Now().Add(timeout)
	for {
		if m := pickExtra(enumMonitors(), w, h); m != nil || time.Now().After(dl) {
			return m
		}
		time.Sleep(time.Second)
	}
}

// ---- transports ----

func adbConnect(local int) error {
	adb := ""
	if toolsDir != "" {
		if p := filepath.Join(toolsDir, "adb.exe"); fileExists(p) {
			adb = p
		}
	}
	if adb == "" {
		var err error
		if adb, err = exec.LookPath("adb"); err != nil {
			return fmt.Errorf("adb absent du PATH")
		}
	}
	out, err := exec.Command(adb, "devices").Output()
	if err != nil {
		return err
	}
	serial := ""
	for _, ln := range strings.Split(string(out), "\n")[1:] {
		if f := strings.Fields(ln); len(f) == 2 && f[1] == "device" {
			serial = f[0]
			break
		}
	}
	if serial == "" {
		return fmt.Errorf("aucun téléphone en débogage USB (ou autorisation non acceptée)")
	}
	if err := exec.Command(adb, "-s", serial, "forward", fmt.Sprintf("tcp:%d", local), fmt.Sprintf("tcp:%d", tcpPort)).Run(); err != nil {
		return err
	}
	_ = exec.Command(adb, "-s", serial, "shell", "am", "start", "-n", adbActivity).Run()
	time.Sleep(1500 * time.Millisecond)
	logf("adb: téléphone %s prêt, application ouverte", serial)
	return nil
}

func dial(host string, port int) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 10*time.Second)
	if err == nil {
		if t, ok := c.(*net.TCPConn); ok {
			t.SetNoDelay(true)
		}
	}
	return c, err
}

func openTransport(c config) (net.Conn, string, error) {
	var errs []string
	if c.transport == "auto" || c.transport == "tcp" {
		err := adbConnect(c.port)
		if err == nil {
			var conn net.Conn
			if conn, err = dial(c.host, c.port); err == nil {
				return conn, "adb", nil
			}
		}
		if c.transport == "tcp" {
			return nil, "", err
		}
		errs = append(errs, "adb: "+err.Error())
	}
	if c.transport == "auto" || c.transport == "aoa" {
		cn, err := openAOA(6 * time.Second)
		if err == nil {
			return cn, "usb", nil
		}
		if c.transport == "aoa" {
			return nil, "", err
		}
		errs = append(errs, "usb: "+err.Error())
	}
	if c.transport == "auto" || c.transport == "wifi" {
		if c.wifi != "" {
			h, p, ok := strings.Cut(c.wifi, ":")
			port := tcpPort
			if ok {
				port, _ = strconv.Atoi(p)
			}
			conn, err := dial(h, port)
			return conn, "wifi", err
		}
		if cp := wifiCachePath(); cp != "" {
			if b, e := os.ReadFile(cp); e == nil {
				if h, ps, ok := strings.Cut(strings.TrimSpace(string(b)), ":"); ok {
					p, _ := strconv.Atoi(ps)
					if cn, e := net.DialTimeout("tcp", net.JoinHostPort(h, ps), 700*time.Millisecond); e == nil && p > 0 {
						if t, ok := cn.(*net.TCPConn); ok {
							t.SetNoDelay(true)
						}
						return cn, "wifi", nil
					}
				}
			}
		}
		if cn := probeNeighbors(); cn != nil {
			return cn, "wifi", nil
		}
		h, p, err := discover(c.wifiName, c.discoverTimeout)
		if err == nil {
			conn, e := dial(h, p)
			if e == nil {
				if cp := wifiCachePath(); cp != "" {
					os.WriteFile(cp, []byte(net.JoinHostPort(h, strconv.Itoa(p))), 0o644)
				}
			}
			return conn, "wifi", e
		}
		errs = append(errs, "wifi: "+err.Error())
	}
	return nil, "", fmt.Errorf("%s", strings.Join(errs, "; "))
}

// ---- session ----

// dims reads the panel size (current orientation) from a hello message.
func dims(m map[string]any) (int, int) {
	get := func(o map[string]any, k string) (int, bool) { f, ok := o[k].(float64); return int(f), ok }
	if p, ok := m["panel"].(map[string]any); ok {
		w, ok1 := get(p, "pixelsWide")
		h, ok2 := get(p, "pixelsHigh")
		if ok1 && ok2 && w > 0 && h > 0 {
			return w, h
		}
	}
	w, _ := get(m, "pixelsWide")
	h, _ := get(m, "pixelsHigh")
	return w, h
}

// prepareRegion prépare le moniteur virtuel à la taille du receiver et renvoie sa zone (nil si indisponible).
func prepareRegion(c config, rw, rh int) *region {
	if c.source != "screen" || c.regionArg != "" {
		return nil
	}
	w, h := rw-rw%2, rh-rh%2
	if _, err := os.Stat(vddSettings()); err == nil {
		if ch, e := ensureResolution(rw, rh); e != nil {
			logf("VDD: %v", e)
		} else if ch {
			logf("VDD: résolution %dx%d ajoutée, rechargement du pilote", rw, rh)
			if e := reloadDriver(); e != nil {
				logf("VDD: rechargement impossible: %v", e)
			}
			time.Sleep(3 * time.Second)
		}
	} else {
		logf("VDD non installé : lance install_virtual_display.ps1 (une fois)")
		return nil
	}
	if err := setVirtualMode(rw, rh); err != nil {
		logf("mode virtuel: %v", err)
	}
	if m := waitExtra(w, h, c.monitorTimeout); m != nil && m.w == w && m.h == h {
		logf("plein écran : moniteur %s %dx%d à %d,%d", m.name, m.w, m.h, m.x, m.y)
		return &region{m.x, m.y, m.w, m.h}
	}
	logf("moniteur virtuel %dx%d indisponible : recopie de l'écran principal", w, h)
	return nil
}

func initialRegion(c config) *region {
	if c.regionArg == "" {
		return nil
	}
	p := strings.Split(c.regionArg, ",")
	if len(p) != 4 {
		return nil
	}
	v := make([]int, 4)
	for i := range p {
		v[i], _ = strconv.Atoi(p[i])
	}
	return &region{v[0], v[1], v[2], v[3]}
}

func runSession(conn net.Conn, name string, c config) error {
	l := &link{c: conn}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	raw, err := l.readFrame()
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		return fmt.Errorf("pas de hello du receiver (app fermée ou téléphone verrouillé ?) : %w", err)
	}
	var hello map[string]any
	if err := json.Unmarshal(raw, &hello); err != nil || hello["type"] != "hello" {
		return fmt.Errorf("hello attendu, reçu %s", raw)
	}
	override := func(w, h int) (int, int) {
		if c.width > 0 {
			w = c.width
		}
		if c.height > 0 {
			h = c.height
		}
		return w, h
	}
	if c.fps == 0 {
		c.fps = 60
		if f, ok := hello["displayMaxFrameRate"].(float64); ok && f >= 30 && f < 60 {
			c.fps = int(f)
		}
	}
	if c.gop == 0 {
		c.gop = c.fps
	}
	if c.bitrate == "" {
		c.bitrate = "12M"
		if c.fps < 45 {
			c.bitrate = "8M"
		}
	}
	rw, rh := dims(hello)
	if rw == 0 || rh == 0 {
		rw, rh = 1280, 800
	}
	rw, rh = override(rw, rh)
	logf("receiver connecté via %s : %dx%d", name, rw, rh)
	setTrayStatus(fmt.Sprintf("connecté (%s, %dx%d)", name, rw, rh))
	defer setTrayStatus("en attente du téléphone ou du Mac")
	if err := l.sendJSON(map[string]any{"type": "welcome", "pv": 3, "min": 1}); err != nil {
		return err
	}

	var mu sync.Mutex
	var cur *exec.Cmd
	pendW, pendH := 0, 0
	var upgrade *region
	var curReg *region
	curW, curH := 0, 0
	upW, upH := 0, 0

	done := make(chan struct{})
	defer close(done)
	go func() { // control: answer hello/ping, follow rotations
		for {
			f, err := l.readFrame()
			if err != nil {
				logf("liaison receiver terminée : %v", err)
				conn.Close()
				return
			}
			var m map[string]any
			if json.Unmarshal(f, &m) != nil {
				continue
			}
			switch m["type"] {
			case "hello":
				l.sendJSON(map[string]any{"type": "welcome", "pv": 3, "min": 1})
				nw, nh := dims(m)
				if nw > 0 && nh > 0 {
					nw, nh = override(nw, nh)
					mu.Lock()
					pendW, pendH = nw, nh
					if cur != nil {
						cur.Process.Kill()
					}
					mu.Unlock()
					logf("le receiver annonce %dx%d (rotation ou redimensionnement)", nw, nh)
				}
			case "touch":
				x, _ := m["x"].(float64)
				y, _ := m["y"].(float64)
				ph, _ := m["phase"].(string)
				mu.Lock()
				px, py, ok := mapInput(curReg, curW, curH, x, y)
				mu.Unlock()
				if ok {
					injectMouse(ph, px, py)
				}
			case "scroll":
				dx, _ := m["dx"].(float64)
				dy, _ := m["dy"].(float64)
				injectWheel(dx, dy)
			case "ping":
				l.sendJSON(map[string]any{"type": "pong", "t": m["t"], "mt": nowMs()})
			}
		}
	}()
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if l.sendJSON(map[string]any{"type": "ping", "t": nowMs()}) != nil {
					return
				}
			}
		}
	}()

	frames := 0
	t0 := time.Now()
	for {
		mu.Lock()
		if pendW != 0 {
			if pendW != rw || pendH != rh {
				logf("nouvelle taille %dx%d : encodeur relancé", pendW, pendH)
			}
			rw, rh = pendW, pendH
			pendW, pendH = 0, 0
		}
		mu.Unlock()

		mu.Lock()
		reg := initialRegion(c)
		if upgrade != nil && upW == rw && upH == rh {
			reg = upgrade
		} else {
			upgrade = nil
			go func(w, h int) { // préparation en arrière-plan : l'image part tout de suite
				r := prepareRegion(c, w, h)
				mu.Lock()
				defer mu.Unlock()
				if r != nil && rw == w && rh == h && pendW == 0 {
					upgrade, upW, upH = r, w, h
					if cur != nil {
						cur.Process.Kill()
					}
				}
			}(rw, rh)
		}
		mu.Unlock()
		mu.Lock()
		curReg, curW, curH = reg, rw-rw%2, rh-rh%2
		mu.Unlock()
		args, err := ffmpegArgs(c, rw-rw%2, rh-rh%2, reg)
		if err != nil {
			return err
		}
		cmd := exec.Command(args[0], args[1:]...)
		cmd.SysProcAttr = hideWindow()
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		mu.Lock()
		cur = cmd
		if pendW != 0 { // a rotation arrived while starting
			cmd.Process.Kill()
		}
		mu.Unlock()

		err = splitAUs(out, func(au []byte) error {
			body := wireAU(au)
			if len(body) == 0 {
				return nil
			}
			frames++
			if frames == 1 {
				logf("première image envoyée après %d ms", time.Since(t0).Milliseconds())
			}
			return l.sendFrame(append(telemetry(), body...))
		})
		cmd.Process.Kill()
		cmd.Wait()
		mu.Lock()
		cur = nil
		restart := pendW != 0 || (upgrade != nil && upW == rw && upH == rh && reg != upgrade)
		mu.Unlock()
		if !restart {
			logf("session terminée après %d images", frames)
			return err
		}
	}
}

func main() {
	var c config
	flag.StringVar(&c.transport, "transport", "auto", "auto|aoa|tcp|wifi")
	flag.StringVar(&c.host, "host", "127.0.0.1", "hôte du tunnel adb")
	flag.IntVar(&c.port, "port", 19000, "port local du tunnel adb")
	flag.StringVar(&c.wifi, "wifi", "", "IP[:port] du téléphone (sinon découverte Bonjour)")
	flag.StringVar(&c.wifiName, "wifi-name", "", "filtre sur le nom du receiver")
	flag.IntVar(&c.fps, "fps", 0, "images par seconde (0 = cadence max du receiver, plafonnée à 60)")
	flag.StringVar(&c.bitrate, "bitrate", "", "débit vidéo (vide = auto)")
	flag.IntVar(&c.gop, "gop", 0, "images entre deux images clés (0 = auto)")
	flag.StringVar(&c.regionArg, "region", "", "x,y,w,h à capturer")
	flag.IntVar(&c.width, "width", 0, "forcer la largeur")
	flag.IntVar(&c.height, "height", 0, "forcer la hauteur")
	flag.StringVar(&c.source, "source", "screen", "screen|test")
	flag.BoolVar(&c.once, "once", false, "une seule session")
	flag.DurationVar(&c.monitorTimeout, "monitor-timeout", 20*time.Second, "")
	flag.DurationVar(&c.discoverTimeout, "discover-timeout", 8*time.Second, "")
	setmode := flag.String("setmode", "", "test: WxH sur le moniteur virtuel puis quitte")
	flag.Parse()
	initLog()
	if *setmode != "" {
		var w, h int
		fmt.Sscanf(*setmode, "%dx%d", &w, &h)
		logf("setmode %dx%d -> %v", w, h, setVirtualMode(w, h))
		return
	}
	toolsDir = extractTools()
	startTray(nil)
	loadMode(c.transport)

	for {
		c.transport = getMode()
		conn, name, err := openTransport(c)
		if err == nil {
			err = runSession(conn, name, c)
		}
		if err != nil {
			logf("en attente du receiver : %v", err)
		}
		if c.once {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// adbPhoneReady indique si un téléphone en débogage USB est visible.
func adbPhoneReady() bool {
	adb := ""
	if toolsDir != "" && fileExists(filepath.Join(toolsDir, "adb.exe")) {
		adb = filepath.Join(toolsDir, "adb.exe")
	} else if p, err := exec.LookPath("adb"); err == nil {
		adb = p
	} else {
		return false
	}
	cmd := exec.Command(adb, "devices")
	cmd.SysProcAttr = hideWindow()
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, ln := range strings.Split(string(out), "\n")[1:] {
		if strings.HasSuffix(strings.TrimSpace(ln), "\tdevice") {
			return true
		}
	}
	return false
}

// mapInput convertit une position normalisée de la vidéo (bandes noires incluses)
// en pixels du bureau Windows.
func mapInput(reg *region, vw, vh int, x, y float64) (int, int, bool) {
	var sx, sy, sw, sh int
	if reg != nil {
		sx, sy, sw, sh = reg.x, reg.y, reg.w, reg.h
	} else {
		found := false
		for _, mo := range enumMonitors() {
			if mo.primary {
				sx, sy, sw, sh, found = mo.x, mo.y, mo.w, mo.h, true
			}
		}
		if !found {
			return 0, 0, false
		}
	}
	if vw <= 0 || vh <= 0 || sw <= 0 || sh <= 0 {
		return 0, 0, false
	}
	s := float64(vw) / float64(sw)
	if t := float64(vh) / float64(sh); t < s {
		s = t
	}
	cw, ch := float64(sw)*s, float64(sh)*s
	fx := (x*float64(vw) - (float64(vw)-cw)/2) / cw
	fy := (y*float64(vh) - (float64(vh)-ch)/2) / ch
	if fx < 0 {
		fx = 0
	}
	if fy < 0 {
		fy = 0
	}
	if fx > 1 {
		fx = 1
	}
	if fy > 1 {
		fy = 1
	}
	return sx + int(fx*float64(sw-1)), sy + int(fy*float64(sh-1)), true
}

func wifiCachePath() string {
	dir := os.Getenv("LOCALAPPDATA")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "OpenDisplaySender", "last_wifi.txt")
}

// probeNeighbors cherche un receiver sur les voisins ARP (câble direct en adresses link-local,
// sans Wi-Fi ni Bonjour) : tente le port 9000 de chacun, en parallèle.
func probeNeighbors() net.Conn {
	cmd := exec.Command("arp", "-a")
	cmd.SysProcAttr = hideWindow()
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var ips []string
	for _, ln := range strings.Split(string(out), "\n") {
		f := strings.Fields(ln)
		if len(f) >= 3 && f[2] == "dynamic" && !strings.HasSuffix(f[0], ".255") && !strings.HasPrefix(f[0], "224.") && !strings.HasPrefix(f[0], "239.") {
			ips = append(ips, f[0])
		}
	}
	ch := make(chan net.Conn, len(ips))
	for _, ip := range ips {
		go func(ip string) {
			cn, e := net.DialTimeout("tcp", net.JoinHostPort(ip, strconv.Itoa(tcpPort)), 500*time.Millisecond)
			if e != nil {
				ch <- nil
				return
			}
			if t, ok := cn.(*net.TCPConn); ok {
				t.SetNoDelay(true)
			}
			ch <- cn
		}(ip)
	}
	var found net.Conn
	for range ips {
		if cn := <-ch; cn != nil {
			if found == nil {
				found = cn
				logf("receiver trouvé par voisinage réseau : %s", cn.RemoteAddr())
			} else {
				cn.Close()
			}
		}
	}
	return found
}
