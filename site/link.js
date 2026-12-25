// Connection to the PC: finds it through MQTT brokers, then talks directly
// over WebRTC. Everything sent to a broker is encrypted with the access code.
import { BROKERS, ICE_SERVERS } from './config.js?v=4';

const ALPHABET = '0123456789ABCDEFGHJKMNPQRSTVWXYZ';
export const CODE_LEN = 20;

export function normalizeCode(s) {
  return [...s.toUpperCase().replace(/O/g, '0').replace(/[IL]/g, '1')]
    .filter((c) => ALPHABET.includes(c)).join('');
}

const enc = new TextEncoder();
const dec = new TextDecoder();
const hex = (b) => [...b].map((x) => x.toString(16).padStart(2, '0')).join('');

export async function deriveSecrets(code) {
  const base = await crypto.subtle.importKey('raw', enc.encode(code), 'HKDF', false, ['deriveBits', 'deriveKey']);
  const params = (info) => ({ name: 'HKDF', hash: 'SHA-256', salt: enc.encode('pc-remote-v1'), info: enc.encode(info) });
  const room = hex(new Uint8Array(await crypto.subtle.deriveBits(params('room'), base, 128)));
  const key = await crypto.subtle.deriveKey(params('key'), base, { name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
  return { room, key };
}

async function seal(key, obj, aad) {
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const ct = new Uint8Array(await crypto.subtle.encrypt(
    { name: 'AES-GCM', iv, additionalData: enc.encode(aad) }, key, enc.encode(JSON.stringify(obj))));
  let s = '';
  for (const b of [...iv, ...ct]) s += String.fromCharCode(b);
  return btoa(s);
}

async function open(key, msg, aad) {
  const raw = Uint8Array.from(atob(msg), (c) => c.charCodeAt(0));
  const plain = await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv: raw.slice(0, 12), additionalData: enc.encode(aad) }, key, raw.slice(12));
  return JSON.parse(dec.decode(plain));
}

const wait = (ms) => new Promise((r) => setTimeout(r, ms));

export class LinkError extends Error {
  constructor(kind) { super(kind); this.kind = kind; }
}

// connect resolves with {pc, ctl, vid} or rejects with LinkError:
// 'brokers' no broker reachable, 'offline' no answer from the PC,
// 'nat' the PC answered but no direct path was found, 'aborted'.
export async function connect(code, { onStatus, signal }) {
  const { room, key } = await deriveSecrets(code);
  const sid = hex(crypto.getRandomValues(new Uint8Array(16)));
  const pc = new RTCPeerConnection({ iceServers: ICE_SERVERS });
  const ctl = pc.createDataChannel('ctl');
  const vid = pc.createDataChannel('vid');
  vid.binaryType = 'arraybuffer';

  const clients = [];
  let timer;
  let giveUp;
  const failed = new Promise((_, reject) => { giveUp = (kind) => reject(new LinkError(kind)); });
  failed.catch(() => {});
  const onAbort = () => giveUp('aborted');
  if (signal.aborted) onAbort();
  signal.addEventListener('abort', onAbort);

  try {
    onStatus('Ищу компьютер…');
    await pc.setLocalDescription(await pc.createOffer());
    await Promise.race([failed, wait(3000), new Promise((r) => {
      const check = () => pc.iceGatheringState === 'complete' && r();
      pc.addEventListener('icegatheringstatechange', check);
      check();
    })]);
    const offer = await seal(key, { t: 'offer', sid, sdp: pc.localDescription.sdp }, 'to-agent');

    let anyBroker = false;
    const answer = new Promise((resolve) => {
      for (const url of BROKERS) {
        const c = mqtt.connect(url, { timerVariant: 'native', reconnectPeriod: 3000, connectTimeout: 8000, clientId: 'pcs' + hex(crypto.getRandomValues(new Uint8Array(8))) });
        clients.push(c);
        c.on('error', () => {});
        c.on('connect', () => {
          anyBroker = true;
          c.subscribe(`pcr1/${room}/c/${sid}`, { qos: 1 }, (err) => {
            if (!err) c.publish(`pcr1/${room}/a`, offer);
          });
        });
        c.on('message', async (_topic, payload) => {
          try {
            const m = await open(key, dec.decode(payload), 'to-client:' + sid);
            if (m.t === 'answer' && m.sid === sid) resolve(m.sdp);
          } catch { /* not from our PC */ }
        });
      }
      timer = setInterval(() => {
        for (const c of clients) if (c.connected) c.publish(`pcr1/${room}/a`, offer);
      }, 4000);
    });
    const sdp = await Promise.race([failed, answer,
      wait(20000).then(() => { throw new LinkError(anyBroker ? 'offline' : 'brokers'); })]);
    clearInterval(timer);

    onStatus('Компьютер найден, соединяюсь напрямую…');
    const opened = Promise.all([ctl, vid].map((d) => new Promise((r) => {
      if (d.readyState === 'open') r(); else d.addEventListener('open', r, { once: true });
    })));
    pc.addEventListener('connectionstatechange', () => pc.connectionState === 'failed' && giveUp('nat'));
    await pc.setRemoteDescription({ type: 'answer', sdp });
    await Promise.race([failed, opened, wait(30000).then(() => { throw new LinkError('nat'); })]);
    return { pc, ctl, vid };
  } catch (e) {
    pc.close();
    throw e;
  } finally {
    clearInterval(timer);
    signal.removeEventListener('abort', onAbort);
    for (const c of clients) c.end(true);
  }
}
