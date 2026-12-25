package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"log"
	"math"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

type preset struct {
	maxW    int // 0 = native size
	quality int
}

var presets = map[string]preset{
	"fast":     {960, 45},
	"balanced": {1920, 60},
	"sharp":    {0, 85},
}

// ctlMsg is any message of the control channel.
type ctlMsg struct {
	Type string  `json:"t"`
	X    float64 `json:"x"` // 0..1 inside the chosen monitor
	Y    float64 `json:"y"`
	DX   int     `json:"dx"`
	DY   int     `json:"dy"`
	B    int     `json:"b"`
	Down bool    `json:"d"`
	Code string  `json:"c"`
	Text string  `json:"s"`
	I    int     `json:"i"`
	F    uint32  `json:"f"`
}

type session struct {
	pc      *webrtc.PeerConnection
	ctl     *webrtc.DataChannel
	vid     *webrtc.DataChannel
	done    chan struct{}
	once    sync.Once
	mon     atomic.Int32
	preset  atomic.Value
	sent    atomic.Uint32
	acked   atomic.Uint32
	refresh atomic.Bool
	in      *inputState
}

type server struct {
	ice      []webrtc.ICEServer
	onActive func(bool)

	mu      sync.Mutex
	active  *session
	pending int
	closed  bool
}

var errBusy = errors.New("too many pending connections")

func (sv *server) offer(sdp string) (string, error) {
	sv.mu.Lock()
	if sv.closed || sv.pending >= 4 {
		sv.mu.Unlock()
		return "", errBusy
	}
	sv.pending++
	sv.mu.Unlock()

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{ICEServers: sv.ice})
	if err != nil {
		sv.mu.Lock()
		sv.pending--
		sv.mu.Unlock()
		return "", err
	}
	s := &session{pc: pc, done: make(chan struct{}), in: newInputState()}
	s.preset.Store(presets["balanced"])

	var channels sync.WaitGroup
	channels.Add(2)
	var ctlOnce, vidOnce sync.Once
	pc.OnDataChannel(func(d *webrtc.DataChannel) {
		switch d.Label() {
		case "ctl":
			ctlOnce.Do(func() {
				s.ctl = d
				d.OnMessage(func(m webrtc.DataChannelMessage) { s.control(m.Data) })
				d.OnOpen(channels.Done)
			})
		case "vid":
			vidOnce.Do(func() { s.vid = d; d.OnOpen(channels.Done) })
		}
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("connection: %s", st)
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			s.close()
		}
	})

	ready := make(chan struct{})
	go func() { channels.Wait(); close(ready) }()
	go func() {
		opened := false
		select {
		case <-ready:
			opened = true
		case <-s.done:
		case <-time.After(45 * time.Second):
		}
		sv.mu.Lock()
		sv.pending--
		// Only a peer that finished the encrypted handshake gets here, so an
		// old session is never dropped because of a replayed offer.
		var old *session
		if opened && !sv.closed {
			old, sv.active = sv.active, s
		} else {
			opened = false
		}
		sv.mu.Unlock()
		if !opened {
			s.close()
			return
		}
		if old != nil {
			old.send(map[string]any{"t": "bye", "why": "replaced"})
			time.Sleep(200 * time.Millisecond)
			old.close()
		}
		log.Print("session started")
		sv.onActive(true)
		s.run()
		s.close()
		sv.mu.Lock()
		last := sv.active == s
		if last {
			sv.active = nil
		}
		sv.mu.Unlock()
		log.Print("session ended")
		if last {
			sv.onActive(false)
		}
	}()

	fail := func(err error) (string, error) { s.close(); return "", err }
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		return fail(err)
	}
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		return fail(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(ans); err != nil {
		return fail(err)
	}
	select {
	case <-gathered:
	case <-time.After(4 * time.Second):
	}
	return pc.LocalDescription().SDP, nil
}

func (sv *server) disconnect() {
	sv.mu.Lock()
	s := sv.active
	sv.mu.Unlock()
	if s != nil {
		s.send(map[string]any{"t": "bye", "why": "host"})
		time.Sleep(200 * time.Millisecond)
		s.close()
	}
}

// shutdown also refuses connections that are still being set up.
func (sv *server) shutdown() {
	sv.mu.Lock()
	sv.closed = true
	sv.mu.Unlock()
	sv.disconnect()
}

func (s *session) close() {
	s.once.Do(func() {
		close(s.done)
		s.in.releaseAll()
		go s.pc.Close()
	})
}

func (s *session) send(v any) {
	b, _ := json.Marshal(v)
	if s.ctl != nil {
		s.ctl.SendText(string(b))
	}
}

func (s *session) sendInfo(mons []monitor) {
	name, _ := os.Hostname()
	list := make([]map[string]int, len(mons))
	for i, m := range mons {
		list[i] = map[string]int{"w": m.w, "h": m.h}
	}
	s.send(map[string]any{"t": "info", "name": name, "mons": list, "cur": s.mon.Load()})
}

