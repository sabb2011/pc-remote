import { Touch } from './touch.js?v=5';

const $ = (id) => document.getElementById(id);

const PLAIN = [['Esc', 'Escape'], ['Tab', 'Tab'], ['Enter', 'Enter'], ['Backspace', 'Backspace'], ['Delete', 'Delete'],
  ['←', 'ArrowLeft', 'Влево'], ['↑', 'ArrowUp', 'Вверх'], ['↓', 'ArrowDown', 'Вниз'], ['→', 'ArrowRight', 'Вправо'],
  ['Home', 'Home'], ['End', 'End'], ['PgUp', 'PageUp'], ['PgDn', 'PageDown'], ['PrtSc', 'PrintScreen'],
  ...Array.from({ length: 12 }, (_, i) => [`F${i + 1}`, `F${i + 1}`])];
const COMBOS = [['Копировать', 'ControlLeft', 'KeyC'], ['Вставить', 'ControlLeft', 'KeyV'], ['Отменить', 'ControlLeft', 'KeyZ'],
  ['Alt+Tab', 'AltLeft', 'Tab'], ['Alt+F4', 'AltLeft', 'F4'], ['Рабочий стол', 'MetaLeft', 'KeyD'],
  ['Проводник', 'MetaLeft', 'KeyE'], ['Сменить язык', 'MetaLeft', 'Space'],
  ['Диспетчер задач', 'ControlLeft', 'ShiftLeft', 'Escape'], ['Найти', 'ControlLeft', 'KeyF']];

// Characters to physical keys, for shortcuts typed on a phone keyboard.
const KEY_OF = {};
[['qwertyuiop[]', 'йцукенгшщзхъ', 'QWERTYUIOP'], ["asdfghjkl;'", 'фывапролджэ', 'ASDFGHJKL'], ['zxcvbnm,.', 'ячсмитьбю', 'ZXCVBNM']]
  .forEach(([en, ru, keys]) => [...keys].forEach((k, i) => { KEY_OF[en[i]] = KEY_OF[ru[i]] = 'Key' + k; }));
for (const d of '0123456789') KEY_OF[d] = 'Digit' + d;
Object.assign(KEY_OF, { ' ': 'Space', '-': 'Minus', '=': 'Equal', '+': 'Equal', ',': 'Comma', '.': 'Period', '/': 'Slash' });

const PAD = '\u00a0'.repeat(8); // lets a phone keyboard delete even when nothing is typed

export class Session {
  constructor({ pc, ctl, vid }, { onName }) {
    Object.assign(this, { pc, ctl, vid, onName });
    this.finished = new Promise((r) => { this.finish = r; });
    this.off = new AbortController();
    this.canvas = $('screen');
    this.g = this.canvas.getContext('2d', { alpha: false });
    // The PC's own pointer, drawn as a separate layer. Created here (not in the
    // HTML) so a cached old page can never mismatch this script and break.
    this.rc = Object.assign(document.createElement('img'), { id: 'rcursor', alt: '', hidden: true });
    $('stage').appendChild(this.rc);
    this.cur = { x: 0.5, y: 0.5, hx: 0, hy: 0, w: 0, h: 0 };
    this.curShown = false; // debounced: a one-frame "hidden" must not blink
    this.diag = { img: 0, pos: 0, hide: 0, frames: 0 }; // live diagnostics for the View panel
    this.view = { zoom: 1, x: 0, y: 0 };
    this.mods = new Set();
    this.viewOnly = false; // "watch only": the site sends nothing to the PC
    this.info = { mons: [], cur: 0 };
    this.quality = 'balanced';
    this.touchMode = 'pad';
    this.rects = [];
    this.partial = null;
    this.chain = Promise.resolve();
    this.gotFrame = false;

    $('session').hidden = false;
    this.notice('Жду изображение…');
    // Tolerate a missing element (e.g. a cached older page), so one absent
    // button can never stop the whole session from working.
    const on = (t, e, f, o = {}) => t && t.addEventListener(e, f, { ...o, signal: this.off.signal });
    this.on = on;
    on(ctl, 'message', (e) => this.control(JSON.parse(e.data)));
    on(vid, 'message', (e) => this.video(e.data));
    on(ctl, 'close', () => this.end('Соединение с компьютером закрыто.'));
    on(pc, 'connectionstatechange', () => {
      if (pc.connectionState === 'disconnected') this.notice('Связь прервалась, восстанавливаю…');
      else if (pc.connectionState === 'connected') this.notice(this.gotFrame ? '' : 'Жду изображение…');
      else if (pc.connectionState === 'failed') this.end('Связь с компьютером потеряна.');
    });
    on(window, 'resize', () => this.layout());
    const ro = new ResizeObserver(() => this.layout());
    ro.observe($("stage"));
    this.off.signal.addEventListener("abort", () => ro.disconnect());
    this.bindBar();
    this.bindMouse();
    this.bindKeyboard();
    this.bindTyping();
    this.touch = new Touch(this, $('stage'));
  }

