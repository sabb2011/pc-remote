package main

import (
	"os"
	"strings"

	"bytes"
	"golang.org/x/sys/windows/registry"
	"image/png"
	"testing"
	"time"
	"unsafe"
)

var (
	pGetCursorPos     = user32.NewProc("GetCursorPos")
	pGetAsyncKeyState = user32.NewProc("GetAsyncKeyState")
)

func keyDown(vk uintptr) bool { r, _, _ := pGetAsyncKeyState.Call(vk); return r&0x8000 != 0 }

func TestMouseMove(t *testing.T) {
	m := monitors()[0]
	s := newInputState()
	for _, c := range [][2]float64{{0, 0}, {.5, .25}, {1, 1}} {
		s.move(0, c[0], c[1])
		time.Sleep(50 * time.Millisecond)
		var p struct{ x, y int32 }
		pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
		wx, wy := m.x+int(c[0]*float64(m.w-1)+.5), m.y+int(c[1]*float64(m.h-1)+.5)
		if int(p.x) != wx || int(p.y) != wy {
			t.Errorf("move %v: at %d,%d, want %d,%d", c, p.x, p.y, wx, wy)
		}
	}
}

func TestKeysAreReleased(t *testing.T) {
	s := newInputState()
	s.key("ShiftLeft", true)
	time.Sleep(50 * time.Millisecond)
	if !keyDown(0x10) {
		t.Error("shift is not down")
	}
	s.releaseAll()
	time.Sleep(50 * time.Millisecond)
	if keyDown(0x10) {
		t.Error("shift is stuck")
	}
}

func TestClipboard(t *testing.T) {
	want := "Привет 👋\r\nline"
	if err := setClipboard(want); err != nil {
		t.Fatal(err)
	}
	if got, err := getClipboard(); got != want || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestCapture(t *testing.T) {
	onThread(func() error {
		var c capturer
		defer c.release()
		m := monitors()[0]
		for _, w := range []int{0, 640} {
			f, err := c.grab(m, w)
			if err != nil || len(f.pix) != f.w*f.h*4 || (w > 0 && f.w != w) {
				t.Errorf("maxW %d: %dx%d %v", w, f.w, f.h, err)
			}
		}
		return nil
	})
}

func TestCursorImage(t *testing.T) {
	lc := user32.NewProc("LoadCursorW")
	onThread(func() error {
		for _, id := range []uintptr{32512, 32513, 32649} { // ARROW, IBEAM, HAND
			h, _, _ := lc.Call(0, id)
			data, hx, hy, w, hh, ok := cursorImage(h)
			if !ok {
				t.Errorf("id %d: no image", id)
				continue
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Errorf("id %d: %v", id, err)
				continue
			}
			n := 0
			b := img.Bounds()
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					if _, _, _, a := img.At(x, y).RGBA(); a > 0x8000 {
						n++
					}
				}
			}
			t.Logf("id %d: %dx%d hot %d,%d opaque %d", id, w, hh, hx, hy, n)
			if n < 15 {
				t.Errorf("id %d: nearly empty (%d opaque px)", id, n)
			}
		}
		return nil
	})
}

func TestAutostartInstall(t *testing.T) {
	a := &app{dir: t.TempDir()}
	if err := a.setAutostart(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	defer a.setAutostart(false)
	if !a.autostart() {
		t.Error("autostart should report on")
	}
	if _, err := os.Stat(a.installedExe()); err != nil {
		t.Errorf("stable copy missing: %v", err)
	}
	k, _ := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	v, _, _ := k.GetStringValue("PCRemote")
	k.Close()
	if !strings.Contains(v, a.installedExe()) {
		t.Errorf("Run value %q does not point at the stable copy", v)
	}
	if err := a.setAutostart(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if a.autostart() {
		t.Error("autostart should report off")
	}
}
