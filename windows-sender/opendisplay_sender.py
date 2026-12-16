#!/usr/bin/env python3
"""OpenDisplay sender for Windows.

Speaks the OpenDisplay wire protocol (PROTOCOL.md, pv 3) to the official Android receiver.

Transports:
  aoa  USB-C cable, Android Open Accessory (PROTOCOL.md 2.3). No adb, no USB debugging.
  tcp  127.0.0.1:9000 through `adb forward` (USB debugging on the phone).
  auto tries aoa, then tcp.

Display: the monitor Windows exposes as the extra screen (Virtual Display Driver), captured
with ffmpeg gdigrab. If no extra monitor exists, the primary screen is mirrored.

Run without arguments for the normal loop: it waits for the phone and reconnects forever.
"""
import argparse
import ctypes
import json
import os
import re
import shutil
import socket
import struct
import subprocess
import sys
import threading
import time
from collections import namedtuple

START = b"\x00\x00\x00\x01"
# 3-byte form of the AUD start code; it also matches the 4-byte form (offset 1)
AUD_PATTERN = b"\x00\x00\x01\x09"
MAX_PAYLOAD = 1 << 24
TCP_PORT = 9000

# Android Open Accessory (PROTOCOL.md 2.3). The strings must match accessory_filter.xml.
AOA_VENDOR_ID = 0x18D1
AOA_ACCESSORY_PIDS = (0x2D00, 0x2D01)
AOA_REQ_GET_PROTOCOL, AOA_REQ_SEND_STRING, AOA_REQ_START = 51, 52, 53
AOA_STRINGS = [
    "OpenDisplay",                 # 0 manufacturer
    "OpenDisplay Receiver",        # 1 model
    "Second display over USB",     # 2 description
    "1",                           # 3 version
    "https://opendisplay.app",     # 4 URI
    "1",                           # 5 serial
]
# Interfaces a device must expose before we send it AOA control requests (PROTOCOL.md 2.3)
ANDROID_INTERFACES = ((0xFF, 0x42, 0x01), (0x06, 0x01, 0x01), (0xFF, 0xFF, 0x00))

Monitor = namedtuple("Monitor", "name x y w h primary")


LOG_PATH = os.path.join(os.environ.get("LOCALAPPDATA") or os.path.expanduser("~"),
                        "OpenDisplaySender", "sender.log")


def log(msg):
    line = f"{time.strftime('%H:%M:%S')} {msg}"
    print(line, file=sys.stderr, flush=True)
    try:  # a scheduled task has no console: keep a file to read later
        os.makedirs(os.path.dirname(LOG_PATH), exist_ok=True)
        with open(LOG_PATH, "a", encoding="utf-8") as fh:
            fh.write(line + "\n")
    except OSError:
        pass


def now_ms():
    return time.time() * 1000.0


# ---------------------------------------------------------------- framing

def recv_exact(transport, n):
    buf = bytearray()
    while len(buf) < n:
        chunk = transport.recv(n - len(buf))
        if not chunk:
            raise ConnectionError("receiver closed the connection")
        buf += chunk
    return bytes(buf)


def read_frame(transport):
    (length,) = struct.unpack(">I", recv_exact(transport, 4))
    if length > MAX_PAYLOAD:
        raise ValueError(f"frame too large: {length}")
    return recv_exact(transport, length)


def send_frame(transport, lock, payload):
    data = struct.pack(">I", len(payload)) + payload
    with lock:
        transport.sendall(data)


def send_json(transport, lock, obj):
    send_frame(transport, lock, json.dumps(obj, separators=(",", ":")).encode("utf-8"))


# ---------------------------------------------------------------- video

def split_access_units(chunks):
    """Yield one Annex B access unit per item. Each AU starts at an AUD NAL (type 9)."""
    buf = bytearray()
    for chunk in chunks:
        buf += chunk
        while True:
            first = buf.find(AUD_PATTERN)
            if first < 0:
                break
            second = buf.find(AUD_PATTERN, first + len(AUD_PATTERN))
            if second < 0:
                break
            au = bytes(buf[first:second])
            del buf[:second]
            yield au