  send(m) { if (this.ctl.readyState === 'open') this.ctl.send(JSON.stringify(m)); }

  end(why = '') {
    if (this.off.signal.aborted) return;
    this.send({ t: 'rel' });
    this.off.abort();
    if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
    this.panel(null);
    $('typing').blur();
    $('session').hidden = true;
    setTimeout(() => this.pc.close(), 100);
    this.finish(why);
  }

  notice(text) { $('notice').textContent = text; $('notice').hidden = !text; }
  flash(text) {
    this.notice(text);
    clearTimeout(this.flashTimer);
    this.flashTimer = setTimeout(() => { if ($('notice').textContent === text) this.notice(''); }, 2500);
  }

  control(m) {
    if (m.t === 'info') {
      this.info = m;
      this.onName(m.name || 'Компьютер');
      document.title = `${m.name} — PC Remote`;
      this.off.signal.addEventListener('abort', () => { document.title = 'PC Remote'; }, { once: true });
      if (this.open === 'View') this.fillView();
    } else if (m.t === 'bye') {
      this.end(m.why === 'replaced' ? 'К компьютеру подключились с другого устройства.' : 'Доступ закрыт на самом компьютере.');
    } else if (m.t === 'curimg') {
      // The same shape can be re-sent many times (Windows hands out new cursor
      // handles for one arrow); reloading it each time is what makes it blink.
      this.diag.img++;
      const url = 'data:image/png;base64,' + m.png;
      if (url === this.curUrl) return;
      this.diag.imgNew = (this.diag.imgNew || 0) + 1;
      this.curUrl = url;
      const img = new Image();
      img.onload = () => {
        if (url !== this.curUrl) return;
        Object.assign(this.cur, { hx: m.hx, hy: m.hy, w: m.w, h: m.h });
        this.rc.src = url; // already decoded, so the swap shows no blank frame
        this.placeCursor();
      };
      img.src = url;
    } else if (m.t === 'cur') {
      this.diag.pos++;
      if (!m.show) this.diag.hide++;
      Object.assign(this.cur, { x: m.x, y: m.y });
      this.showCursor(m.show);
    } else if (m.t === 'blind') {
      this.notice(m.on ? 'Экран недоступен: на компьютере открыт запрос администратора (UAC) или экран блокировки.' : '');
    } else if (m.t === 'clip') {
      const box = $('clipText');
      if (box) { box.value = m.s; box.select(); }
      if (m.s) navigator.clipboard?.writeText(m.s).then(() => this.flash('Скопировано на это устройство'), () => {});
      else this.flash('В буфере компьютера нет текста');
    } else if (m.t === 'clipok') {
      this.flash(m.ok ? 'Текст в буфере компьютера' : 'Буфер обмена занят, попробуйте ещё раз');
    }
  }

