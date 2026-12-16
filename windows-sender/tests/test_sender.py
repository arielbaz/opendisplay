import os
import sys
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

import opendisplay_sender as s  # noqa: E402


class FakeEndpoint:
    def __init__(self, reads=None, max_packet=512):
        self.writes = []
        self.reads = list(reads or [])
        self.wMaxPacketSize = max_packet

    def write(self, data, timeout=None):
        self.writes.append(bytes(data))

    def read(self, size, timeout=None):
        item = self.reads.pop(0)
        if isinstance(item, Exception):
            raise item
        return item


class FakeTimeout(Exception):
    pass


class FakeUsbError(Exception):
    pass


class FakeDevice:
    def __init__(self, protocol_version=2):
        self.calls = []
        self.version = protocol_version
        self.reset_called = False

    def ctrl_transfer(self, bm, req, value, index, data, timeout=None):
        self.calls.append((bm, req, index, data))
        if req == s.AOA_REQ_GET_PROTOCOL:
            return self.version.to_bytes(2, "little")
        return b""

    def reset(self):
        self.reset_called = True


class AnnexBTests(unittest.TestCase):
    def test_three_byte_start_codes_become_four_byte_and_aud_is_dropped(self):
        au = b"\x00\x00\x00\x01\x09\xf0" + b"\x00\x00\x00\x01\x67\x42" + b"\x00\x00\x01\x68\xce" + b"\x00\x00\x01\x65\x88\x84"
        wire = s.wire_access_unit(au)
        self.assertEqual(
            wire,
            b"\x00\x00\x00\x01\x67\x42" + b"\x00\x00\x00\x01\x68\xce" + b"\x00\x00\x00\x01\x65\x88\x84",
        )
        self.assertNotIn(b"\x00\x00\x01", wire.replace(b"\x00\x00\x00\x01", b""))

    def test_split_access_units_on_aud(self):
        stream = (b"\x00\x00\x00\x01\x09\xf0\x00\x00\x00\x01\x65\x01"
                  b"\x00\x00\x00\x01\x09\xf0\x00\x00\x00\x01\x41\x02")
        aus = list(s.split_access_units([stream[:7], stream[7:]]))
        self.assertEqual(len(aus), 1)
        # the AU carries its AUD; the wire form keeps only the slice NAL
        self.assertEqual(s.wire_access_unit(aus[0]), b"\x00\x00\x00\x01\x65\x01")


class MonitorTests(unittest.TestCase):
    def test_no_extra_monitor_means_mirror(self):
        mons = [s.Monitor("\\\\.\\DISPLAY1", 0, 0, 1920, 1080, True)]
        self.assertIsNone(s.pick_extra_monitor(mons, 1280, 800))

    def test_prefers_exact_size_extra_monitor(self):
        mons = [
            s.Monitor("\\\\.\\DISPLAY1", 0, 0, 1920, 1080, True),
            s.Monitor("\\\\.\\DISPLAY2", 1920, 0, 1920, 1080, False),
            s.Monitor("\\\\.\\DISPLAY3", 3840, 0, 1280, 800, False),
        ]
        picked = s.pick_extra_monitor(mons, 1280, 800)
        self.assertEqual(picked.name, "\\\\.\\DISPLAY3")
        self.assertEqual((picked.x, picked.y), (3840, 0))

    def test_falls_back_to_any_extra_monitor(self):
        mons = [
            s.Monitor("\\\\.\\DISPLAY1", 0, 0, 1920, 1080, True),
            s.Monitor("\\\\.\\DISPLAY2", -1920, 0, 1920, 1080, False),
        ]
        self.assertEqual(s.pick_extra_monitor(mons, 2000, 1200).name, "\\\\.\\DISPLAY2")


SETTINGS = """<vdd_settings>
    <resolutions>
        <resolution>
            <width>1920</width>
            <height>1080</height>
            <refresh_rate>60</refresh_rate>
        </resolution>
    </resolutions>
</vdd_settings>
"""


class VddTests(unittest.TestCase):
    def test_adds_missing_resolution_before_closing_tag(self):
        out = s.with_resolution(SETTINGS, 2360, 1640)
        self.assertIn("<width>2360</width>", out)
        self.assertIn("<height>1640</height>", out)
        self.assertLess(out.index("<width>2360</width>"), out.index("</resolutions>"))
        self.assertIn("<width>1920</width>", out)

    def test_existing_resolution_is_left_alone(self):
        self.assertIsNone(s.with_resolution(SETTINGS, 1920, 1080))

    def test_width_and_height_must_match_in_the_same_block(self):
        self.assertIsNotNone(s.with_resolution(SETTINGS, 1080, 1920))

    def test_ensure_resolution_writes_file_once(self):
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            os.environ["OPENDISPLAY_VDD_DIR"] = d
            try:
                path = os.path.join(d, "vdd_settings.xml")
                with open(path, "w", encoding="utf-8") as fh:
                    fh.write(SETTINGS)
                self.assertTrue(s.ensure_resolution(2732, 2048))
                self.assertFalse(s.ensure_resolution(2732, 2048))
                with open(path, encoding="utf-8") as fh:
                    self.assertIn("<width>2732</width>", fh.read())
            finally:
                del os.environ["OPENDISPLAY_VDD_DIR"]


class AoaTests(unittest.TestCase):
    def test_handshake_sends_identity_strings_in_order_then_start(self):
        dev = FakeDevice(protocol_version=2)
        self.assertTrue(s.start_accessory(dev))
        requests = [(c[1], c[2]) for c in dev.calls]
        self.assertEqual(requests[0], (s.AOA_REQ_GET_PROTOCOL, 0))
        self.assertEqual(requests[1:7], [(s.AOA_REQ_SEND_STRING, i) for i in range(6)])
        self.assertEqual(requests[7], (s.AOA_REQ_START, 0))
        self.assertEqual(dev.calls[1][3], b"OpenDisplay\x00")
        self.assertEqual(dev.calls[2][3], b"OpenDisplay Receiver\x00")

    def test_device_without_accessory_support_is_left_alone(self):
        dev = FakeDevice(protocol_version=0)
        self.assertFalse(s.start_accessory(dev))
        self.assertEqual(len(dev.calls), 1)

    def test_write_that_is_a_multiple_of_max_packet_gets_zero_length_packet(self):
        out = FakeEndpoint(max_packet=512)
        t = s.AoaTransport(FakeDevice(), FakeEndpoint(), out, 512, FakeTimeout, FakeUsbError)
        t.sendall(b"x" * 1024)
        self.assertEqual(out.writes[-1], b"")
        t.sendall(b"y" * 100)
        self.assertNotEqual(out.writes[-1], b"")

    def test_recv_skips_zero_length_reads_and_timeouts(self):
        ep_in = FakeEndpoint(reads=[[], FakeTimeout(), b"abc", b"defg"])
        t = s.AoaTransport(FakeDevice(), ep_in, FakeEndpoint(), 512, FakeTimeout, FakeUsbError)
        self.assertEqual(t.recv(5), b"abc")
        self.assertEqual(t.recv(5), b"defg")

    def test_close_resets_device(self):
        dev = FakeDevice()
        t = s.AoaTransport(dev, FakeEndpoint(), FakeEndpoint(), 512, FakeTimeout, FakeUsbError)
        t.close()
        self.assertTrue(dev.reset_called)


if __name__ == "__main__":
    unittest.main()
