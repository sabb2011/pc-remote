import { connect, normalizeCode, CODE_LEN } from './link.js?v=5';
import { Session } from './session.js?v=5';

const $ = (id) => document.getElementById(id);
const pretty = (c) => c.match(/.{1,4}/g)?.join('-') ?? '';
const STORE = 'pcremote.saved';
const E2E = new URLSearchParams(location.search).has('e2e'); // read before the URL is cleaned

const ERRORS = {
  brokers: 'Нет связи с серверами поиска. Проверьте интернет или попробуйте другую сеть.',
  offline: 'Компьютер не отвечает. Проверьте, что он включён, программа запущена, а код введён верно.',
  nat: 'Компьютер найден, но прямое соединение не установилось. Попробуйте другую сеть, например Wi‑Fi вместо мобильной. Если не поможет, нужен TURN‑сервер: см. README.',
};

function load() {
  try { return JSON.parse(localStorage.getItem(STORE)) ?? []; } catch { return []; }
}
function store(list) {
  try { localStorage.setItem(STORE, JSON.stringify(list)); } catch { /* private mode */ }
}

function renderSaved() {
  const list = load();
  $('saved').hidden = !list.length;
  $('savedList').replaceChildren(...list.map(({ code, name }) => {
    const li = document.createElement('li');
    const go = Object.assign(document.createElement('button'), { type: 'button', textContent: name });
    go.onclick = () => start(code, true);
    const del = Object.assign(document.createElement('button'), { type: 'button', textContent: 'Забыть' });
    del.setAttribute('aria-label', `Забыть ${name}`);
    del.onclick = () => { store(load().filter((x) => x.code !== code)); renderSaved(); };
    li.append(go, del);
    return li;
  }));
}

function fail(text) { $('error').textContent = text; $('error').hidden = !text; }

let abort = null;
async function start(code, remember) {
  if (abort) return;
  abort = new AbortController();
  fail('');
  $('go').disabled = true;
  $('status').hidden = false;
  try {
    const link = await connect(code, { signal: abort.signal, onStatus: (t) => { $('statusText').textContent = t; } });
    $('home').hidden = true;
    $('code').value = '';
    const session = new Session(link, {
      onName: (name) => {
        if (remember) store([{ code, name }, ...load().filter((x) => x.code !== code)]);
      },
    });
    if (E2E) window.__session = session; // test seam, inert otherwise
    fail(await session.finished);
  } catch (e) {
    if (e.kind !== 'aborted') fail(ERRORS[e.kind] ?? `Ошибка: ${e.message}`);
  } finally {
    abort = null;
    $('home').hidden = false;
    $('go').disabled = false;
    $('status').hidden = true;
    renderSaved();
  }
}

$('cancel').onclick = () => abort?.abort();
$('code').onblur = () => { $('code').value = pretty(normalizeCode($('code').value)); };
$('form').onsubmit = (e) => {
  e.preventDefault();
  const code = normalizeCode($('code').value);
  if (code.length !== CODE_LEN) {
    fail(`В коде должно быть ${CODE_LEN} букв и цифр, а введено ${code.length}.`);
    $('code').focus();
    return;
  }
  start(code, $('remember').checked);
};

// A QR link carries the code after "#", which browsers never send to the server.
function fromLink() {
  const code = normalizeCode(location.hash.slice(1));
  if (!location.hash) return;
  history.replaceState(null, '', location.pathname);
  if (code.length === CODE_LEN) { $('code').value = pretty(code); $('go').focus(); }
}
window.addEventListener('hashchange', fromLink);
renderSaved();
fromLink();
