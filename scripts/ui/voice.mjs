// Talking hands-free (0271) and hearing messages read aloud (0272), in
// headless Chromium with a made-up voice as its microphone: tones that come
// and go like syllables, then silence. Earshot's modules go by loudness, so
// they take it for speech; the stand-in (earshot.py) gives the words.
//
// Run through scripts/ui-test.sh, which starts the server:
//   node scripts/ui/voice.mjs <chrome> <base URL> <seed.json> <screenshot dir> <stand-in URL>
import { spawn } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [CHROME, BASE, SEED, SHOTS, ES] = process.argv.slice(2);
if (!ES) { console.error('usage: voice.mjs <chrome> <base URL> <seed.json> <screenshot dir> <stand-in URL>'); process.exit(2); }
const seed = JSON.parse(readFileSync(SEED, 'utf8'));
const ROOM = seed.rooms[1], AGENTS = seed.alerts_room;
mkdirSync(SHOTS, { recursive: true });
const sleep = ms => new Promise(r => setTimeout(r, ms));
let failures = 0;
const check = (ok, what, got) => { if (!ok) failures++; console.log((ok ? '  ok   ' : '  FAIL ') + what + (!ok && got !== undefined ? '  → ' + JSON.stringify(got) : '')); };

// voice is a WAV: quiet, "speech" for the seconds given, then quiet.
function voice(path, seconds) {
  const rate = 48000, n = Math.round(rate * (0.8 + seconds + 30)), pcm = Buffer.alloc(44 + n * 2);
  pcm.write('RIFF', 0); pcm.writeUInt32LE(36 + n * 2, 4); pcm.write('WAVEfmt ', 8); pcm.writeUInt32LE(16, 16);
  pcm.writeUInt16LE(1, 20); pcm.writeUInt16LE(1, 22); pcm.writeUInt32LE(rate, 24); pcm.writeUInt32LE(rate * 2, 28);
  pcm.writeUInt16LE(2, 32); pcm.writeUInt16LE(16, 34); pcm.write('data', 36); pcm.writeUInt32LE(n * 2, 40);
  let phase = 0;
  for (let i = 0; i < n; i++) {
    const t = i / rate - 0.8, on = t > 0 && t < seconds;
    let v = (Math.random() - 0.5) * 0.002;
    if (on) {
      const loud = Math.sqrt(Math.max(0, Math.sin(2 * Math.PI * 3 * t)));
      phase += 2 * Math.PI * (140 + 30 * Math.sin(2 * Math.PI * 1.3 * t)) / rate;
      for (let h = 1; h < 9; h++) v += loud * Math.sin(phase * h) * 0.25 / h;
    }
    pcm.writeInt16LE(Math.round(v * 32000), 44 + i * 2);
  }
  writeFileSync(path, pcm);
}