def annexb_nals(data):
    """Split an Annex B byte stream (3- or 4-byte start codes) into NAL unit payloads."""
    starts = []
    idx = data.find(b"\x00\x00\x01")
    while idx >= 0:
        starts.append(idx)
        idx = data.find(b"\x00\x00\x01", idx + 3)
    nals = []
    for k, s in enumerate(starts):
        end = starts[k + 1] if k + 1 < len(starts) else len(data)
        # trailing zeros belong to the next (4-byte) start code, not to this NAL
        nal = data[s + 3:end].rstrip(b"\x00")
        if nal:
            nals.append(nal)
    return nals


def wire_access_unit(au):
    """Wire payload for one AU: 4-byte start codes only, AUD removed (PROTOCOL.md 5.1)."""
    out = bytearray()
    for nal in annexb_nals(au):
        if (nal[0] & 0x1F) == 9:
            continue
        out += START + nal
    return bytes(out)


def build_telemetry():
    t = round(now_ms(), 3)
    return json.dumps({"cap": t, "snd": t}, separators=(",", ":")).encode("ascii")


def find_ffmpeg():
    """Prefer an ffmpeg bundled next to the frozen exe, then the one on PATH."""
    candidates = []
    meipass = getattr(sys, "_MEIPASS", None)  # PyInstaller onefile extraction dir
    if meipass:
        candidates += [os.path.join(meipass, "ffmpeg.exe"), os.path.join(meipass, "ffmpeg")]
    exe_dir = os.path.dirname(os.path.abspath(sys.executable))
    candidates.append(os.path.join(exe_dir, "ffmpeg.exe"))
    for path in candidates:
        if os.path.isfile(path):
            return path
    found = shutil.which("ffmpeg")
    if not found:
        raise RuntimeError("ffmpeg introuvable : place ffmpeg.exe à côté de l'exécutable ou dans le PATH")
    return found


def ffmpeg_cmd(args, width, height, region=None):
    if args.source == "test":
        src = ["-f", "lavfi", "-i", f"testsrc2=size={width}x{height}:rate={args.fps}"]
    else:
        src = ["-f", "gdigrab", "-framerate", str(args.fps), "-draw_mouse", "0"]
        if region:
            x, y, w, h = region
            src += ["-offset_x", str(x), "-offset_y", str(y), "-video_size", f"{w}x{h}"]
        src += ["-i", "desktop"]
    x264 = f"aud=1:repeat-headers=1:keyint={args.gop}:min-keyint={args.gop}:scenecut=0"
    return [
        find_ffmpeg(), "-hide_banner", "-loglevel", "error", *src,
        "-vf", f"scale={width}:{height}",
        "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
        "-x264-params", x264,
        "-b:v", args.bitrate, "-maxrate", args.bitrate, "-bufsize", args.bitrate,
        "-pix_fmt", "yuv420p",
        "-f", "h264", "-",
    ]


# ---------------------------------------------------------------- displays

def enumerate_monitors():
    """Monitors Windows currently exposes, with their position in the virtual desktop."""
    if sys.platform != "win32":
        return []
    from ctypes import wintypes

    class RECT(ctypes.Structure):
        _fields_ = [("left", ctypes.c_long), ("top", ctypes.c_long),
                    ("right", ctypes.c_long), ("bottom", ctypes.c_long)]

    class MONITORINFOEXW(ctypes.Structure):
        _fields_ = [("cbSize", wintypes.DWORD), ("rcMonitor", RECT), ("rcWork", RECT),
                    ("dwFlags", wintypes.DWORD), ("szDevice", wintypes.WCHAR * 32)]

    MONITORENUMPROC = ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HMONITOR, wintypes.HDC,
                                         ctypes.POINTER(RECT), wintypes.LPARAM)
    user32 = ctypes.windll.user32
    found = []

    def on_monitor(hmon, _hdc, _rect, _lparam):
        info = MONITORINFOEXW()
        info.cbSize = ctypes.sizeof(info)
        user32.GetMonitorInfoW(hmon, ctypes.byref(info))
        r = info.rcMonitor
        found.append(Monitor(info.szDevice, r.left, r.top, r.right - r.left,
                             r.bottom - r.top, bool(info.dwFlags & 1)))
        return True

    user32.EnumDisplayMonitors(None, None, MONITORENUMPROC(on_monitor), 0)
    return found