  // ---- picture ----
  video(buf) {
    const v = new DataView(buf);
    const id = v.getUint32(1);
    if (v.getUint8(0) === 1) {
      const offset = v.getUint32(17);
      if (offset === 0) this.partial = { x: v.getUint16(5), y: v.getUint16(7), total: v.getUint32(13), got: 0, parts: [] };
      const p = this.partial;
      p.parts.push(new Uint8Array(buf, 21));
      p.got += buf.byteLength - 21;
      if (p.got >= p.total) {
        this.rects.push({ x: p.x, y: p.y, img: createImageBitmap(new Blob(p.parts, { type: 'image/jpeg' })) });
        this.partial = null;
      }
    } else {
      const rects = this.rects;
      const [w, h] = [v.getUint16(5), v.getUint16(7)];
      this.rects = [];
      const images = Promise.all(rects.map((r) => r.img));
      images.catch(() => {});
      this.chain = this.chain.then(async () => {
        try {
          const list = await images;
          if (this.canvas.width !== w || this.canvas.height !== h) {
            this.canvas.width = w;
            this.canvas.height = h;
            this.layout();
          }
          list.forEach((img, i) => { this.g.drawImage(img, rects[i].x, rects[i].y); img.close(); });
          if (!this.gotFrame) { this.gotFrame = true; this.notice(''); }
          this.diag.frames++;
        } finally { this.send({ t: 'ack', f: id }); }
      }).catch(() => {});
    }
  }

  layout() {
    const s = $('stage').getBoundingClientRect();
    const { width: w, height: h } = this.canvas;
    const v = this.view;
    this.scale = Math.min(s.width / w, s.height / h) * v.zoom;
    const fit = (size, room, pos) => (size <= room ? (room - size) / 2 : Math.min(0, Math.max(room - size, pos)));
    v.x = fit(w * this.scale, s.width, v.x);
    v.y = fit(h * this.scale, s.height, v.y);
    this.canvas.style.transform = `translate(${v.x}px,${v.y}px) scale(${this.scale})`;
    this.placeCursor();
  }

  // showCursor hides the pointer only after it has stayed hidden briefly, so a
  // single stray "hidden" report cannot make it blink.
  showCursor(show) {
    if (show) {
      clearTimeout(this.curHideTimer);
      this.curHideTimer = null;
      this.curShown = true;
      this.placeCursor();
    } else if (this.curShown && !this.curHideTimer) {
      this.curHideTimer = setTimeout(() => {
        this.curHideTimer = null;
        this.curShown = false;
        this.rc.hidden = true;
      }, 400);
    } else {
      this.placeCursor(); // keep moving while the hide is still pending
    }
  }

  // placeCursor puts the PC's pointer layer where the real cursor is, scaled to
  // match the picture, with its hotspot on the exact point.
  placeCursor() {
    const el = this.rc;
    const c = this.cur;
    const mon = this.info.mons[this.info.cur];
    if (!this.curShown || !c.w || !mon || !this.scale) { el.hidden = true; return; }
    const cs = this.scale * (this.canvas.width / mon.w);
    el.hidden = false;
    el.style.width = `${c.w * cs}px`;
    el.style.height = `${c.h * cs}px`;
    el.style.left = `${this.view.x + c.x * this.canvas.width * this.scale - c.hx * cs}px`;
    el.style.top = `${this.view.y + c.y * this.canvas.height * this.scale - c.hy * cs}px`;
  }

  // A point on the page as a share of the remote screen, 0..1.
  toScreen(px, py) {
    const s = $('stage').getBoundingClientRect();
    const c = (n) => Math.min(1, Math.max(0, n));
    return [c((px - s.left - this.view.x) / (this.canvas.width * this.scale)), c((py - s.top - this.view.y) / (this.canvas.height * this.scale))];
  }

  zoomAt(px, py, zoom) {
    const s = $('stage').getBoundingClientRect();
    const v = this.view;
    const k = Math.min(8, Math.max(1, zoom)) / v.zoom;
    const [ox, oy] = [px - s.left, py - s.top];
    v.x = ox - (ox - v.x) * k;
    v.y = oy - (oy - v.y) * k;
    v.zoom *= k;
    this.layout();
  }

