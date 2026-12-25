package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"os"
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

	pGetObjectW         = gdi32.NewProc("GetObjectW")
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

const srcCopy = 0x00CC0020

// captureRop is the raster operation for the screen copy. CAPTUREBLT is left
// OUT on purpose: called ~30 times a second it makes the real mouse cursor
// flicker on the screen, and it is only needed for layered windows (the cursor
// is sent as its own layer anyway). The env var only exists so the capture can
// be exercised under Wine, which refuses a plain screen BitBlt.
var captureRop uintptr = func() uintptr {
	if os.Getenv("PCR_CAPTUREBLT") == "1" {
		return srcCopy | 0x40000000
	}
	return srcCopy
}()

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
		ok, _, _ = pBitBlt.Call(c.dc, 0, 0, uintptr(w), uintptr(h), screen, uintptr(m.x), uintptr(m.y), captureRop)
	} else {
		ok, _, _ = pStretchBlt.Call(c.dc, 0, 0, uintptr(w), uintptr(h), screen, uintptr(m.x), uintptr(m.y), uintptr(m.w), uintptr(m.h), captureRop)
	}
	if ok == 0 {
		return frame{}, errors.New("screen is not available")
	}
	// The cursor is not drawn here: it is sent as a separate layer, so it never
	// goes through JPEG and never flickers or lags behind the picture.
	pGdiFlush.Call()
	return frame{w, h, c.bits}, nil
}

type cursorData struct {
	size, flags uint32
	cursor      uintptr
	x, y        int32
}

// readCursor returns the pointer position in screen pixels, whether it is
// visible, and the handle of its current shape.
func readCursor() (x, y int, show bool, handle uintptr) {
	var ci cursorData
	ci.size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return 0, 0, false, 0
	}
	return int(ci.x), int(ci.y), ci.flags&1 != 0, ci.cursor
}

type gdiBitmap struct {
	bmType                int32
	bmWidth, bmHeight     int32
	bmWidthBytes          int32
	bmPlanes, bmBitsPixel uint16
	bmBits                uintptr
}

func bmiHeader(w, h int) [40]byte {
	var b [40]byte
	binary.LittleEndian.PutUint32(b[0:], 40)
	binary.LittleEndian.PutUint32(b[4:], uint32(int32(w)))
	binary.LittleEndian.PutUint32(b[8:], uint32(int32(-h))) // negative: top-down
	binary.LittleEndian.PutUint16(b[12:], 1)
	binary.LittleEndian.PutUint16(b[14:], 32)
	return b
}

// cursorImage rasterizes any cursor — colour, alpha or old monochrome — into a
// PNG with transparency, by letting Windows draw it once on black and once on
// white and recovering the alpha from the difference. Returns the hotspot too.
func cursorImage(handle uintptr) (data []byte, hotX, hotY, w, h int, ok bool) {
	var ii struct {
		icon        int32
		hotX, hotY  uint32
		mask, color uintptr
	}
	if r, _, _ := pGetIconInfo.Call(handle, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return
	}
	defer func() {
		if ii.mask != 0 {
			pDeleteObject.Call(ii.mask)
		}
		if ii.color != 0 {
			pDeleteObject.Call(ii.color)
		}
	}()
	src := ii.color
	if src == 0 {
		src = ii.mask
	}
	var bm gdiBitmap
	if r, _, _ := pGetObjectW.Call(src, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); r == 0 {
		return
	}
	w, h = int(bm.bmWidth), int(bm.bmHeight)
	if ii.color == 0 {
		h /= 2 // a monochrome mask stores the AND half above the XOR half
	}
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return
	}
	dc, _, _ := pCreateCompatibleDC.Call(0)
	if dc == 0 {
		return
	}
	defer pDeleteDC.Call(dc)
	bi := bmiHeader(w, h)
	var bitsPtr unsafe.Pointer
	dib, _, _ := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bitsPtr)), 0, 0)
	if dib == 0 || bitsPtr == nil {
		return
	}
	defer pDeleteObject.Call(dib)
	old, _, _ := pSelectObject.Call(dc, dib)
	defer pSelectObject.Call(dc, old)
	bits := unsafe.Slice((*byte)(bitsPtr), w*h*4)

	render := func(fill byte) []byte {
		for i := range bits {
			bits[i] = fill
		}
		pDrawIconEx.Call(dc, 0, 0, handle, 0, 0, 0, 0, 3) // DI_NORMAL
		pGdiFlush.Call()
		return append([]byte(nil), bits...)
	}
	black, white := render(0x00), render(0xff)

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < w*h; i++ {
		b, wt, o := black[i*4:], white[i*4:], img.Pix[i*4:]
		a := 0
		for c := 0; c < 3; c++ { // alpha = 255 - (white - black), largest channel
			if d := 255 - (int(wt[c]) - int(b[c])); d > a {
				a = d
			}
		}
		if a <= 0 {
			continue // left fully transparent
		}
		if a > 255 {
			a = 255
		}
		un := func(v byte) uint8 { // undo blending over black: straight = v*255/a
			if n := int(v) * 255 / a; n < 255 {
				return uint8(n)
			}
			return 255
		}
		o[0], o[1], o[2], o[3] = un(b[2]), un(b[1]), un(b[0]), uint8(a)
	}
	var buf bytes.Buffer
	if png.Encode(&buf, img) != nil {
		return
	}
	return buf.Bytes(), int(ii.hotX), int(ii.hotY), w, h, true
}