def pick_extra_monitor(monitors, want_w, want_h):
    """The extra screen to capture: a non-primary monitor, same size as the panel if possible.

    Returns None when there is no extra monitor (the primary screen is then mirrored).
    """
    extra = [m for m in monitors if not m.primary]
    if not extra:
        return None
    exact = [m for m in extra if (m.w, m.h) == (want_w, want_h)]
    return (exact or extra)[0]


VDD_DIR = r"C:\VirtualDisplayDriver"
VDD_PIPE = r"\\.\pipe\MTTVirtualDisplayPipe"
RESOLUTION_RE = re.compile(r"<resolution>(.*?)</resolution>", re.S)


def vdd_settings_path():
    return os.path.join(os.environ.get("OPENDISPLAY_VDD_DIR", VDD_DIR), "vdd_settings.xml")


def vdd_installed():
    return os.path.exists(vdd_settings_path())


def with_resolution(xml, width, height):
    """New settings XML with the resolution added, or None if it is already listed."""
    for block in RESOLUTION_RE.findall(xml):
        if f"<width>{width}</width>" in block and f"<height>{height}</height>" in block:
            return None
    closing = xml.rfind("</resolutions>")
    if closing < 0:
        raise ValueError("vdd_settings.xml : balise </resolutions> absente")
    block = (
        "        <resolution>\n"
        f"            <width>{width}</width>\n"
        f"            <height>{height}</height>\n"
        "            <refresh_rate>60</refresh_rate>\n"
        "        </resolution>\n"
    )
    return xml[:closing] + block + xml[closing:]


def ensure_resolution(width, height):
    """Make sure the driver offers WxH. True if the settings file changed (reload needed)."""
    path = vdd_settings_path()
    with open(path, "r", encoding="utf-8") as fh:
        xml = fh.read()
    new_xml = with_resolution(xml, width, height)
    if new_xml is None:
        return False
    try:
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(new_xml)
    except PermissionError as exc:
        raise RuntimeError(
            f"écriture impossible dans {path} : lance le sender une fois en administrateur"
        ) from exc
    return True


def reload_driver():
    """Ask the Virtual Display Driver to re-read its settings (UTF-16LE over its named pipe)."""
    with open(VDD_PIPE, "wb", buffering=0) as pipe:
        pipe.write("RELOAD_DRIVER".encode("utf-16-le"))


def wait_for_extra_monitor(width, height, timeout=20.0):
    deadline = time.time() + timeout
    while True:
        mon = pick_extra_monitor(enumerate_monitors(), width, height)
        if mon or time.time() >= deadline:
            return mon
        time.sleep(1.0)


# ---------------------------------------------------------------- transports

class TcpTransport:
    name = "tcp"

    def __init__(self, host, port):
        self.sock = socket.create_connection((host, port), timeout=10)
        self.sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        self.sock.settimeout(None)

    def sendall(self, data):
        self.sock.sendall(data)

    def recv(self, n):
        return self.sock.recv(n)

    def close(self):
        try:
            self.sock.close()
        except OSError:
            pass


class AoaTransport:
    """USB bulk pipe of an accessory-mode Android device (PROTOCOL.md 2.3)."""
    name = "aoa"

    def __init__(self, device, ep_in, ep_out, max_packet, timeout_error, usb_error):
        self.device = device
        self.ep_in = ep_in
        self.ep_out = ep_out
        self.max_packet = max_packet
        self.timeout_error = timeout_error
        self.usb_error = usb_error
        self.buf = bytearray()

    def sendall(self, data):
        chunk = 64 * 1024
        for i in range(0, len(data), chunk):
            self.ep_out.write(data[i:i + chunk], timeout=5000)
        # a write that is a multiple of the max packet size needs a zero-length packet
        if len(data) and len(data) % self.max_packet == 0:
            self.ep_out.write(b"", timeout=5000)

    def recv(self, n):
        while not self.buf:
            try:
                data = self.ep_in.read(16384, timeout=1000)
            except self.timeout_error:
                continue
            except self.usb_error as exc:
                raise ConnectionError(f"accessory read failed: {exc}")
            # a zero-length read is a zero-length packet, not end of stream
            self.buf += bytes(data)
        out = bytes(self.buf[:n])
        del self.buf[:n]
        return out

    def close(self):
        # ending a session resets the device; it returns to normal USB mode (PROTOCOL.md 2.3)
        try:
            self.device.reset()
        except Exception:
            pass