  // Keeps the remote pointer in sight while zoomed in.
  follow(x, y) {
    if (this.view.zoom <= 1) return;
    const s = $('stage').getBoundingClientRect();
    const v = this.view;
    const px = v.x + x * this.canvas.width * this.scale;
    const py = v.y + y * this.canvas.height * this.scale;
    const [mx, my] = [s.width * 0.25, s.height * 0.25];
    v.x += Math.max(0, mx - px) - Math.max(0, px - (s.width - mx));
    v.y += Math.max(0, my - py) - Math.max(0, py - (s.height - my));
    this.layout();
  }

  // ---- mouse ----
  move(x, y) {
    this.pos = [x, y];
    if (this.moveQueued) return;
    this.moveQueued = true;
    requestAnimationFrame(() => this.flushMove());
  }
  flushMove() {
    if (!this.moveQueued) return;
    this.moveQueued = false;
    if (this.viewOnly) return;
    this.send({ t: 'mm', x: this.pos[0], y: this.pos[1] });
  }
  button(b, d) { if (this.viewOnly) return; this.flushMove(); this.send({ t: 'mb', b, d }); if (!d) this.releaseMods(); }
  click(b) { this.button(b, true); this.button(b, false); }

  bindMouse() {
    const stage = $('stage');
    const mouse = (f) => (e) => { if (e.pointerType !== 'touch') { e.preventDefault(); f(e); } };
    this.on(stage, 'pointermove', mouse((e) => this.move(...this.toScreen(e.clientX, e.clientY))));
    // Pointer events report only the first button of a chord, so buttons use mouse events.
    this.on(stage, 'pointerdown', (e) => { if (e.pointerType !== 'touch') { stage.setPointerCapture(e.pointerId); this.lastMouse = true; } else this.lastMouse = false; });
    this.on(stage, 'mousedown', (e) => {
      if (!this.lastMouse) return;
      e.preventDefault();
      document.activeElement?.blur();
      this.move(...this.toScreen(e.clientX, e.clientY));
      this.button(e.button, true);
    });
    this.on(window, 'mouseup', (e) => { if (this.lastMouse) { if (e.button > 2) e.preventDefault(); this.button(e.button, false); } });
    this.on(stage, 'contextmenu', (e) => e.preventDefault());
    this.on(stage, 'wheel', (e) => {
      e.preventDefault();
      const unit = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 800 : 1;
      this.scroll(e.deltaX * unit * 1.2, e.deltaY * unit * 1.2);
    }, { passive: false });
  }

  scroll(dx, dy) {
    if (this.viewOnly) return;
    this.sx = (this.sx ?? 0) + dx;
    this.sy = (this.sy ?? 0) + dy;
    const [ix, iy] = [Math.trunc(this.sx), Math.trunc(this.sy)];
    if (!ix && !iy) return;
    this.sx -= ix;
    this.sy -= iy;
    this.flushMove();
    this.send({ t: 'wh', dx: ix, dy: iy });
  }

  // ---- keys ----
  key(c, d) { if (this.viewOnly) return; this.send({ t: 'k', c, d }); }
  press(...codes) {
    for (const c of codes) this.key(c, true);
    for (const c of codes.reverse()) this.key(c, false);
    this.releaseMods();
  }
  toggleMod(c) {
    const on = !this.mods.has(c);
    if (on) this.mods.add(c); else this.mods.delete(c);
    this.key(c, on);
    this.showMods();
  }
  releaseMods() {
    for (const c of this.mods) this.key(c, false);
    this.mods.clear();
    this.showMods();
  }
  showMods() {
    document.querySelectorAll('[data-mod]').forEach((b) => b.setAttribute('aria-pressed', this.mods.has(b.dataset.mod)));
  }

  bindKeyboard() {
    const own = (e) => e.target.closest?.('textarea, input') || (e.target.closest?.('button') && ['Tab', 'Enter', 'Space'].includes(e.code));
    const down = new Set();
    this.on(window, 'keydown', (e) => {
      if (own(e) || !e.code) return;
      e.preventDefault();
      down.add(e.code);
      this.key(e.code, true);
    });
    this.on(window, 'keyup', (e) => {
      if (!down.delete(e.code)) return;
      e.preventDefault();
      this.key(e.code, false);
      // macOS reports no keyup for keys released while Cmd is held.
      if (e.code.startsWith('Meta')) { for (const c of down) this.key(c, false); down.clear(); }
    });
    const release = () => { down.clear(); this.mods.clear(); this.showMods(); this.send({ t: 'rel' }); };
    this.on(window, 'blur', release);
    this.on(document, 'visibilitychange', () => document.hidden && release());
  }

