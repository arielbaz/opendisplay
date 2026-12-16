package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestWireAUConvertsStartCodesAndDropsAUD(t *testing.T) {
	au := []byte{0, 0, 0, 1, 9, 0xf0, 0, 0, 0, 1, 0x67, 0x42, 0, 0, 1, 0x68, 0xce, 0, 0, 1, 0x65, 0x88, 0x84}
	want := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 0, 1, 0x65, 0x88, 0x84}
	if got := wireAU(au); !bytes.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSplitAUs(t *testing.T) {
	s := []byte{0, 0, 0, 1, 9, 0xf0, 0, 0, 0, 1, 0x65, 1, 0, 0, 0, 1, 9, 0xf0, 0, 0, 0, 1, 0x41, 2}
	var n int
	splitAUs(bytes.NewReader(s), func(au []byte) error {
		n++
		if !bytes.Equal(wireAU(au), []byte{0, 0, 0, 1, 0x65, 1}) {
			t.Fatalf("bad au %v", au)
		}
		return nil
	})
	if n != 1 {
		t.Fatalf("got %d AUs", n)
	}
}

const settings = "<s>\n<resolutions>\n<resolution>\n<width>1920</width>\n<height>1080</height>\n</resolution>\n</resolutions>\n</s>"

func TestWithResolution(t *testing.T) {
	if x, _ := withResolution(settings, 1920, 1080); x != "" {
		t.Fatal("existing resolution must be left alone")
	}
	x, err := withResolution(settings, 2360, 1640)
	if err != nil || !strings.Contains(x, "<width>2360</width>") ||
		strings.Index(x, "<width>2360</width>") > strings.Index(x, "</resolutions>") {
		t.Fatalf("bad insert: %v %q", err, x)
	}
	if x, _ := withResolution(settings, 1080, 1920); x == "" {
		t.Fatal("swapped size must count as new")
	}
}

func TestEnsureResolution(t *testing.T) {
	d := t.TempDir()
	t.Setenv("OPENDISPLAY_VDD_DIR", d)
	os.WriteFile(d+"/vdd_settings.xml", []byte(settings), 0o644)
	if ch, err := ensureResolution(2732, 2048); !ch || err != nil {
		t.Fatal(ch, err)
	}
	if ch, _ := ensureResolution(2732, 2048); ch {
		t.Fatal("second call must be a no-op")
	}
}

func TestPickExtra(t *testing.T) {
	ms := []monitor{{name: "1", w: 1920, h: 1080, primary: true}, {name: "2", w: 1920, h: 1080}, {name: "3", w: 1280, h: 800}}
	if m := pickExtra(ms, 1280, 800); m == nil || m.name != "3" {
		t.Fatal("exact size expected")
	}
	if pickExtra(ms[:1], 1280, 800) != nil {
		t.Fatal("no extra monitor => nil")
	}
}