// browser runs f in a fresh Chromium whose microphone plays wav once.
async function browser(name, wav, f, { width = 1280, height = 800, touch = false } = {}) {
  if (process.env.ONLY && !name.includes(process.env.ONLY)) return;
  console.log(name);
  const port = 9300 + Math.floor(Math.random() * 600);
  const profile = mkdtempSync(join(tmpdir(), 'agora-voice-'));
  // Its audio process may not read the file from inside its sandbox.
  const chrome = spawn(CHROME, ['--headless', '--use-mock-keychain', '--password-store=basic', '--disable-gpu', '--mute-audio', `--remote-debugging-port=${port}`,
    '--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream', `--use-file-for-fake-audio-capture=${wav}%noloop`, '--disable-features=AudioServiceSandbox,AudioServiceOutOfProcess',
    `--user-data-dir=${profile}`, `--window-size=${width},${height}`, 'about:blank'], { stdio: 'ignore' });
  let seq = 0;
  const pending = new Map(), errors = [];
  try {
    let page;
    for (let i = 0; i < 75 && !page; i++) { try { page = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find(t => t.type === 'page'); } catch {} if (!page) await sleep(200); }
    const ws = new WebSocket(page.webSocketDebuggerUrl);
    await new Promise((r, j) => { ws.onopen = r; ws.onerror = j; });
    ws.onmessage = m => {
      const d = JSON.parse(m.data);
      if (d.id) { pending.get(d.id)?.(d); pending.delete(d.id); }
      if (d.method === 'Runtime.exceptionThrown') errors.push(d.params.exceptionDetails.exception?.description || d.params.exceptionDetails.text);
      if (d.method === 'Log.entryAdded' && /Content Security Policy/.test(d.params.entry.text)) errors.push(d.params.entry.text);
    };
    const send = (method, params = {}) => new Promise(r => { const i = ++seq; pending.set(i, r); ws.send(JSON.stringify({ id: i, method, params })); });
    const ev = async (expr, userGesture = false) => {
      const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true, userGesture });
      if (r.result?.exceptionDetails) throw new Error(expr.slice(0, 80) + ': ' + (r.result.exceptionDetails.exception?.description || r.result.exceptionDetails.text));
      return r.result?.result?.value;
    };
    const waitFor = async (expr, ms = 10000) => { const end = Date.now() + ms; while (Date.now() < end) { try { const v = await ev(expr); if (v) return v; } catch {} await sleep(50); } return null; };
    const press = async sel => {
      const at = await waitFor(`(() => { const e = [...document.querySelectorAll(${JSON.stringify(sel)})].find(e => e.getBoundingClientRect().height > 0); if (!e) return null; e.scrollIntoView({ block: 'nearest' }); const b = e.getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; })()`);
      if (!at) throw new Error('nothing visible to press: ' + sel);
      if (touch) {
        await send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [at] });
        await send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
      } else {
        for (const type of ['mouseMoved', 'mousePressed', 'mouseReleased']) await send('Input.dispatchMouseEvent', { type, ...at, button: 'left', clickCount: 1 });
      }
    };
    const go = async path => { await send('Page.navigate', { url: BASE + path }); await sleep(300); await waitFor(`document.readyState === 'complete' && !!window.agoraListen`); };
    const api = (method, path, body) => ev(`fetch(${JSON.stringify(path)}, { method: ${JSON.stringify(method)}, credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: ${body ? JSON.stringify(JSON.stringify(body)) : 'undefined'} }).then(async r => ({ status: r.status, body: await r.json().catch(() => null) }))`);
    const shot = async n => writeFileSync(join(SHOTS, n + '.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));
    for (const d of ['Page', 'Runtime', 'Network', 'Log']) await send(d + '.enable');
    if (touch) { await send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 2, mobile: true }); await send('Emulation.setTouchEmulationEnabled', { enabled: true }); }
    for (const c of seed.cookies) await send('Network.setCookie', { name: c.name, value: c.value, url: BASE });
    // What the page asked for, and what it played.
    await send('Page.addScriptToEvaluateOnNewDocument', { source: `(() => {
      window.__asked = []; window.__played = []; window.__own = [];
      const f = window.fetch; window.fetch = (u, o) => { window.__asked.push((o && o.method || 'GET') + ' ' + u); return f(u, o); };
      const p = HTMLMediaElement.prototype.play; HTMLMediaElement.prototype.play = function () { window.__played.push(this.src); return p.call(this); };
      if (window.speechSynthesis) window.speechSynthesis.speak = u => { window.__own.push(u.text); setTimeout(() => u.onend && u.onend(), 200); };
    })()` });
    const box = `document.querySelector('form.composer textarea')`;
    const C = sel => `document.querySelector('form.composer ${sel}')`;
    await f({ send, ev, waitFor, press, go, api, shot, box, C,
      prefs: async p => { const r = await api('PATCH', '/api/v1/me/prefs', p); if (r.status !== 200) throw new Error('prefs ' + JSON.stringify(r)); },
      count: () => ev(`document.querySelectorAll('[data-main-list] li.msg').length`),
      last: () => ev(`(() => { const m = [...document.querySelectorAll('[data-main-list] li.msg')].pop(); return m && { text: m.querySelector('.msg-text')?.textContent.trim(), audio: !!m.querySelector('audio'), id: m.dataset.id }; })()`),
      status: () => ev(`({ status: ${C('[data-voice-status]')}.textContent, pressed: ${C('[data-voice-btn]')}.getAttribute('aria-pressed'), error: ${C('[data-composer-error]')}.textContent, box: ${box}.value, live: ${C('[data-voice-live]')}.textContent })`),
      on: () => waitFor(`${C('[data-voice-btn]')}.getAttribute('aria-pressed') === 'true'`),
      off: ms => waitFor(`${C('[data-voice-btn]')}.getAttribute('aria-pressed') === 'false' && !${C('[data-voice-btn]')}.disabled`, ms) });
    check(errors.length === 0, 'no errors on the page', errors);
    ws.close();
  } catch (e) {
    failures++;
    console.log('  FAIL ' + (e && e.message || e));
  } finally {
    chrome.kill();
    await sleep(300);
    try { rmSync(profile, { recursive: true, force: true }); } catch {}
  }
}