  // Text from a phone keyboard: compares the field with its last state, which
  // works with suggestions and swipe typing too.
  bindTyping() {
    const box = $('typing');
    let last = PAD;
    const reset = () => { box.value = last = PAD; box.setSelectionRange(PAD.length, PAD.length); };
    this.on(box, 'focus', () => { reset(); $('bKeyboard').setAttribute('aria-pressed', 'true'); });
    this.on(box, 'blur', () => $('bKeyboard').setAttribute('aria-pressed', 'false'));
    this.on(box, 'input', (e) => {
      if (this.viewOnly) { last = box.value; return; }
      const [a, b] = [Array.from(last), Array.from(box.value)];
      let i = 0;
      while (i < a.length && i < b.length && a[i] === b[i]) i++;
      last = box.value;
      for (let n = a.length - i; n > 0; n--) this.press('Backspace');
      const added = b.slice(i);
      if (this.mods.size && added.length === 1 && KEY_OF[added[0].toLowerCase()]) this.press(KEY_OF[added[0].toLowerCase()]);
      else {
        added.join('').split('\n').forEach((part, n) => {
          if (n) this.press('Enter');
          for (let k = 0; k < part.length; k += 500) this.send({ t: 'txt', s: part.slice(k, k + 500) });
        });
      }
      if (!e.isComposing && (b.length < 4 || b.length > 200 || box.value.includes('\n'))) reset();
    });
    this.on(box, 'keydown', (e) => {
      if (['Tab', 'Escape', 'ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown'].includes(e.code)) { e.preventDefault(); this.press(e.code); }
    });
  }

  // ---- bar and panels ----
  bindBar() {
    // Keeps the phone keyboard open while the buttons are used.
    for (const el of [$('bar'), $('panel')]) this.on(el, 'pointerdown', (e) => { if (e.target.closest('button')) this.typing = document.activeElement === $('typing'); });
    for (const el of [$('bar'), $('panel')]) this.on(el, 'mousedown', (e) => { if (e.target.closest('button')) e.preventDefault(); });
    this.on($('bKeyboard'), 'click', () => {
      if (this.viewOnly) return this.flash('Включён просмотр: управление выключено');
      if (this.typing) $('typing').blur(); else $('typing').focus();
    });
    for (const p of ['Keys', 'Clip', 'View']) this.on($('b' + p), 'click', () => this.panel(this.open === p ? null : p));
    this.on($('bWatch'), 'click', () => this.setViewOnly(!this.viewOnly));
    this.on($('bExit'), 'click', () => this.end());
  }

  // setViewOnly switches between controlling the PC and only watching it. In
  // watch mode nothing is sent to the PC, so its cursor stops reacting to touch.
  setViewOnly(on) {
    this.viewOnly = on;
    $('bWatch')?.setAttribute('aria-pressed', on);
    $('session').classList.toggle('watching', on);
    if (on) {
      this.send({ t: 'rel' }); // let go of anything held down
      this.mods.clear();
      this.showMods();
      $('typing').blur();
      if (this.open === 'Keys' || this.open === 'Clip') this.panel(null);
    }
    this.flash(on ? 'Только просмотр — управление выключено' : 'Управление включено');
  }

  panel(name) {
    this.open = name;
    clearInterval(this.diagTimer);
    for (const p of ['Keys', 'Clip', 'View']) $('b' + p).setAttribute('aria-expanded', p === name);
    const box = $('panel');
    box.hidden = !name;
    box.replaceChildren(...(name ? [$('t' + name).content.cloneNode(true)] : []));
    if (name) this['fill' + name]();
  }

