// Touch gestures. "pad": the finger moves the pointer like on a touchpad.
// "direct": the finger touches the remote screen itself.
const TAP_MS = 250;
const HOLD_MS = 500;
const SLOP = 8;

export class Touch {
  constructor(s, stage) {
    this.s = s;
    this.points = new Map();
    this.lastTap = 0;
    const on = (e, f) => s.on(stage, e, (ev) => { if (ev.pointerType === 'touch') { ev.preventDefault(); f(ev); } });
    on('pointerdown', (e) => { stage.setPointerCapture(e.pointerId); this.down(e); });
    on('pointermove', (e) => this.moved(e));
    on('pointerup', (e) => this.up(e, false));
    on('pointercancel', (e) => this.up(e, true));
    s.on(stage, 'touchstart', (e) => e.preventDefault(), { passive: false });
    s.pos ??= [0.5, 0.5];
  }

  down(e) {
    const s = this.s;
    this.points.set(e.pointerId, [e.clientX, e.clientY]);
    if (this.points.size === 1) {
      this.t0 = performance.now();
      this.start = [e.clientX, e.clientY];
      this.max = 1;
      this.far = false;
      this.done = false;
      this.dragging = false;
      this.armed = s.touchMode === 'pad' && this.t0 - this.lastTap < 300;
      if (s.touchMode === 'direct') {
        s.move(...s.toScreen(...this.start));
        this.hold = setTimeout(() => { this.done = true; s.click(2); navigator.vibrate?.(15); }, HOLD_MS);
      }
    } else {
      clearTimeout(this.hold);
      this.max = Math.max(this.max, this.points.size);
      if (this.dragging) { this.dragging = false; s.button(0, false); this.done = true; }
      this.pinch = this.measure();
      this.gesture = null;
    }
  }

  measure() {
    const [a, b] = [...this.points.values()];
    return { x: (a[0] + b[0]) / 2, y: (a[1] + b[1]) / 2, d: Math.hypot(a[0] - b[0], a[1] - b[1]) };
  }

  moved(e) {
    const s = this.s;
    const p = this.points.get(e.pointerId);
    if (!p) return;
    const [dx, dy] = [e.clientX - p[0], e.clientY - p[1]];
    this.points.set(e.pointerId, [e.clientX, e.clientY]);

    if (this.points.size === 2) {
      const m = this.measure();
      const o = this.pinch;
      if (!this.gesture) {
        if (Math.abs(m.d - o.d) > 24) this.gesture = 'zoom';
        else if (Math.hypot(m.x - o.x, m.y - o.y) > SLOP) this.gesture = 'scroll';
        else return;
        this.far = true;
      }
      if (this.gesture === 'zoom') {
        s.view.x += m.x - o.x;
        s.view.y += m.y - o.y;
        s.zoomAt(m.x, m.y, s.view.zoom * (m.d / Math.max(o.d, 1)));
      } else if (s.touchMode === 'direct' && s.view.zoom > 1) {
        s.view.x += m.x - o.x;
        s.view.y += m.y - o.y;
        s.layout();
      } else s.scroll((o.x - m.x) * 3, (o.y - m.y) * 3);
      this.pinch = m;
      return;
    }
    if (this.points.size !== 1 || this.max > 1 || this.done) return;
    if (!this.far) {
      if (Math.hypot(e.clientX - this.start[0], e.clientY - this.start[1]) < SLOP) return;
      this.far = true;
      clearTimeout(this.hold);
      if (s.touchMode === 'direct' || this.armed) { this.dragging = true; s.button(0, true); }
    }
    if (s.touchMode === 'direct') s.move(...s.toScreen(e.clientX, e.clientY));
    else {
      const speed = 1.2 + Math.min(2, Math.hypot(dx, dy) / 12);
      const c = (n) => Math.min(1, Math.max(0, n));
      const x = c(s.pos[0] + (dx * speed) / (s.canvas.width * s.scale));
      const y = c(s.pos[1] + (dy * speed) / (s.canvas.height * s.scale));
      s.move(x, y);
      s.follow(x, y);
    }
  }

  up(e, cancelled) {
    const s = this.s;
    if (!this.points.delete(e.pointerId)) return;
    clearTimeout(this.hold);
    if (this.points.size) return;
    if (this.dragging) { this.dragging = false; s.button(0, false); return; }
    if (cancelled || this.far || this.done) return;
    const quick = performance.now() - this.t0 < TAP_MS + (this.max > 1 ? 150 : 0);
    if (this.max === 2 && quick) s.click(2);
    else if (this.max === 1 && (quick || s.touchMode === 'direct')) {
      s.click(0);
      this.lastTap = performance.now();
    }
  }
}