const said = '안녕하세요, 오늘 날씨가 좋네요.';
const next = body => fetch(ES + '/_next', { method: 'POST', body: JSON.stringify(body) });
const spokenAloud = async () => (await fetch(ES + '/_said')).json();
const dir = mkdtempSync(join(tmpdir(), 'agora-voice-wav-'));
const talk = join(dir, 'talk.wav'), silence = join(dir, 'silence.wav');
voice(talk, 1.6);
voice(silence, 0);
const room = `/r/${ROOM.slug}`;
const mic = 'form.composer [data-voice-btn]';

await browser('talking: a pause sends the message', talk, async b => {
  await b.go(room);
  await b.prefs({ voice_end: 'send', voice_wait: '250', voice_replies: 'off', voice_language: 'auto' });
  await b.go(room);
  const n = await b.count();
  await b.press(mic);
  check(await b.on(), 'pressing the microphone starts listening', await b.status());
  const st = await b.status();
  check(/^● \d:\d\d \/ 5:00$/.test(st.status), 'the timer runs', st);
  await b.shot('listening');
  check(await b.waitFor(`document.querySelectorAll('[data-main-list] li.msg').length > ${n}`, 15000), 'nothing else is pressed, and the message is there', await b.status());
  const m = await b.last();
  check(m.text === said && !m.audio, 'it is what was said, without a recording', m);
  check((await b.status()).box === '' && await b.off(3000), 'the box is empty and the microphone is off', await b.status());
  const asked = await b.ev(`window.__asked.filter(u => /hear|assets/.test(u))`);
  check(asked.length === 1 && asked[0].startsWith('POST /api/v1/rooms/'), 'one piece was written down, and no file was made', asked);
});

await browser('talking: the words wait to be checked', talk, async b => {
  await b.go(room);
  await b.prefs({ voice_end: 'check' });
  await b.go(room);
  const n = await b.count();
  await b.press(mic);
  check(await b.waitFor(`${b.box}.value === ${JSON.stringify(said)} && ${b.C('[data-voice-status]')}.textContent === 'Heard as 한국어'`, 15000), 'the words are in the box, with the language heard', await b.status());
  await sleep(1000);
  check(await b.count() === n, 'nothing was sent', await b.last());
  await b.ev(`(${b.box}.value = '', ${b.box}.dispatchEvent(new Event('input', { bubbles: true })))`);
});

await browser('talking: text in the box is never sent by itself', talk, async b => {
  await b.go(room);
  await b.prefs({ voice_end: 'send' });
  await b.go(room);
  const n = await b.count();
  await b.ev(`(${b.box}.value = 'First this.', ${b.box}.dispatchEvent(new Event('input', { bubbles: true })))`);
  await b.press(mic);
  check(await b.waitFor(`${b.box}.value === ${JSON.stringify('First this. ' + said)} && ${b.C('[data-voice-btn]')}.getAttribute('aria-pressed') === 'false'`, 15000), 'the words follow the text', await b.status());
  await sleep(1000);
  check(await b.count() === n, 'and wait', await b.last());
  await b.ev(`(${b.box}.value = '', ${b.box}.dispatchEvent(new Event('input', { bubbles: true })))`);
});

await browser('talking: discard, and a second press', talk, async b => {
  await b.go(room);
  const n = await b.count();
  await b.press(mic);
  await b.on();
  await sleep(700);
  await b.press('form.composer [data-voice-cancel]');
  check(await b.off(), 'Discard turns the microphone off', await b.status());
  await sleep(2500);
  check(await b.count() === n && (await b.status()).box === '', 'and nothing is written or sent', await b.status());
  await b.press(mic);
  await b.on();
  await sleep(1700); // in the middle of the speech
  await b.press(mic);
  check(await b.waitFor(`document.querySelectorAll('[data-main-list] li.msg').length > ${n}`, 15000), 'a second press ends it, and the message is sent', await b.status());
});

await browser('talking: Earshot is down, then says nothing was said', talk, async b => {
  await b.go(room);
  const n = await b.count();
  // The page tries a piece again by itself while a server is only away.
  await next({ status: 415, code: 'unsupported_media' });
  await b.press(mic);
  check(await b.waitFor(`${b.C('[data-composer-error]')}.textContent.startsWith('Transcription is unavailable')`, 15000), 'a refusal is said', await b.status());
  check(await b.off() && await b.count() === n, 'the microphone is off, and nothing was sent', await b.status());
});