  fillKeys() {
    const make = (label, codes, title) => {
      const b = Object.assign(document.createElement('button'), { type: 'button', textContent: label });
      if (title) b.setAttribute('aria-label', title);
      b.onclick = () => this.press(...codes);
      return b;
    };
    $('plain').append(...PLAIN.map(([l, c, t]) => make(l, [c], t)));
    $('combos').append(...COMBOS.map(([l, ...c]) => make(l, c)));
    document.querySelectorAll('[data-mod]').forEach((b) => { b.onclick = () => this.toggleMod(b.dataset.mod); });
    this.showMods();
  }

  fillClip() {
    $('clipSend').onclick = () => {
      const s = $('clipText').value;
      if (this.viewOnly) this.flash('Включён просмотр: управление выключено');
      else if (s.length > 12000) this.flash('Слишком длинный текст: можно до 12 000 знаков');
      else this.send({ t: 'clipset', s });
    };
    $('clipGet').onclick = () => this.send({ t: 'clipget' });
  }

  fillView() {
    const mark = (sel, attr, val) => document.querySelectorAll(sel).forEach((b) => b.setAttribute('aria-pressed', b.dataset[attr] === String(val)));
    $('vMon').hidden = this.info.mons.length < 2;
    $('vMon').querySelector('.row').replaceChildren(...this.info.mons.map((m, i) => {
      const b = Object.assign(document.createElement('button'), { type: 'button', textContent: `${i + 1}: ${m.w}×${m.h}` });
      b.dataset.mon = i;
      b.onclick = () => { this.info.cur = i; this.send({ t: 'mon', i }); this.view = { zoom: 1, x: 0, y: 0 }; mark('[data-mon]', 'mon', i); };
      return b;
    }));
    mark('[data-mon]', 'mon', this.info.cur);
    document.querySelectorAll('[data-q]').forEach((b) => { b.onclick = () => { this.quality = b.dataset.q; this.send({ t: 'q', s: this.quality }); mark('[data-q]', 'q', this.quality); }; });
    mark('[data-q]', 'q', this.quality);
    $('vTouch').hidden = !navigator.maxTouchPoints;
    const hint = () => {
      mark('[data-touch]', 'touch', this.touchMode);
      $('touchHint').textContent = this.touchMode === 'pad'
        ? 'Палец двигает курсор. Касание — клик, двумя пальцами — правый клик. Двойное касание с удержанием — перетаскивание. Два пальца — прокрутка и масштаб.'
        : 'Касание — клик в этом месте, долгое нажатие — правый клик, движение — перетаскивание. Два пальца — прокрутка и масштаб.';
    };
    document.querySelectorAll('[data-touch]').forEach((b) => { b.onclick = () => { this.touchMode = b.dataset.touch; hint(); }; });
    hint();
    $('full').hidden = !document.fullscreenEnabled;
    $('full').onclick = async () => {
      if (document.fullscreenElement) {
        await document.exitFullscreen();
        screen.orientation?.unlock?.();
      } else {
        await document.documentElement.requestFullscreen();
        // Turn the phone to landscape: a remote screen is wider than it is tall.
        try { await screen.orientation?.lock?.('landscape'); } catch { /* unsupported, e.g. iOS */ }
        // Lets Esc, Win and Alt+Tab reach the remote PC in Chrome and Edge.
        navigator.keyboard?.lock?.().catch(() => {});
      }
      this.panel(null);
    };
    // Live diagnostics, so we can see why the cursor behaves as it does.
    const diag = Object.assign(document.createElement('p'), { className: 'hint' });
    diag.style.marginTop = '12px';
    $('panel').append(diag);
    const update = () => {
      const d = this.diag;
      diag.textContent = `Диагностика · кадров: ${d.frames} · курсор-картинок: ${d.img} (разных: ${d.imgNew || 0}) · позиций: ${d.pos} · из них «скрыт»: ${d.hide} · показан сейчас: ${this.rc.hidden ? 'нет' : 'да'}`;
    };
    update();
    this.diagTimer = setInterval(update, 250);
    this.off.signal.addEventListener('abort', () => clearInterval(this.diagTimer), { once: true });
  }
}