def is_android_candidate(dev):
    for cfg in dev:
        for intf in cfg:
            key = (intf.bInterfaceClass, intf.bInterfaceSubClass, intf.bInterfaceProtocol)
            if key in ANDROID_INTERFACES:
                return True
    return False


def start_accessory(dev):
    """AOA handshake on a device that answers GET_PROTOCOL. True if accessory mode was requested."""
    raw = dev.ctrl_transfer(0xC0, AOA_REQ_GET_PROTOCOL, 0, 0, 2, timeout=1000)
    version = int.from_bytes(bytes(raw), "little")
    if version < 1:
        return False
    for index, text in enumerate(AOA_STRINGS):
        dev.ctrl_transfer(0x40, AOA_REQ_SEND_STRING, 0, index, text.encode("utf-8") + b"\x00",
                          timeout=1000)
    dev.ctrl_transfer(0x40, AOA_REQ_START, 0, 0, b"", timeout=1000)
    return True


def usb_backend():
    """libusb backend; uses the libusb DLL shipped by libusb-package when it is installed."""
    import usb.backend.libusb1
    try:
        import libusb_package
        return usb.backend.libusb1.get_backend(find_library=libusb_package.find_library)
    except ImportError:
        return usb.backend.libusb1.get_backend()


def open_aoa_transport(timeout=15.0):
    import usb.core
    import usb.util

    backend = usb_backend()
    if backend is None:
        raise ConnectionError("libusb introuvable (pip install libusb-package)")

    def find_accessory():
        for dev in usb.core.find(find_all=True, backend=backend, idVendor=AOA_VENDOR_ID):
            if dev.idProduct in AOA_ACCESSORY_PIDS:
                return dev
        return None

    dev = find_accessory()
    if dev is None:
        for cand in usb.core.find(find_all=True, backend=backend):
            if not is_android_candidate(cand):
                continue
            try:
                if start_accessory(cand):
                    log("AOA: accessory mode requested, waiting for the device to re-enumerate")
                    break
            except usb.core.USBError as exc:
                log(f"AOA: skipped a device that did not answer: {exc}")
        deadline = time.time() + timeout
        while dev is None and time.time() < deadline:
            time.sleep(0.5)
            dev = find_accessory()
    if dev is None:
        raise ConnectionError("no Android accessory found (cable, USB mode, app not installed?)")

    dev.set_configuration()
    intf = dev.get_active_configuration()[(0, 0)]
    usb.util.claim_interface(dev, intf.bInterfaceNumber)
    ep_out = usb.util.find_descriptor(
        intf, custom_match=lambda e: usb.util.endpoint_direction(e.bEndpointAddress)
        == usb.util.ENDPOINT_OUT)
    ep_in = usb.util.find_descriptor(
        intf, custom_match=lambda e: usb.util.endpoint_direction(e.bEndpointAddress)
        == usb.util.ENDPOINT_IN)
    if ep_out is None or ep_in is None:
        raise ConnectionError("accessory interface has no bulk endpoints")
    return AoaTransport(dev, ep_in, ep_out, ep_out.wMaxPacketSize,
                        usb.core.USBTimeoutError, usb.core.USBError)


ADB_APP_ACTIVITY = "com.peetzweg.opendisplay/app.opendisplay.android.ui.MainActivity"