await browser('talking: only silence', silence, async b => {
  await b.go(room);
  const n = await b.count();
  await b.press(mic);
  await b.on();
  await sleep(2500);
  check((await b.status()).pressed === 'true', 'it keeps listening for a while', await b.status());
  await b.press(mic);
  check(await b.waitFor(`${b.C('[data-composer-error]')}.textContent.startsWith('No speech was heard')`), 'a second press says that nothing was heard', await b.status());
  check(await b.count() === n, 'nothing was sent');
});

await browser('talking: the browser refuses the microphone', silence, async b => {
  await b.go(room);
  await b.ev(`(navigator.mediaDevices.getUserMedia = () => Promise.reject(new DOMException('no', 'NotAllowedError')), 1)`);
  await b.press(mic);
  check(await b.waitFor(`${b.C('[data-composer-error]')}.textContent.startsWith("Agora can't use the microphone.")`), 'the page says how to allow it', await b.status());
  check(await b.off(), 'and the button can be pressed again', await b.status());
});

await browser('talking: without the modules it records', talk, async b => {
  await b.go(room);
  await b.ev(`(delete window.agoraListen, 1)`);
  await b.press(mic);
  await b.on();
  await sleep(1200);
  await b.press(mic);
  check(await b.waitFor(`${b.box}.value === ${JSON.stringify(said)} && !!document.querySelector('form.composer .file-chip')`, 15000), 'the recording is attached and its text is there', await b.status());
  await b.ev(`(document.querySelectorAll('form.composer .file-chip button').forEach(x => x.click()), ${b.box}.value = '', ${b.box}.dispatchEvent(new Event('input', { bubbles: true })))`);
});

await browser('Listen: a message is read aloud', silence, async b => {
  await b.go(room);
  const long = 'This is the first sentence of it. ' + 'And this is one more sentence that is there to be read. '.repeat(8) + '\n\n```\nsecret code\n```\n\n안녕하세요.';
  await b.api('POST', `/api/v1/rooms/${ROOM.slug}/messages`, { body: long });
  await b.waitFor(`[...document.querySelectorAll('[data-main-list] li.msg')].pop().textContent.includes('secret code')`);
  const id = (await b.last()).id;
  const btn = `#m-${id} [data-listen]`, B = `document.querySelector(${JSON.stringify(btn)})`;
  const before = (await spokenAloud()).length;
  await b.press(btn);
  check(await b.waitFor(`${B}.getAttribute('aria-pressed') === 'true'`), 'Listen starts reading');
  await b.shot('reading');
  check(await b.waitFor(`${B}.getAttribute('aria-pressed') === 'false'`, 15000), 'and ends by itself');
  const parts = (await spokenAloud()).slice(before);
  check(parts.length >= 3 && parts[0][1].startsWith('This is the first') && parts.at(-1)[0] === 'ko' && parts.at(-1)[1] === '안녕하세요.', 'in parts, each in its language', parts);
  check(!JSON.stringify(parts).includes('secret code'), 'code is left out', parts);
  const played = await b.ev('window.__played');
  check(played.length === parts.length && played.slice(1).every(u => u.startsWith('blob:')), 'every part was played once', played);
  await b.press(btn);
  await b.waitFor(`${B}.getAttribute('aria-pressed') === 'true'`);
  await b.press(btn);
  check(await b.waitFor(`${B}.getAttribute('aria-pressed') === 'false'`, 1000), 'a second press stops it');
  check((await spokenAloud()).length === before + parts.length, 'reading it again made nothing new');
  // No server: the browser's own voice.
  await b.api('POST', `/api/v1/rooms/${ROOM.slug}/messages`, { body: 'Read me **yourself**.' });
  await b.waitFor(`[...document.querySelectorAll('[data-main-list] li.msg')].pop().textContent.includes('yourself')`);
  await next({ speak: 500 });
  await b.press(`#m-${(await b.last()).id} [data-listen]`);
  check(await b.waitFor(`window.__own.length === 1`), 'when the server can\'t, the browser reads it', await b.ev('window.__own'));
  check((await b.ev('window.__own[0]')) === 'Read me yourself.', 'the same words', await b.ev('window.__own'));
});

// The agent's answer, as its runner posts it.
async function answer(key, text) {
  const call = async (path, as, body) => { const r = await fetch(BASE + path, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + as }, body: JSON.stringify(body) }); return { status: r.status, body: await r.json().catch(() => null) }; };
  const c = await call('/api/v1/runner/claim', key, { wait: 5 });
  const run = c.body?.run;
  if (!run) throw new Error('no run to answer: ' + JSON.stringify(c));
  const p = await call(`/api/v1/rooms/${AGENTS.slug}/messages`, run.token, { body: text });
  await call(`/api/v1/runner/runs/${run.id}/finish`, key, { status: 'done' });
  if (p.status !== 201) throw new Error('not answered: ' + JSON.stringify(p));
}

