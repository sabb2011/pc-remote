package main

import (
	"errors"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	pEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfo      = user32.NewProc("GetMonitorInfoW")
	pGetDC               = user32.NewProc("GetDC")
	pReleaseDC           = user32.NewProc("ReleaseDC")
	pGetCursorInfo       = user32.NewProc("GetCursorInfo")
	pGetIconInfo         = user32.NewProc("GetIconInfo")
	pDrawIconEx          = user32.NewProc("DrawIconEx")
	pSetDpiAwareness     = user32.NewProc("SetProcessDpiAwarenessContext")

	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pDeleteDC           = gdi32.NewProc("DeleteDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pStretchBlt         = gdi32.NewProc("StretchBlt")
	pSetStretchBltMode  = gdi32.NewProc("SetStretchBltMode")
	pGdiFlush           = gdi32.NewProc("GdiFlush")

	pSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
)

type rect struct{ left, top, right, bottom int32 }

type monitor struct{ x, y, w, h int }

func sameMonitors(a, b []monitor) bool { return slices.Equal(a, b) }

var monList []monitor
var monPrimary int
var monCallback = windows.NewCallback(func(h, _, _, _ uintptr) uintptr {
	var mi struct {
		size          uint32
		monitor, work rect
		flags         uint32
	}
	mi.size = uint32(unsafe.Sizeof(mi))
	if r, _, _ := pGetMonitorInfo.Call(h, uintptr(unsafe.Pointer(&mi))); r != 0 {
		if mi.flags&1 != 0 {
			monPrimary = len(monList)
		}
		m := mi.monitor
		monList = append(monList, monitor{int(m.left), int(m.top), int(m.right - m.left), int(m.bottom - m.top)})
	}
	return 1
})
var monLock = make(chan struct{}, 1)

// monitors lists the screens, the primary one first.
func monitors() []monitor {
	monLock <- struct{}{}
	defer func() { <-monLock }()
	monList, monPrimary = nil, 0
	pEnumDisplayMonitors.Call(0, 0, monCallback, 0)
	out := monList
	if monPrimary > 0 {
		p := out[monPrimary]
		out = append([]monitor{p}, slices.Delete(out, monPrimary, monPrimary+1)...)
	}
	return out
}

func enableDPIAwareness() {
	if pSetDpiAwareness.Find() == nil {
		pSetDpiAwareness.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2 = -4
	}
}

func keepAwake(on bool) {
	f := uintptr(0x80000000) // ES_CONTINUOUS
	if on {
		f |= 1 | 2 // system and display required
	}
	pSetThreadExecutionState.Call(f)
}

// capturer copies the screen with GDI. All calls must come from one OS thread.
type capturer struct {
	w, h     int
	dc, bmp  uintptr
	original uintptr
	bits     []byte
}

func (c *capturer) release() {
	if c.dc != 0 {
		pSelectObject.Call(c.dc, c.original)
		pDeleteDC.Call(c.dc)
	}
	if c.bmp != 0 {
		pDeleteObject.Call(c.bmp)
	}
	*c = capturer{}
}

func (c *capturer) prepare(screen uintptr, w, h int) error {
	if c.w == w && c.h == h && c.dc != 0 {
		return nil
	}
	c.release()
	bi := struct {
		size          uint32
		w, h          int32
		planes, bits  uint16
		compression   uint32
		imageSize     uint32
		xppm, yppm    int32
		used, imptant uint32
	}{size: 40, w: int32(w), h: -int32(h), planes: 1, bits: 32}
	var bits unsafe.Pointer
	dc, _, _ := pCreateCompatibleDC.Call(screen)
	if dc == 0 {
		return errors.New("CreateCompatibleDC failed")
	}
	bmp, _, _ := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		pDeleteDC.Call(dc)
		return errors.New("CreateDIBSection failed")
	}
	old, _, _ := pSelectObject.Call(dc, bmp)
	pSetStretchBltMode.Call(dc, 4) // HALFTONE
	*c = capturer{w, h, dc, bmp, old, unsafe.Slice((*byte)(bits), w*h*4)}
	return nil
}

const srcCopy, captureBlt = 0x00CC0020, 0x40000000

// grab returns the monitor's picture, no wider than maxW. The result is valid
// until the next call.
func (c *capturer) grab(m monitor, maxW int) (frame, error) {
	w, h := m.w, m.h
	if maxW > 0 && w > maxW {
		w, h = maxW, max(1, m.h*maxW/m.w)
	}
	screen, _, _ := pGetDC.Call(0)
	if screen == 0 {
		return frame{}, errors.New("GetDC failed")
	}
	defer pReleaseDC.Call(0, screen)
	if err := c.prepare(screen, w, h); err != nil {
		return frame{}, err
	}
	var ok uintptr
	if w == m.w {
		ok, _, _ = pBitBlt.Call(c.dc, 0, 0, uintptr(w), uintptr(h), screen, uintptr(m.x), uintptr(m.y), srcCopy|captureBlt)
	} else {
		ok, _, _ = pStretchBlt.Call(c.dc, 0, 0, uintptr(w), uintptr(h), screen, uintptr(m.x), uintptr(m.y), uintptr(m.w), uintptr(m.h), srcCopy|captureBlt)
	}
	if ok == 0 {
		return frame{}, errors.New("screen is not available")
	}
	c.drawCursor(m, float64(w)/float64(m.w))
	pGdiFlush.Call()
	return frame{w, h, c.bits}, nil
}

func (c *capturer) drawCursor(m monitor, scale float64) {
	var ci struct {
		size, flags uint32
		cursor      uintptr
		x, y        int32
	}
	ci.size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.flags&1 == 0 || ci.cursor == 0 {
		return
	}
	var ii struct {
		icon        int32
		hotX, hotY  uint32
		mask, color uintptr
	}
	if r, _, _ := pGetIconInfo.Call(ci.cursor, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return
	}
	if ii.mask != 0 {
		pDeleteObject.Call(ii.mask)
	}
	if ii.color != 0 {
		pDeleteObject.Call(ii.color)
	}
	x := int(float64(int(ci.x)-m.x)*scale) - int(ii.hotX)
	y := int(float64(int(ci.y)-m.y)*scale) - int(ii.hotY)
	pDrawIconEx.Call(c.dc, uintptr(x), uintptr(y), ci.cursor, 0, 0, 0, 0, 3)
}
