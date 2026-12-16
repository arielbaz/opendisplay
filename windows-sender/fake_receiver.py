#!/usr/bin/env python3
"""Test double for the OpenDisplay Android receiver (TCP, same framing).

Checks what the sender must do: hello first, answers welcome, video frames with
telemetry prefix + Annex B with 4-byte start codes, SPS/PPS on every IDR, pong on ping.
Run it, then run the sender against it with --port 9100 --source test.
"""
import json
import os
import re
import socket
import struct
import sys
import time

START = b"\x00\x00\x00\x01"


def recv_exact(conn, n):
    buf = bytearray()
    while len(buf) < n:
        chunk = conn.recv(n - len(buf))
        if not chunk:
            raise ConnectionError("sender closed")
        buf += chunk
    return bytes(buf)


def read_frame(conn):
    (n,) = struct.unpack(">I", recv_exact(conn, 4))
    return recv_exact(conn, n)


def send_json(conn, obj):
    body = json.dumps(obj).encode()
    conn.sendall(struct.pack(">I", len(body)) + body)


def nal_types(body):
    types = []
    idx = body.find(START)
    while idx >= 0:
        nxt = body.find(START, idx + 4)
        end = nxt if nxt >= 0 else len(body)
        types.append(body[idx + 4] & 0x1F)
        idx = nxt
    return types


def main():
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 9100
    seconds = float(sys.argv[2]) if len(sys.argv) > 2 else 8.0
    srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind(("127.0.0.1", port))
    srv.listen(1)
    print(f"[fake] listening on {port}", flush=True)
    conn, _ = srv.accept()
    conn.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)

    send_json(conn, {"type": "hello", "pixelsWide": 640, "pixelsHigh": 360,
                     "scale": 1, "pv": 3, "device": "fake"})
    first = json.loads(read_frame(conn))
    print(f"[fake] first message from sender: {first}", flush=True)
    assert first.get("type") == "welcome", "sender must answer hello with welcome"

    frames = idr = bad_idr = telemetry_ok = pings = bad_start_codes = 0
    rotate_at = float(os.environ.get("FAKE_ROTATE_AT", "0"))
    rotated = False
    dump = open("/tmp/pre.h264", "wb")
    start = time.time()
    conn.settimeout(3.0)
    while time.time() - start < seconds:
        try:
            payload = read_frame(conn)
        except socket.timeout:
            break
        if payload[:1] == b"{" and payload.find(START) < 0:
            msg = json.loads(payload)
            if msg.get("type") == "ping":
                pings += 1
                send_json(conn, {"type": "pong", "t": msg["t"], "mt": time.time() * 1000})
            continue
        if rotate_at and not rotated and time.time() - start > rotate_at:
            send_json(conn, {"type": "hello", "pixelsWide": 360, "pixelsHigh": 640,
                             "scale": 1, "pv": 3, "device": "fake"})
            rotated = True
            dump.close()
            dump = open("/tmp/post.h264", "wb")
        idx = payload.find(START)
        if idx < 0:
            continue
        dump.write(payload[idx:])
        try:
            json.loads(payload[:idx])
            telemetry_ok += 1
        except ValueError:
            pass
        body = payload[idx:]
        types = nal_types(body)
        frames += 1
        if re.search(rb"(?<!\x00)\x00\x00\x01", body):
            bad_start_codes += 1
        if 5 in types:
            idr += 1
            if not (types[0] == 7 and 8 in types[:3]):
                bad_idr += 1
        if types and types[0] == 9:
            print("[fake] AUD found on the wire, sender should strip it", flush=True)

    print(json.dumps({"frames": frames, "idr": idr, "idr_missing_sps_pps": bad_idr,
                      "frames_with_3byte_start_code": bad_start_codes,
                      "telemetry_prefix_ok": telemetry_ok, "pings_received": pings}), flush=True)
    conn.close()


if __name__ == "__main__":
    main()