await browser('talking: the answer is read aloud, once', talk, async b => {
  const path = `/r/${AGENTS.slug}`;
  await b.go(path);
  // A runner of its own: chromium.mjs removes the seeded one.
  const key = (await b.api('POST', '/api/v1/keys', { label: 'runner-voice', preset: 'runner' })).body.secret;
  await b.prefs({ voice_end: 'check', voice_replies: 'on' });
  await b.go(path);
  await b.press(mic);
  check(await b.waitFor(`${b.box}.value === ${JSON.stringify(said)} && ${b.C('[data-voice-btn]')}.getAttribute('aria-pressed') === 'false'`, 15000), 'the words are there', await b.status());
  await b.ev(`(${b.box}.value = '@${seed.agent} ' + ${b.box}.value, 1)`);
  await b.press('form.composer [data-send]');
  check(await b.waitFor(`${b.box}.value === '' && [...document.querySelectorAll('[data-main-list] li.msg')].pop().textContent.includes('${seed.agent}')`), 'the message is sent', await b.status());
  const before = (await spokenAloud()).length;
  await answer(key, 'It is sunny today.');
  check(await b.waitFor(`window.__played.some(u => /speech\\/0$/.test(u))`), 'the answer is played with nothing pressed', await b.ev('window.__played'));
  await sleep(1500);
  const parts = (await spokenAloud()).slice(before);
  check(parts.length === 1 && parts[0][1] === 'It is sunny today.', 'the answer, and only it', parts);
  await b.api('POST', `/api/v1/rooms/${AGENTS.slug}/messages`, { body: `@${seed.agent} typed` });
  await answer(key, 'An answer to something typed.');
  await b.waitFor(`document.querySelector('[data-main-list]').textContent.includes('something typed')`);
  await sleep(800);
  check((await spokenAloud()).length === before + 1, 'an answer to a typed message is not');
});

await browser('phone: the buttons fit', talk, async b => {
  await b.go(room);
  await b.prefs({ voice_end: 'send', voice_replies: 'off' });
  await b.go(room);
  const fits = await b.ev(`(() => { const o = []; for (const a of document.querySelectorAll('.msg-actions')) { const r = a.getBoundingClientRect(); if (r.width && (r.left < 0 || r.right > innerWidth)) o.push([r.left, r.right]); } const c = document.querySelector('.composer-bar'); return { out: o, bar: c.scrollWidth - c.clientWidth, page: document.documentElement.scrollWidth, w: innerWidth, listen: [...document.querySelectorAll('[data-listen]')].filter(x => x.getBoundingClientRect().height > 0).length }; })()`);
  check(!fits.out.length && fits.bar <= 0 && fits.page <= fits.w && fits.listen > 0, 'nothing runs off the screen', fits);
  await b.shot('phone-room');
  // Nothing in a message's head is under its buttons, agents' included.
  await b.go(`/r/${AGENTS.slug}`);
  const under = await b.ev(`(() => { const o = []; for (const m of document.querySelectorAll('li.msg')) { const a = m.querySelector('.msg-actions').getBoundingClientRect(); for (const e of m.querySelectorAll('.msg-head > *')) { const r = e.getBoundingClientRect(); if (r.width && r.right > a.left + 1 && r.top < a.bottom - 4 && r.bottom > a.top + 4) o.push(e.textContent); } } return { o, agents: document.querySelectorAll('li.msg [data-listen-agent]').length }; })()`);
  check(!under.o.length && under.agents > 0, 'no name or time is under the buttons', under);
  await b.shot('phone-agent');
  await b.go(room);
  await b.press(mic);
  check(await b.on(), 'a tap starts listening', await b.status());
  await b.shot('phone-listening');
  check(await b.off(15000), 'and it ends by itself', await b.status());
  await b.send('Page.navigate', { url: BASE + '/settings/profile' });
  await b.waitFor(`!!document.querySelector('[name=voice_end]')`);
  await b.ev(`(document.querySelector('[name=voice_end]').scrollIntoView(), 1)`);
  await b.shot('phone-settings');
}, { width: 390, height: 844, touch: true });

rmSync(dir, { recursive: true, force: true });
console.log(failures ? `FAILURES: ${failures}` : 'voice: all checks passed');
process.exit(failures ? 1 : 0);