def adb_connect_phone(adb, local_port):
    """Tunnel to the first phone in USB debugging, then open the receiver app on it.

    Local port is not 9000: OpenDisplay-Win already listens on the PC's 9000.
    """
    out = subprocess.run([adb, "devices"], capture_output=True, text=True, timeout=10).stdout
    serials = [ln.split()[0] for ln in out.splitlines()[1:] if ln.strip().endswith("\tdevice")]
    if not serials:
        raise ConnectionError("aucun téléphone en débogage USB (ou autorisation non acceptée)")
    serial = serials[0]
    base = [adb, "-s", serial]
    subprocess.run(base + ["forward", f"tcp:{local_port}", f"tcp:{TCP_PORT}"],
                   capture_output=True, check=True, timeout=10)
    # start the app so it opens its server on 9000; the sender retries until it listens
    subprocess.run(base + ["shell", "am", "start", "-n", ADB_APP_ACTIVITY],
                   capture_output=True, timeout=15)
    time.sleep(1.5)
    log(f"adb: téléphone {serial} prêt, application ouverte")


BONJOUR_TYPE = "_opensidecar._tcp.local."


def discover_receiver(name_filter=None, timeout=8.0):
    """Find an OpenDisplay receiver on the LAN (Bonjour, PROTOCOL.md 2.1). Returns (ip, port)."""
    from zeroconf import IPVersion, ServiceBrowser, Zeroconf

    found = []
    ready = threading.Event()
    zc = Zeroconf()

    class Listener:
        def add_service(self, zc_, service_type, name):
            if name_filter and name_filter.lower() not in name.lower():
                return
            info = zc_.get_service_info(service_type, name, timeout=3000)
            if info is None:
                return
            addrs = info.parsed_addresses(IPVersion.V4Only)
            if addrs and info.port:
                found.append((addrs[0], info.port, name))
                ready.set()

        def update_service(self, zc_, service_type, name):
            pass

        def remove_service(self, zc_, service_type, name):
            pass

    browser = ServiceBrowser(zc, BONJOUR_TYPE, Listener())
    try:
        ready.wait(timeout)
    finally:
        browser.cancel()
        zc.close()
    if not found:
        raise ConnectionError("aucun receiver OpenDisplay trouvé sur le réseau (même Wi-Fi ?)")
    ip, port, name = found[0]
    log(f"Wi-Fi: receiver '{name}' trouvé à {ip}:{port}")
    return ip, port


def open_transport(args):
    """Order in auto mode: USB accessory (AOA), then adb tunnel, then Wi-Fi (--wifi or discovery)."""
    errors = []
    if args.transport in ("aoa", "auto"):
        try:
            return open_aoa_transport()
        except Exception as exc:  # usb backend missing, no device, ...
            if args.transport == "aoa":
                raise
            errors.append(f"aoa: {exc}")
    if args.transport in ("tcp", "auto"):
        try:
            adb = shutil.which("adb")
            if not adb:
                raise ConnectionError("adb absent du PATH")
            adb_connect_phone(adb, args.port)
            return TcpTransport(args.host, args.port)
        except (OSError, ConnectionError, subprocess.SubprocessError) as exc:
            if args.transport == "tcp":
                raise
            errors.append(f"adb: {exc}")
    if args.transport in ("wifi", "auto"):
        if args.wifi:
            host, _, port = args.wifi.partition(":")
            return TcpTransport(host, int(port) if port else TCP_PORT)
        try:
            host, port = discover_receiver(args.wifi_name, args.discover_timeout)
        except ConnectionError as exc:
            errors.append(f"wifi: {exc}")
        else:
            return TcpTransport(host, port)
    raise ConnectionError("; ".join(errors) or "aucun transport disponible")


# ---------------------------------------------------------------- session

def control_loop(transport, lock):
    """Read control JSON from the receiver and answer what needs an answer."""
    try:
        while True:
            msg = json.loads(read_frame(transport).decode("utf-8"))
            kind = msg.get("type")
            if kind == "hello":
                send_json(transport, lock, {"type": "welcome", "pv": 3, "min": 1})
            elif kind == "ping":
                send_json(transport, lock, {"type": "pong", "t": msg.get("t"), "mt": now_ms()})
            # kf: ignored (keyint keeps IDRs coming every GOP)
    except (ConnectionError, OSError, ValueError) as exc:
        log(f"receiver link ended: {exc}")
        transport.close()


def ping_loop(transport, lock):
    try:
        while True:
            send_json(transport, lock, {"type": "ping", "t": now_ms()})
            time.sleep(2.0)
    except Exception:
        pass


