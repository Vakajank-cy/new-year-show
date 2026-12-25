// Shared by the TV page and the phone page: connection, language, sound and small helpers.
const $ = i => document.getElementById(i);
const el = (tag, cls, txt) => { const e = document.createElement(tag); if (cls) e.className = cls; if (txt != null) e.textContent = txt; return e; };
const LANGS = ['lt', 'ru', 'en'];
const store = { get(k, d) { try { return JSON.parse(localStorage[k]) ?? d; } catch (e) { return d; } }, set(k, v) { try { localStorage[k] = JSON.stringify(v); } catch (e) {} } };
let lang = store.get('lang', LANGS.includes(navigator.language.slice(0, 2)) ? navigator.language.slice(0, 2) : 'lt');
const t = k => T[lang][k];
function langButtons(box, redraw) {
  box.replaceChildren(...LANGS.map(l => { const b = el('button', '', l.toUpperCase()); b.setAttribute('aria-pressed', l === lang); b.onclick = () => { lang = l; store.set('lang', l); langButtons(box, redraw); redraw(); }; return b; }));
  document.documentElement.lang = lang;
}
// A connection that comes back by itself. on(message) gets every message; status(true/false) follows the link.
function connect(role, on, status) {
  let ws, tries = 0, dead = false;
  let key = store.get('key', '');
  if (!key) { key = [...crypto.getRandomValues(new Uint8Array(16))].map(x => x.toString(16).padStart(2, '0')).join(''); store.set('key', key); }
  const open = () => {
    if (dead) return;
    ws = new WebSocket(`ws${location.protocol === 'https:' ? 's' : ''}://${location.host}/ws?role=${role}&key=${key}`);
    ws.onopen = () => { tries = 0; status && status(true); };
    ws.onmessage = e => { const m = JSON.parse(e.data); if (m.t === 'replaced') dead = true; on(m); };
    ws.onclose = () => { status && status(false); if (!dead) setTimeout(open, Math.min(3000, 300 * ++tries)); };
  };
  open();
  document.addEventListener('visibilitychange', () => { if (!document.hidden && ws.readyState > 1 && !dead) { tries = 0; } });
  return m => ws.readyState === 1 && ws.send(JSON.stringify(m));
}
let ac;
const wake = () => { try { ac = ac || new (window.AudioContext || window.webkitAudioContext)(); ac.resume(); } catch (e) {} };
addEventListener('pointerdown', wake); addEventListener('keydown', wake);
function beep(notes, type = 'triangle', vol = .16) {
  if (!ac || ac.state !== 'running') return;
  notes.forEach(([f, at, d]) => { const o = ac.createOscillator(), g = ac.createGain(), n = ac.currentTime + at; o.type = type; o.frequency.value = f; g.gain.setValueAtTime(vol, n); g.gain.exponentialRampToValueAtTime(.001, n + d); o.connect(g); g.connect(ac.destination); o.start(n); o.stop(n + d); });
}
let nb;
function noise(freq, dur, vol = .3, at = 0, type = 'lowpass') {
  if (!ac || ac.state !== 'running') return;
  if (!nb) { nb = ac.createBuffer(1, ac.sampleRate * 2, ac.sampleRate); const d = nb.getChannelData(0); for (let i = 0; i < d.length; i++) d[i] = Math.random() * 2 - 1; }
  const s = ac.createBufferSource(), f = ac.createBiquadFilter(), g = ac.createGain(), n = ac.currentTime + at;
  s.buffer = nb; f.type = type; f.frequency.setValueAtTime(freq, n); f.frequency.exponentialRampToValueAtTime(Math.max(40, freq * .15), n + dur); g.gain.setValueAtTime(vol, n); g.gain.exponentialRampToValueAtTime(.001, n + dur); s.connect(f); f.connect(g); g.connect(ac.destination); s.start(n, Math.random()); s.stop(n + dur);
}
// The phone's way in: asks for a name until the server knows this phone. Returns {send, me}.
function phoneApp({ onState, onMsg, draw, joinArt }) {
  const P = { me: null, state: null, ok: true, err: '' };
  const J = { lt: ['Kuo tu vardu?', 'Vardas', 'Prisijungti', { taken: 'Toks vardas jau yra. Pridėk raidę.', full: 'Vietų nebėra.' }, 'Nėra ryšio. Patikrink Wi-Fi.', 'Laukiam televizoriaus…'], ru: ['Как тебя зовут?', 'Имя', 'Войти', { taken: 'Такое имя уже есть. Добавь букву.', full: 'Мест больше нет.' }, 'Нет связи. Проверь Wi-Fi.', 'Ждём телевизор…'], en: ["What's your name?", 'Name', 'Join', { taken: 'That name is taken. Add a letter.', full: 'No room left.' }, 'No connection. Check the Wi-Fi.', 'Waiting for the TV…'] };
  const show = () => {
    const j = J[lang]; $('nm').textContent = P.ok ? P.me ? P.me.name : document.title : j[4];
    if (!P.me) {
      const f = el('form', 'join'), i = el('input'); i.id = 'name'; i.maxLength = 14; i.placeholder = j[1]; i.setAttribute('aria-label', j[1]); i.autocomplete = 'off'; i.value = $('name') ? $('name').value : store.get('name', '');
      f.innerHTML = joinArt || ''; f.append(el('h1', '', j[0]), i, el('button', 'go', j[2])); if (P.err) f.append(el('p', '', j[3][P.err] || ''));
      f.onsubmit = e => { e.preventDefault(); if (i.value.trim()) { store.set('name', i.value.trim()); P.err = ''; P.raw({ t: 'join', name: i.value }); } };
      $('v').className = ''; $('v').replaceChildren(f); return;
    }
    if (!P.state) { $('v').className = ''; $('v').replaceChildren(el('h1', '', j[5])); return; }
    draw();
  };
  P.redraw = show;
  P.raw = connect('phone', m => {
    if (m.t === 'who') { P.me = null; const n = store.get('name', ''); show(); if (n && !P.asked) { P.asked = true; } }
    if (m.t === 'kicked') { P.me = null; P.state = null; show(); }
    if (m.t === 'err') { P.err = m.e; show(); }
    if (m.t === 'you') { P.me = m; show(); }
    if (m.t === 'state') { const old = P.state; P.state = m.d; onState && onState(m.d, old); if (P.me) show(); }
    if (m.t === 'msg') onMsg && onMsg(m.d);
  }, ok => { P.ok = ok; if (P.me || !ok) $('nm').textContent = ok && P.me ? P.me.name : J[lang][4]; if (ok && !P.me) show(); });
  P.send = d => P.raw({ t: 'x', d });
  langButtons($('langs'), show);
  return P;
}
