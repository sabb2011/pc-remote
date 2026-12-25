package main

import (
	"errors"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pSendInput        = user32.NewProc("SendInput")
	pMapVirtualKey    = user32.NewProc("MapVirtualKeyW")
	pGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	pOpenClipboard    = user32.NewProc("OpenClipboard")
	pCloseClipboard   = user32.NewProc("CloseClipboard")
	pEmptyClipboard   = user32.NewProc("EmptyClipboard")
	pGetClipboardData = user32.NewProc("GetClipboardData")
	pSetClipboardData = user32.NewProc("SetClipboardData")
	pGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	pGlobalFree       = kernel32.NewProc("GlobalFree")
	pGlobalLock       = kernel32.NewProc("GlobalLock")
	pGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	pGlobalSize       = kernel32.NewProc("GlobalSize")
	pRtlMoveMemory    = kernel32.NewProc("RtlMoveMemory")
)

// The two layouts of the 64-bit INPUT structure (40 bytes each).
type mouseInput struct {
	kind   uint32
	_      uint32
	dx, dy int32
	data   uint32
	flags  uint32
	time   uint32
	_      uint32
	extra  uintptr
}

type keyInput struct {
	kind     uint32
	_        uint32
	vk, scan uint16
	flags    uint32
	time     uint32
	_        uint32
	extra    uintptr
	_        uint64
}

const (
	keyExtended = 1
	keyUp       = 2
	keyUnicode  = 4
	keyScan     = 8
)