func (s *session) control(data []byte) {
	select {
	case <-s.done:
		return
	default:
	}
	var m ctlMsg
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.Type {
	case "ack":
		s.acked.Store(m.F)
	case "mm":
		s.in.move(int(s.mon.Load()), m.X, m.Y)
	case "mb":
		s.in.button(m.B, m.Down)
	case "wh":
		s.in.wheel(m.DX, m.DY)
	case "k":
		s.in.key(m.Code, m.Down)
	case "txt":
		s.in.text(m.Text)
	case "rel":
		s.in.releaseAll()
	case "mon":
		s.mon.Store(int32(m.I))
		s.refresh.Store(true)
	case "q":
		if p, ok := presets[m.Text]; ok {
			s.preset.Store(p)
			s.refresh.Store(true)
		}
	case "clipset":
		if err := setClipboard(m.Text); err != nil {
			log.Printf("clipboard: %v", err)
			s.send(map[string]any{"t": "clipok", "ok": false})
		} else {
			s.send(map[string]any{"t": "clipok", "ok": true})
		}
	case "clipget":
		text, _ := getClipboard()
		if r := []rune(text); len(r) > 12000 { // stay below the message size limit
			text = string(r[:12000])
		}
		s.send(map[string]any{"t": "clip", "s": text})
	}
}

// run captures the screen until the session ends. At most three frames may be
// on their way at a time, so a slow network lowers the frame rate, not the
// responsiveness.
func (s *session) run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	keepAwake(true)
	defer keepAwake(false)

	cap := &capturer{}
	defer cap.release()
	var d differ
	mons := monitors()
	s.sendInfo(mons)
	lastMons, lastChange, lastAck := time.Now(), time.Now(), time.Now()
	blind := false
	var cur cursorReport
	cur.show = true // force the first report
	var curHandle uintptr
	var curSum uint32

	tick := time.NewTicker(33 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-tick.C:
		}
		if s.sent.Load()-s.acked.Load() >= 3 || s.vid.BufferedAmount() > 1<<20 {
			if time.Since(lastAck) > 40*time.Second {
				log.Print("viewer stopped responding")
				return
			}
			continue
		}
		lastAck = time.Now()
		if time.Since(lastMons) > 2*time.Second {
			lastMons = time.Now()
			if now := monitors(); !sameMonitors(now, mons) {
				mons = now
				s.sendInfo(mons)
			}
		}
		if len(mons) == 0 {
			continue
		}
		i := int(s.mon.Load())
		if i < 0 || i >= len(mons) {
			i = 0
			s.mon.Store(0)
		}
		p := s.preset.Load().(preset)
		if s.refresh.Swap(false) {
			d.reset()
		}
		f, err := cap.grab(mons[i], p.maxW)
		if err != nil {
			if !blind {
				blind = true
				log.Printf("capture: %v", err)
				s.send(map[string]any{"t": "blind", "on": true})
			}
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if blind {
			blind = false
			s.send(map[string]any{"t": "blind", "on": false})
			d.reset()
		}
		s.sendCursor(mons[i], &cur, &curHandle, &curSum)
		rects, q := d.changed(f), p.quality
		if rects != nil {
			lastChange = time.Now()
		} else if time.Since(lastChange) > 500*time.Millisecond {
			rects, q = d.sharpen(), 90
		}
		if len(rects) > 0 && s.sendFrame(f, rects, q) != nil {
			return
		}
	}
}

type cursorReport struct {
	x, y float64
	show bool
}

// sendCursor reports the pointer as a separate layer over the control channel:
// its shape (only when it changes) and its position within the shown monitor.
var forceCursor = os.Getenv("PCR_FORCE_CURSOR") == "1" // diagnostic only

func (s *session) sendCursor(m monitor, last *cursorReport, lastHandle *uintptr, lastSum *uint32) {
	x, y, show, h := readCursor()
	if forceCursor {
		show = true
	}
	sx := float64(x-m.x) / float64(m.w)
	sy := float64(y-m.y) / float64(m.h)
	vis := show && sx >= -0.02 && sx <= 1.02 && sy >= -0.02 && sy <= 1.02
	if vis && h != 0 && h != *lastHandle {
		*lastHandle = h
		// Windows hands out new handles for the same arrow; send the picture only
		// when its pixels truly change, so the viewer never reloads it needlessly.
		if img, hx, hy, w, ch, ok := cursorImage(h); ok {
			if sum := crc32.ChecksumIEEE(img); sum != *lastSum {
				*lastSum = sum
				s.send(map[string]any{"t": "curimg", "png": base64.StdEncoding.EncodeToString(img),
					"hx": hx, "hy": hy, "w": w, "h": ch})
			}
		}
	}
	if vis != last.show || math.Abs(sx-last.x) > 0.0004 || math.Abs(sy-last.y) > 0.0004 {
		*last = cursorReport{sx, sy, vis}
		s.send(map[string]any{"t": "cur", "x": sx, "y": sy, "show": vis})
	}
}

func (s *session) sendFrame(f frame, rects []image.Rectangle, q int) error {
	id := s.sent.Add(1)
	for i, data := range encodeRects(f, rects, q) {
		for _, m := range rectMessages(id, rects[i], data) {
			if err := s.vid.Send(m); err != nil {
				return err
			}
		}
	}
	return s.vid.Send(endMessage(id, f.w, f.h))
}