def run_session(transport, args):
    lock = threading.Lock()
    hello = json.loads(read_frame(transport).decode("utf-8"))
    if hello.get("type") != "hello":
        raise ConnectionError(f"expected hello, got {hello.get('type')!r}")
    log(f"receiver connected via {transport.name}: {hello.get('pixelsWide')}x{hello.get('pixelsHigh')}")
    send_json(transport, lock, {"type": "welcome", "pv": 3, "min": 1})

    raw_w = args.width or int(hello.get("pixelsWide", 1280))
    raw_h = args.height or int(hello.get("pixelsHigh", 800))
    width, height = raw_w - raw_w % 2, raw_h - raw_h % 2

    region = None
    if args.source == "screen":
        if args.region:
            region = tuple(int(v) for v in args.region.split(","))
        else:
            if vdd_installed():
                # the driver must offer the receiver's exact size, or the monitor is scaled
                if ensure_resolution(raw_w, raw_h):
                    log(f"VDD: resolution {raw_w}x{raw_h} ajoutée, rechargement du pilote")
                    reload_driver()
                    time.sleep(3)
            else:
                log("VDD non installé : lance install_virtual_display.ps1 (une fois)")
            mon = wait_for_extra_monitor(width, height, args.monitor_timeout)
            if mon:
                log(f"capturing extra monitor {mon.name} at {mon.x},{mon.y} {mon.w}x{mon.h}")
                region = (mon.x, mon.y, mon.w, mon.h)
            else:
                log("no extra monitor found: mirroring the primary screen")

    proc = subprocess.Popen(ffmpeg_cmd(args, width, height, region), stdout=subprocess.PIPE)
    threading.Thread(target=control_loop, args=(transport, lock), daemon=True).start()
    threading.Thread(target=ping_loop, args=(transport, lock), daemon=True).start()

    def chunks():
        while True:
            data = proc.stdout.read(65536)
            if not data:
                return
            yield data

    frames = 0
    try:
        for au in split_access_units(chunks()):
            body = wire_access_unit(au)
            if not body:
                continue
            send_frame(transport, lock, build_telemetry() + body)
            frames += 1
    finally:
        proc.kill()
        log(f"session ended after {frames} frames")


def main():
    ap = argparse.ArgumentParser(description="OpenDisplay sender for Windows")
    ap.add_argument("--transport", choices=["auto", "aoa", "tcp", "wifi"], default="auto")
    ap.add_argument("--wifi", metavar="IP[:PORT]",
                    help="adresse Wi-Fi du téléphone ; sinon découverte Bonjour automatique")
    ap.add_argument("--wifi-name", help="filtre sur le nom du receiver annoncé (sous-chaîne)")
    ap.add_argument("--discover-timeout", type=float, default=8.0)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=19000,
                    help="local PC port for the adb tunnel (phone side is always 9000)")
    ap.add_argument("--fps", type=int, default=30)
    ap.add_argument("--bitrate", default="8M")
    ap.add_argument("--gop", type=int, default=60, help="frames between IDR (keyframes)")
    ap.add_argument("--region", help="x,y,w,h to capture instead of auto-detection")
    ap.add_argument("--monitor-timeout", type=float, default=20.0)
    ap.add_argument("--width", type=int, help="override receiver width")
    ap.add_argument("--height", type=int, help="override receiver height")
    ap.add_argument("--source", choices=["screen", "test"], default="screen",
                    help="'test' uses an ffmpeg test pattern (dry runs, no Windows display)")
    ap.add_argument("--once", action="store_true", help="single session, then exit")
    args = ap.parse_args()

    if args.source == "test":
        transport = open_transport(args)
        try:
            run_session(transport, args)
        except (OSError, ConnectionError) as exc:
            log(f"session ended: {exc}")
        finally:
            transport.close()
        return

    while True:
        transport = None
        try:
            transport = open_transport(args)
            run_session(transport, args)
        except Exception as exc:  # keep running: the phone may simply not be plugged in yet
            log(f"waiting for the receiver: {exc}")
        finally:
            if transport:
                transport.close()
        if args.once:
            break
        time.sleep(3)


if __name__ == "__main__":
    main()