func sendMouse(dx, dy int32, data, flags uint32) {
	in := mouseInput{dx: dx, dy: dy, data: data, flags: flags}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKeys(in []keyInput) {
	if len(in) > 0 {
		pSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	}
}

func metric(i int) int {
	r, _, _ := pGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

// Physical keys by KeyboardEvent.code; 0xE000 marks extended keys. Letters
// follow the layout that is active on the PC, as on a real keyboard.
var scancodes = map[string]uint16{
	"Escape": 0x01, "Digit1": 0x02, "Digit2": 0x03, "Digit3": 0x04, "Digit4": 0x05, "Digit5": 0x06,
	"Digit6": 0x07, "Digit7": 0x08, "Digit8": 0x09, "Digit9": 0x0A, "Digit0": 0x0B, "Minus": 0x0C,
	"Equal": 0x0D, "Backspace": 0x0E, "Tab": 0x0F, "KeyQ": 0x10, "KeyW": 0x11, "KeyE": 0x12,
	"KeyR": 0x13, "KeyT": 0x14, "KeyY": 0x15, "KeyU": 0x16, "KeyI": 0x17, "KeyO": 0x18, "KeyP": 0x19,
	"BracketLeft": 0x1A, "BracketRight": 0x1B, "Enter": 0x1C, "ControlLeft": 0x1D, "KeyA": 0x1E,
	"KeyS": 0x1F, "KeyD": 0x20, "KeyF": 0x21, "KeyG": 0x22, "KeyH": 0x23, "KeyJ": 0x24, "KeyK": 0x25,
	"KeyL": 0x26, "Semicolon": 0x27, "Quote": 0x28, "Backquote": 0x29, "ShiftLeft": 0x2A,
	"Backslash": 0x2B, "KeyZ": 0x2C, "KeyX": 0x2D, "KeyC": 0x2E, "KeyV": 0x2F, "KeyB": 0x30,
	"KeyN": 0x31, "KeyM": 0x32, "Comma": 0x33, "Period": 0x34, "Slash": 0x35, "ShiftRight": 0x36,
	"NumpadMultiply": 0x37, "AltLeft": 0x38, "Space": 0x39, "CapsLock": 0x3A, "F1": 0x3B, "F2": 0x3C,
	"F3": 0x3D, "F4": 0x3E, "F5": 0x3F, "F6": 0x40, "F7": 0x41, "F8": 0x42, "F9": 0x43, "F10": 0x44,
	"ScrollLock": 0x46, "Numpad7": 0x47, "Numpad8": 0x48, "Numpad9": 0x49, "NumpadSubtract": 0x4A,
	"Numpad4": 0x4B, "Numpad5": 0x4C, "Numpad6": 0x4D, "NumpadAdd": 0x4E, "Numpad1": 0x4F,
	"Numpad2": 0x50, "Numpad3": 0x51, "Numpad0": 0x52, "NumpadDecimal": 0x53, "IntlBackslash": 0x56,
	"F11": 0x57, "F12": 0x58,
	"NumpadEnter": 0xE01C, "ControlRight": 0xE01D, "NumpadDivide": 0xE035, "PrintScreen": 0xE037,
	"AltRight": 0xE038, "NumLock": 0xE045, "Home": 0xE047, "ArrowUp": 0xE048, "PageUp": 0xE049,
	"ArrowLeft": 0xE04B, "ArrowRight": 0xE04D, "End": 0xE04F, "ArrowDown": 0xE050, "PageDown": 0xE051,
	"Insert": 0xE052, "Delete": 0xE053, "MetaLeft": 0xE05B, "MetaRight": 0xE05C, "ContextMenu": 0xE05D,
}

// inputState remembers what is held down, so that a dropped connection never
// leaves a key or button stuck.
type inputState struct {
	mu      sync.Mutex
	keys    map[string]bool
	buttons map[int]bool
}

func newInputState() *inputState {
	return &inputState{keys: map[string]bool{}, buttons: map[int]bool{}}
}

func (s *inputState) move(mon int, x, y float64) {
	mons := monitors()
	if mon < 0 || mon >= len(mons) {
		return
	}
	m := mons[mon]
	px := m.x + int(min(max(x, 0), 1)*float64(m.w-1)+.5)
	py := m.y + int(min(max(y, 0), 1)*float64(m.h-1)+.5)
	vx, vy, vw, vh := metric(76), metric(77), metric(78), metric(79)
	if vw < 2 || vh < 2 {
		return
	}
	// Aim at the middle of the pixel, as Windows rounds down.
	sendMouse(int32((float64(px-vx)+.5)*65536/float64(vw)), int32((float64(py-vy)+.5)*65536/float64(vh)),
		0, 0x0001|0x8000|0x4000) // MOVE | ABSOLUTE | VIRTUALDESK
}

func (s *inputState) button(b int, down bool) {
	flags := map[int][2]uint32{0: {0x0002, 0x0004}, 1: {0x0020, 0x0040}, 2: {0x0008, 0x0010}, 3: {0x0080, 0x0100}, 4: {0x0080, 0x0100}}
	f, ok := flags[b]
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var data uint32
	if b >= 3 {
		data = uint32(b - 2) // XBUTTON1, XBUTTON2
	}
	if down {
		s.buttons[b] = true
		sendMouse(0, 0, data, f[0])
	} else if s.buttons[b] {
		delete(s.buttons, b)
		sendMouse(0, 0, data, f[1])
	}
}

func (s *inputState) wheel(dx, dy int) {
	clamp := func(v int) int { return min(max(v, -2400), 2400) }
	if dy = clamp(dy); dy != 0 {
		sendMouse(0, 0, uint32(int32(-dy)), 0x0800)
	}
	if dx = clamp(dx); dx != 0 {
		sendMouse(0, 0, uint32(int32(dx)), 0x1000)
	}
}

func sendScan(code string, down bool) {
	sc := scancodes[code]
	vk, _, _ := pMapVirtualKey.Call(uintptr(sc), 3) // ignored by Windows, needed by Wine
	k := keyInput{kind: 1, vk: uint16(vk), scan: sc & 0xFF, flags: keyScan}
	if sc&0xE000 != 0 {
		k.flags |= keyExtended
	}
	if !down {
		k.flags |= keyUp
	}
	sendKeys([]keyInput{k})
}

func (s *inputState) key(code string, down bool) {
	if scancodes[code] == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if down {
		s.keys[code] = true
	} else if !s.keys[code] {
		return
	} else {
		delete(s.keys, code)
	}
	sendScan(code, down)
}

func (s *inputState) text(t string) {
	var in []keyInput
	for _, u := range utf16.Encode([]rune(t)) {
		in = append(in, keyInput{kind: 1, scan: u, flags: keyUnicode}, keyInput{kind: 1, scan: u, flags: keyUnicode | keyUp})
	}
	sendKeys(in)
}

func (s *inputState) releaseAll() {
	s.mu.Lock()
	keys, buttons := s.keys, s.buttons
	s.keys, s.buttons = map[string]bool{}, map[int]bool{}
	s.mu.Unlock()
	for code := range keys {
		sendScan(code, false)
	}
	up := map[int][2]uint32{0: {0x0004, 0}, 1: {0x0040, 0}, 2: {0x0010, 0}, 3: {0x0100, 1}, 4: {0x0100, 2}}
	for b := range buttons {
		sendMouse(0, 0, up[b][1], up[b][0])
	}
}

const cfUnicodeText = 13

func openClipboard() error {
	for range 10 {
		if r, _, _ := pOpenClipboard.Call(0); r != 0 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("clipboard is busy")
}

func setClipboard(text string) error {
	return onThread(func() error {
		u, err := windows.UTF16FromString(text)
		if err != nil {
			return err
		}
		if err := openClipboard(); err != nil {
			return err
		}
		defer pCloseClipboard.Call()
		pEmptyClipboard.Call()
		size := uintptr(len(u) * 2)
		h, _, _ := pGlobalAlloc.Call(2, size) // GMEM_MOVEABLE
		if h == 0 {
			return errors.New("out of memory")
		}
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 {
			pGlobalFree.Call(h)
			return errors.New("GlobalLock failed")
		}
		pRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&u[0])), size)
		pGlobalUnlock.Call(h)
		if r, _, _ := pSetClipboardData.Call(cfUnicodeText, h); r == 0 {
			pGlobalFree.Call(h)
			return errors.New("SetClipboardData failed")
		}
		return nil
	})
}

func getClipboard() (text string, err error) {
	err = onThread(func() error {
		if err := openClipboard(); err != nil {
			return err
		}
		defer pCloseClipboard.Call()
		h, _, _ := pGetClipboardData.Call(cfUnicodeText)
		if h == 0 {
			return nil
		}
		size, _, _ := pGlobalSize.Call(h)
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 || size < 2 {
			return nil
		}
		defer pGlobalUnlock.Call(h)
		u := make([]uint16, size/2)
		pRtlMoveMemory.Call(uintptr(unsafe.Pointer(&u[0])), p, uintptr(len(u)*2))
		text = windows.UTF16ToString(u)
		return nil
	})
	return
}
