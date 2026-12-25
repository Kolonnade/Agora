// Agora's Chromium UI tests (docs/ui-testing.md): headless Chromium over
// the DevTools protocol, as a desktop window and as an iPhone-sized touch
// screen. Real input events: mouse clicks and taps, inserted text.
//
//   desktop  open rooms from the sidebar, type, send, see the message;
//            publish an artifact (through the API: the web app has no
//            publish form, 0092) and check its frame is sandboxed (0075);
//            the viewer: the frame fills the window below its bar, the
//            sidebar hides and stays hidden, Open in a new tab (0092);
//            Share adds and removes access and copies the short link; a
//            room member opens it, an outsider can't (0076, 0092);
//            public: a signed-out browser opens it with no app around it,
//            and is refused a private one (0092);
//            it loads a script from an allowed CDN, not from elsewhere (0085);
//            a message linking to it shows its card; the sidebar opens /a (0078);
//            an avatar copied into an artifact renders in its frame, and the
//            Agents page enables artifacts for agents without them (0090);
//            OpenCode's model picker groups a runner's OpenRouter models by
//            author with names and prices, and the filter matches names (0093);
//            the Image model picker lists the fake catalogue's image models
//            by author with prices, None by default, filterable, and saves (0096);
//            the room picker: floors are headings, only rooms are options,
//            typing a floor's name lists its rooms, opening another floor's
//            room moves the sidebar there, Waiting elsewhere, "/", the
//            search box, Alt+↓/↑ and Alt+Shift+↓ (0122); a risky
//            full-access agent's warnings on its page and card (0107);
//            the Turn on notifications button, with the permission prompt
//            and the push service stood in for (0119)
//   phone    open a room from the menu, type, send; the ☰ dot; the room
//            picker from the room's title, a bottom sheet that opens
//            without focusing its field (0122); the page fits the
//            screen; a stand-in on-screen keyboard (0072); the artifact
//            viewer fills the screen below its bar, signed in and out (0092);
//            full-access warnings fit, and their fix and Dismiss work (0107)
//
// Chromium has no on-screen keyboard, so the phone suite stands in for one
// the ways iOS Safari behaves: the window keeps its full height and
// visualViewport shrinks; or innerHeight shrinks too; or Safari pans the
// visible area instead of scrolling. A fake visualViewport is installed
// before the page's scripts run. The real keyboard is covered by the iOS
// Safari suite (tests/ios-safari).
//
// Run through scripts/ui-test.sh, which starts Agora and seeds it:
//   node scripts/ui/chromium.mjs <chrome> <agora base URL> <seed.json> <screenshot dir>
// Node 22 or later (built-in WebSocket and fetch). No other dependencies.
import { execSync, spawn } from 'node:child_process';
import { appendFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [CHROME, BASE, SEED, SHOTS] = process.argv.slice(2);
if (!SHOTS) { console.error('usage: chromium.mjs <chrome> <base URL> <seed.json> <screenshot dir>'); process.exit(2); }
const seed = JSON.parse(readFileSync(SEED, 'utf8'));
const BUSY = seed.rooms[0], QUIET = seed.rooms[1];
// The stand-in Earshot (scripts/ui/earshot.py), to queue error answers (0120).
const ES = process.env.EARSHOT_STANDIN || '';
mkdirSync(SHOTS, { recursive: true });

const W = 390, H = 844, KEYBOARD = 336; // iPhone 15-sized window and keyboard
const port = 9300 + Math.floor(Math.random() * 600);
const profile = mkdtempSync(join(tmpdir(), 'agora-ui-'));
// The fake microphone (a tone) lets the voice message test record (0120).
const chrome = spawn(CHROME, ['--headless', '--use-mock-keychain', '--password-store=basic', '--disable-gpu', '--disable-features=OverlayScrollbar', `--remote-debugging-port=${port}`,
  '--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream',
  `--user-data-dir=${profile}`, '--window-size=1280,800', 'about:blank'], { stdio: 'ignore' });
const sleep = ms => new Promise(r => setTimeout(r, ms));
// short is a UUID's short id in links (0092, internal/shortid): base58,
// Bitcoin's alphabet, 22 characters.
const B58 = '123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz';
const short = uuid => { let n = BigInt('0x' + uuid.replace(/-/g, '')), s = ''; for (let i = 0; i < 22; i++) { s = B58[Number(n % 58n)] + s; n /= 58n; } return s; };
const done = code => { try { chrome.kill(); } catch {} setTimeout(() => { try { rmSync(profile, { recursive: true, force: true }); } catch {} process.exit(code); }, 300); };

let ws, seq = 0;
const listeners = []; // DevTools events (method, params)
const pending = new Map();
let failures = 0, pageErrors = 0;
const check = (ok, what, got) => {
  if (!ok) failures++;
  console.log((ok ? '  ok   ' : '  FAIL ') + what + (!ok && got !== undefined ? '  → ' + JSON.stringify(got) : ''));
};
const send = (method, params = {}) => new Promise((res, rej) => {
  const i = ++seq; pending.set(i, { res, rej }); ws.send(JSON.stringify({ id: i, method, params }));
});
const ev = async expr => {
  const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true });
  if (r.error) throw new Error(expr.slice(0, 60) + ': ' + r.error.message);
  if (r.result?.exceptionDetails) throw new Error(expr.slice(0, 60) + ': ' + (r.result.exceptionDetails.exception?.description || r.result.exceptionDetails.text));
  return r.result?.result?.value;
};
const settle = () => ev('new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 150))))');
const shot = async name => writeFileSync(join(SHOTS, name + '.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));
// waitFor polls a page expression until it is truthy. A navigation in
// between destroys the context; that just means "not yet".
const waitFor = async (expr, ms = 8000) => {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    try { const v = await ev(expr); if (v) return v; } catch {}
    await sleep(100);
  }
  return null;
};
let touch = false;
// press clicks (desktop) or taps (phone) the first visible match of sel,
// at its centre, with real input events.
const press = async sel => {
  const at = await waitFor(`(() => {
    const e = [...document.querySelectorAll(${JSON.stringify(sel)})].find(e => {
      const b = e.getBoundingClientRect(), cs = getComputedStyle(e);
      return b.width > 0 && b.height > 0 && cs.visibility !== 'hidden' && b.bottom > 0 && b.top < innerHeight;
    });
    if (!e) return null;
    const b = e.getBoundingClientRect();
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 };
  })()`, 5000);
  if (!at) throw new Error('nothing visible to press: ' + sel);
  if (touch) {
    await send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: at.x, y: at.y }] });
    await send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  } else {
    for (const type of ['mousePressed', 'mouseReleased']) await send('Input.dispatchMouseEvent', { type, x: at.x, y: at.y, button: 'left', clickCount: 1 });
  }
};
const go = async path => {
  await send('Page.navigate', { url: BASE + path });
  await waitFor(`document.readyState === 'complete'`, 10000); await sleep(300); await settle();
};
const atPath = path => waitFor(`location.pathname === ${JSON.stringify(path)} && document.readyState === 'complete' && !!document.querySelector('form.composer textarea')`, 10000);
const listHas = text => waitFor(`[...document.querySelectorAll('[data-main-list] > li')].some(li => li.textContent.includes(${JSON.stringify(text)}))`, 10000);
// sendMessage types into the room composer and presses Send.
const sendMessage = async text => {
  await press('form.composer textarea');
  await sleep(100);
  await send('Input.insertText', { text });
  await press('form.composer button[type=submit]');
  const shown = await listHas(text);
  const cleared = await waitFor(`document.querySelector('form.composer textarea').value === ''`, 5000);
  return { shown: !!shown, cleared: !!cleared };
};

// The stand-in keyboard. window.__kb(px, {shrink, pan}) opens a keyboard
// px tall (0 closes it). Safari does it in more than one way, and the page
// must cope with each:
//   shrink: window.innerHeight shrinks to the visible height as well;
//   pan:    instead of scrolling the page, Safari moves the visible area
//           down over the layout (visualViewport.offsetTop = px), which
//           leaves the top of the page above the screen.
// window.__kb(0, {scale}) pinch-zooms instead.
const fakeViewport = `(() => {
  // The real window height, read when asked: at document start the
  // device size may not be applied yet.
  const d0 = Object.getOwnPropertyDescriptor(window, 'innerHeight');
  const full = () => d0 && d0.get ? d0.get.call(window) : document.documentElement.clientHeight;
  const t = new EventTarget(); let kb = 0, s = 1, top = 0, shrink = false;
  const vh = () => (full() - kb) / s;
  const g = v => ({ get: v, configurable: true });
  Object.defineProperties(t, { height: g(vh), width: g(() => innerWidth / s), scale: g(() => s),
    offsetTop: g(() => top), offsetLeft: g(() => 0), pageTop: g(() => scrollY + top), pageLeft: g(() => scrollX) });
  Object.defineProperty(window, 'visualViewport', { configurable: true, get: () => t });
  Object.defineProperty(window, 'innerHeight', { configurable: true, get: () => shrink ? Math.round(vh()) : full() });
  window.__kb = (px, o) => {
    o = o || {}; s = o.scale || 1; kb = px || 0;
    shrink = !!(o.shrink && px); top = o.pan && px ? px : 0;
    t.dispatchEvent(new Event('resize')); if (o.pan) t.dispatchEvent(new Event('scroll'));
  };
  window.__vvScroll = () => t.dispatchEvent(new Event('scroll'));
})();`;

// Geometry of the page as the test reads it.
const geometry = `(() => {
  const se = document.scrollingElement || document.documentElement;
  const rect = el => { if (!el) return null; const r = el.getBoundingClientRect(); return { top: Math.round(r.top), bottom: Math.round(r.bottom), height: Math.round(r.height) }; };
  const list = document.querySelector('[data-main-list]');
  const items = list ? [...list.querySelectorAll(':scope > li')] : [];
  const last = items[items.length - 1];
  return {
    innerHeight, innerWidth, scrollTop: se.scrollTop, scrollHeight: se.scrollHeight, scrollWidth: se.scrollWidth,
    body: rect(document.body), shell: rect(document.querySelector('.shell')),
    header: rect(document.querySelector('.room-head, header')),
    composer: rect(document.querySelector('[data-main-list] ~ form.composer, form.composer')),
    input: rect(document.querySelector('form.composer textarea')),
    last: rect(last), lastText: last ? last.textContent.replace(/\\s+/g, ' ').trim().slice(0, 40) : null,
    listScroll: list ? { top: Math.round(list.scrollTop), height: list.scrollHeight, client: list.clientHeight } : null,
    focused: document.activeElement && document.activeElement.tagName,
  };
})()`;

async function connect() {
  for (let i = 0; i < 75; i++) {
    try {
      const l = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
      const p = l.find(t => t.type === 'page'); if (p) return p.webSocketDebuggerUrl;
    } catch {}
    await sleep(200);
  }
  throw new Error('headless Chromium did not start: ' + CHROME);
}

try {
  ws = new WebSocket(await connect());
  await new Promise((r, j) => { ws.onopen = r; ws.onerror = j; });
  ws.onmessage = m => {
    const j = JSON.parse(m.data);
    const p = j.id && pending.get(j.id);
    if (p) { pending.delete(j.id); p.res(j); return; }
    if (j.method) for (const f of [...listeners]) f(j);
  };
  await send('Page.enable'); await send('Runtime.enable'); await send('Network.enable');
  // The page's uncaught errors and console errors, kept beside the
  // screenshots so a failure can be read without rerunning.
  listeners.push(j => {
    let line = null;
    if (j.method === 'Runtime.exceptionThrown') {
      const x = j.params.exceptionDetails;
      line = 'exception: ' + ((x.exception && x.exception.description) || x.text) + (x.url ? ` (${x.url}:${x.lineNumber + 1})` : '');
    } else if (j.method === 'Runtime.consoleAPICalled' && (j.params.type === 'error' || j.params.type === 'warning')) {
      line = 'console.' + j.params.type + ': ' + j.params.args.map(a => a.value !== undefined ? String(a.value) : (a.description || a.type)).join(' ');
    }
    if (!line) return;
    if (j.method === 'Runtime.exceptionThrown') pageErrors++;
    appendFileSync(join(SHOTS, 'console.log'), new Date().toISOString() + ' ' + line + '\n');
  });
  await send('Page.addScriptToEvaluateOnNewDocument', { source: fakeViewport });
  for (const c of seed.cookies) await send('Network.setCookie', { name: c.name, value: c.value, url: BASE });
  const stamp = Date.now().toString(36);

  // ---- desktop -----------------------------------------------------------
  console.log('desktop: open rooms from the sidebar, type and send');
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await go('/');
  check(await waitFor(`!!document.querySelector('a.room-link')`), 'signed in: the sidebar lists rooms', await ev('location.pathname'));
  await press(`a.room-link[href="/r/${QUIET.slug}"]`);
  check(await atPath(`/r/${QUIET.slug}`), `the sidebar opens #${QUIET.slug}`, await ev('location.pathname'));
  let r = await sendMessage(`desktop hello ${stamp}`);
  check(r.shown, 'a typed message appears after Send', r);
  check(r.cleared, 'the composer is empty after sending', r);
  // Voice messages (0120): the microphone records, the clip is attached,
  // and Earshot's text lands in the box to check before sending. The
  // language chip remembers the room's choice and sets the person's
  // preference; errors and the 375px phone width are covered too.
  console.log('desktop: voice messages');
  // Recorded and attached, as "press the microphone again" does it; talking
  // hands-free (0271) is in voice.mjs.
  await ev(`fetch('/api/v1/me/prefs', { method: 'PATCH', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ voice_end: 'tap' }) }).then(r => r.status)`);
  await go(`/r/${QUIET.slug}`);
  const VC = sel => `document.querySelector('form.composer ${sel}')`;
  const chipText = () => ev(`${VC('[data-voice-lang-label]')}.textContent`);
  const pickLang = code => ev(`(() => { const s = ${VC('select[data-voice-lang]')}; s.value = ${JSON.stringify(code)}; s.dispatchEvent(new Event('change')); return s.value; })()`);
  const said = '안녕하세요, 오늘 날씨가 좋네요.';
  const taVal = () => ev(`${VC('textarea')}.value`);
  const errText = () => ev(`${VC('[data-composer-error]')}.textContent`);
  const startRec = async () => {
    await ev(`${VC('[data-voice-btn]')}.click()`);
    return waitFor(`${VC('[data-voice-btn]')}.getAttribute('aria-pressed') === 'true'`, 5000);
  };
  const record = async (ms = 1200) => { const ok = await startRec(); await sleep(ms); await ev(`${VC('[data-voice-btn]')}.click()`); return ok; };
  const esNext = async (status, code) => { if (ES) await fetch(ES + '/_next', { method: 'POST', body: JSON.stringify({ status, code }) }); };
  const clearComposer = () => ev(`(() => { document.querySelectorAll('form.composer .file-chip button').forEach(b => b.click()); const t = ${VC('textarea')}; t.value = ''; t.dispatchEvent(new Event('input', { bubbles: true })); return true; })()`);
  check(await ev(`!${VC('[data-voice]')}.hidden`), 'the composer has a microphone button', null);
  check(await chipText() === 'Auto', 'the language chip reads Auto', await chipText());
  check(await ev(`getComputedStyle(${VC('select[data-voice-lang]')}).fontSize === '16px'`), 'the language select is 16px, so iOS does not zoom', await ev(`getComputedStyle(${VC('select[data-voice-lang]')}).fontSize`));
  await pickLang('ko');
  check(await chipText() === '한국어' && await ev(`${VC('[data-voice-lang-label]')}.lang === 'ko'`), 'choosing ko makes the chip read 한국어', await chipText());
  const prefLang = () => ev(`fetch('/api/v1/me/prefs', { credentials: 'same-origin' }).then(r => r.json()).then(j => j.prefs.voice_language)`);
  check(await waitFor(`fetch('/api/v1/me/prefs', { credentials: 'same-origin' }).then(r => r.json()).then(j => j.prefs.voice_language === 'ko')`, 5000), 'the first choice becomes the voice_language preference', await prefLang());
  check(await ev(`!!document.querySelector('form.composer select[data-voice-lang] optgroup[label="Yours"] option[value="ko"]')`), 'the select lists 한국어 under Yours', null);
  await go(`/r/${QUIET.slug}`);
  check(await chipText() === '한국어', 'after a reload the chip still reads 한국어', await chipText());
  await go(`/r/${BUSY.slug}`);
  check(await chipText() === '한국어', 'another room starts on the preference, 한국어', await chipText());
  await go(`/r/${QUIET.slug}`);
  // A spy on the transcribe requests, for the language each one asked for.
  await ev(`(() => { window.__tx = []; const f = window.fetch; window.fetch = (u, o) => { if (String(u).includes('/transcribe')) window.__tx.push(JSON.parse(o.body).language); return f(u, o); }; return true; })()`);
  check(await startRec(), 'pressing the microphone starts recording', await errText());
  await sleep(1100);
  const recSt = await ev(`({ status: ${VC('[data-voice-status]')}.textContent, chip: ${VC('[data-voice-chip]')}.hidden, send: ${VC('[data-send]')}.disabled, cancel: ${VC('[data-voice-cancel]')}.hidden, live: ${VC('[data-voice-live]')}.textContent })`);
  check(/^● \d:\d\d \/ 5:00$/.test(recSt.status), 'while recording the status shows the timer and the limit', recSt);
  check(recSt.chip && recSt.send && !recSt.cancel, 'while recording the chip is hidden, Send is disabled and Discard shows', recSt);
  check(recSt.live.startsWith('Recording.'), 'the live region says recording started, once', recSt);
  await ev(`${VC('[data-voice-cancel]')}.click()`);
  check(await waitFor(`${VC('[data-voice-btn]')}.getAttribute('aria-pressed') === 'false' && !${VC('[data-send]')}.disabled`, 5000), 'Discard stops recording', null);
  await sleep(800);
  check(await ev(`!document.querySelector('form.composer .file-chip')`) && await taVal() === '', 'a discarded recording attaches nothing and leaves the box alone', await taVal());
  check((await ev(`window.__tx.length`)) === 0, 'nothing is transcribed after Discard', await ev('window.__tx'));
  await ev(`document.activeElement && document.activeElement.blur()`);
  await record();
  check(await waitFor(`${VC('textarea')}.value === ${JSON.stringify(said)}`, 15000), 'the transcript lands in the message box', [await taVal(), await errText()]);
  check(await ev(`/^voice-\\d{8}-\\d{6}\\.(webm|m4a|ogg)$/.test(${VC('.file-chip-name')}?.textContent || '')`), 'the recording is attached', await ev(`${VC('.file-chip-name')}?.textContent`));
  check(await ev(`${VC('[data-voice-status]')}.textContent === 'Check the text'`), 'the status says Check the text', await ev(`${VC('[data-voice-status]')}.textContent`));
  check(await ev(`document.activeElement === ${VC('textarea')}`), 'focus moves to the message box on a desktop', await ev('document.activeElement && document.activeElement.outerHTML.slice(0, 80)'));
  check(await waitFor(`${VC('[data-voice-live]')}.textContent.includes('Transcript added')`, 2000), 'the live region says the transcript was added', await ev(`${VC('[data-voice-live]')}.textContent`));
  await shot('desktop-voice-review');
  check((await ev(`window.__tx[window.__tx.length - 1]`)) === 'ko', 'the transcription asked for ko', await ev('window.__tx'));
  // Wrong language: changing the chip while checking transcribes it again.
  await pickLang('en');
  check(await waitFor(`window.__tx[window.__tx.length - 1] === 'en' && ${VC('textarea')}.value === ${JSON.stringify(said)} && ${VC('[data-voice-status]')}.textContent === 'Check the text'`, 10000), 'changing the chip to English transcribes the clip again with en and replaces the text', [await ev('window.__tx'), await taVal()]);
  await pickLang('ko');
  check(await waitFor(`window.__tx[window.__tx.length - 1] === 'ko' && window.__tx.length === 3 && ${VC('textarea')}.value === ${JSON.stringify(said)}`, 10000), 'and back to 한국어', [await ev('window.__tx'), await taVal()]);
  check(await prefLang() === 'ko', 'a later choice in a room leaves the preference alone', await prefLang());
  await ev(`${VC('[data-send]')}.click()`);
  check(await waitFor(`[...document.querySelectorAll('[data-main-list] .msg')].some(m => m.textContent.includes(${JSON.stringify(said)}) && !!m.querySelector('audio.attach-audio'))`, 10000), 'the voice message shows its text and a player', null);
  const tag = await waitFor(`(() => { const m = [...document.querySelectorAll('[data-main-list] .msg')].reverse().find(m => m.querySelector('audio.attach-audio')); const t = m && m.querySelector('.voice-tag'); return t && { text: t.textContent, lang: t.lang, title: t.title }; })()`, 5000);
  check(tag && tag.text.endsWith('한국어') && tag.lang === 'ko' && tag.title === 'Spoken language: Korean', 'the sent message has a 한국어 language tag', tag);
  check(await ev(`${VC('[data-voice-status]')}.textContent === ''`), 'the status clears after sending', await ev(`${VC('[data-voice-status]')}.textContent`));
  const ranged = await ev(`fetch(document.querySelector('[data-main-list] audio.attach-audio').getAttribute('src'), { headers: { Range: 'bytes=0-9' } }).then(r => r.status)`);
  check(ranged === 206, 'the recording answers byte ranges, so Safari can play it', ranged);
  // Auto: the status names the language Earshot heard.
  await pickLang('auto');
  check(await chipText() === 'Auto', 'Auto can be chosen again', await chipText());
  await record();
  check(await waitFor(`${VC('[data-voice-status]')}.textContent === 'Heard as 한국어'`, 15000), 'with Auto the status says Heard as 한국어', [await ev(`${VC('[data-voice-status]')}.textContent`), await errText()]);
  check((await ev(`window.__tx[window.__tx.length - 1]`)) === '', 'Auto sends no language', await ev('window.__tx'));
  await clearComposer();
  if (ES) {
    // No speech: the clip is taken off the message.
    await esNext(422, 'no_speech');
    await record();
    check(await waitFor(`${VC('[data-composer-error]')}.textContent.startsWith('No speech was heard')`, 15000), 'no speech: the error says so', await errText());
    check(await waitFor(`!document.querySelector('form.composer .file-chip')`, 5000), 'no speech: the clip is removed', null);
    check(await taVal() === '', 'no speech: nothing is added to the box', await taVal());
    // Unavailable: the clip stays, and Try again transcribes it.
    await esNext(503, 'busy');
    await record();
    check(await waitFor(`!${VC('[data-voice-retry]')}.hidden`, 15000), 'unavailable: Try again is shown', await errText());
    check(await ev(`!!document.querySelector('form.composer .file-chip')`) && (await errText()).startsWith('Transcription is unavailable right now.'), 'unavailable: the clip stays attached and the error says so', await errText());
    await ev(`${VC('[data-voice-retry]')}.click()`);
    check(await waitFor(`${VC('textarea')}.value === ${JSON.stringify(said)} && ${VC('[data-voice-retry]')}.hidden`, 15000), 'Try again inserts the transcript', [await taVal(), await errText()]);
    await clearComposer();
  } else {
    console.log('  skip  voice errors (no EARSHOT_STANDIN)');
  }
  // A 375px phone: the bar fits, idle and recording.
  await send('Emulation.setDeviceMetricsOverride', { width: 375, height: 812, deviceScaleFactor: 1, mobile: false });
  await settle();
  const fits = () => ev(`(() => { const b = ${VC('.composer-bar')}; return { ok: b.scrollWidth <= b.clientWidth, scroll: b.scrollWidth, client: b.clientWidth }; })()`);
  let fit = await fits();
  check(fit.ok, 'at 375px the composer bar fits when idle', fit);
  await startRec(); await sleep(1100);
  fit = await fits();
  check(fit.ok, 'at 375px the composer bar fits while recording', fit);
  await shot('phone375-voice-recording');
  await ev(`${VC('[data-voice-cancel]')}.click()`);
  await waitFor(`${VC('[data-voice-btn]')}.getAttribute('aria-pressed') === 'false'`, 5000);
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await settle();
  // #room completion (0111): # lists the person's rooms; C#, "# " and code don't.
  const typeIn = async t => { await press('form.composer textarea'); await sleep(100); await send('Input.insertText', { text: t }); await sleep(250); };
  const clearTa = () => ev(`(() => { const t = document.querySelector('form.composer textarea'); t.value = ''; t.dispatchEvent(new Event('input', { bubbles: true })); return true; })()`);
  const listOpen = `(() => { const l = document.querySelector('form.composer .mention-list'); return !!l && !l.hidden && l.children.length > 0; })()`;
  for (const neg of ['C#' + QUIET.slug.slice(0, 2), '# ' + QUIET.slug.slice(0, 2), '`#' + QUIET.slug.slice(0, 2)]) {
    await clearTa(); await typeIn(neg);
    check(!(await ev(listOpen)), `no room list for ${JSON.stringify(neg)}`, await ev(`document.querySelector('form.composer .mention-list').innerHTML`));
  }
  await clearTa(); await typeIn('see #' + QUIET.slug.slice(0, 3));
  check(await ev(listOpen), '# opens the room list', null);
  check(await ev(`document.querySelector('form.composer textarea').getAttribute('aria-expanded') === 'true' && document.querySelector('form.composer .mention-list').getAttribute('role') === 'listbox'`), 'the room list is a listbox and aria-expanded is true', null);
  check(await ev(`[...document.querySelectorAll('form.composer .mention-item-handle')].some(e => e.textContent === ${JSON.stringify('#' + QUIET.slug)})`), `the list offers #${QUIET.slug}`, null);
  await ev(`(() => { const li = [...document.querySelectorAll('form.composer .mention-item')].find(e => e.querySelector('.mention-item-handle').textContent === ${JSON.stringify('#' + QUIET.slug)}); li.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })); return true; })()`);
  check(await ev(`document.querySelector('form.composer textarea').value === ${JSON.stringify('see #' + QUIET.slug + ' ')}`), 'choosing a room inserts #slug and a space', await ev(`document.querySelector('form.composer textarea').value`));
  check(!(await ev(listOpen)), 'the list closes after choosing', null);
  await send('Input.insertText', { text: `ref ${stamp}` });
  await press('form.composer button[type=submit]');
  check(await waitFor(`!!document.querySelector('[data-main-list] a.room-ref[href="/r/${QUIET.slug}"]')`, 10000), 'the posted #slug renders as a link to the room', null);
  // Copy link (0074): copy a message's link, open it, land on the message.
  await send('Browser.grantPermissions', { origin: BASE, permissions: ['clipboardReadWrite', 'clipboardSanitizedWrite'] });
  const msgId = await ev(`(() => { const li = [...document.querySelectorAll('[data-main-list] > li.msg')].find(li => li.textContent.includes(${JSON.stringify(`desktop hello ${stamp}`)})); return li && li.dataset.id; })()`);
  check(!!msgId, 'the sent message is in the list', msgId);
  await press(`#m-${msgId} [data-copy-link]`);
  check(await waitFor(`document.querySelector('#m-${msgId} [data-copy-link]').classList.contains('is-copied')`, 3000), 'Copy link says it copied', null);
  const copied = await ev('navigator.clipboard.readText()');
  check(copied === `${BASE}/m/${short(msgId)}` && /\/m\/[1-9A-HJ-NP-Za-km-z]{22}$/.test(copied), 'the clipboard holds the message\'s short link (0092)', copied);
  await go('/');
  await send('Page.navigate', { url: copied });
  check(await waitFor(`location.pathname === '/r/${QUIET.slug}' && !!document.querySelector('#m-${msgId}.is-hit')`, 10000), 'the link opens the room at the message, highlighted', await ev('location.pathname + location.search'));
  // A thread's link, from its header.
  await go(`/r/${QUIET.slug}/t/${msgId}`);
  await press('#thread [data-copy-link][aria-label="Copy link to this thread"]');
  const threadLink = await waitFor('navigator.clipboard.readText().then(t => t.includes("/t/") && t)', 3000);
  check(threadLink === `${BASE}/t/${short(msgId)}`, 'Copy link to thread copies the thread\'s short link', threadLink);
  await go('/');
  await send('Page.navigate', { url: threadLink });
  check(await waitFor(`location.pathname === '/r/${QUIET.slug}/t/${msgId}' && !!document.querySelector('#thread')`, 10000), 'the thread link opens the thread', await ev('location.pathname'));

  await go(`/r/${QUIET.slug}`);
  await press(`a.room-link[href="/r/${BUSY.slug}"]`);
  check(await atPath(`/r/${BUSY.slug}`), `the sidebar opens #${BUSY.slug}`, await ev('location.pathname'));
  check(await listHas('Message 40.'), 'the busy room shows its newest message', null);
  await shot('desktop-room');

  // Hovering the member count shows the members over the room (0083).
  const hoverAt = await ev(`(() => { const b = document.querySelector('[data-members-peek] .side-count').getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; })()`);
  const peekShown = `(() => { const l = document.querySelector('.members-peek-list'); const cs = getComputedStyle(l); const b = l.getBoundingClientRect();
    const top = document.elementFromPoint(b.left + 20, b.top + 20);
    return cs.visibility === 'visible' && cs.opacity === '1' && b.height > 40 && !!top && l.contains(top); })()`;
  check(!(await ev(peekShown)), 'the member list is hidden at first', null);
  await send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: hoverAt.x, y: hoverAt.y });
  check(await waitFor(peekShown, 3000), 'hovering the member count shows the members over the room', null);
  check(await ev(`document.querySelector('.members-peek-list').textContent.includes('(you)')`), 'the list names you', null);
  await shot('desktop-members-peek');
  await send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 600, y: 500 });
  check(await waitFor(`getComputedStyle(document.querySelector('.members-peek-list')).visibility === 'hidden'`, 3000), 'moving away hides it', null);

  // A short description on Profile (0103): set, saved, shown in the
  // room's member list, and cleared again.
  console.log('desktop: a short description on Profile');
  const desc = `Runs the homelab ${stamp}`;
  await go('/settings/profile');
  check(await waitFor(`!!document.querySelector('input[name=description]')`), 'Profile has a description field', await ev('location.pathname'));
  await ev(`(() => { const i = document.querySelector('input[name=description]'); i.value = ${JSON.stringify(desc)}; return true; })()`);
  await press('form[action="/settings/profile/details"] button[type=submit]');
  check(await waitFor(`location.search.includes('done=details') && document.querySelector('input[name=description]').value === ${JSON.stringify(desc)}`, 5000), 'the description is saved', await ev(`document.querySelector('input[name=description]')?.value`));
  await shot('desktop-profile-description');
  await go(`/r/${QUIET.slug}`);
  check(await ev(`[...document.querySelectorAll('.members-peek-desc')].some(e => e.textContent === ${JSON.stringify(desc)})`), 'the member list shows the description', null);
  await go('/settings/profile');
  await ev(`document.querySelector('input[name=description]').value = ''`);
  await press('form[action="/settings/profile/details"] button[type=submit]');
  check(await waitFor(`location.search.includes('done=details') && document.querySelector('input[name=description]').value === ''`, 5000), 'the description can be cleared', null);

  // ---- the pinned Account section (0100) ---------------------------------
  console.log('desktop: the Account section is unchanged when the sidebar fits, pinned and collapsed when it overflows');
  const account = `(() => {
    const sec = document.querySelector('[data-side-account]'), sc = document.querySelector('.sidebar-scroll');
    const t = sec.querySelector('[data-account-toggle]'), cs = getComputedStyle(sec);
    const vis = [...sec.querySelectorAll('li')].filter(li => li.getBoundingClientRect().height > 0).map(li => li.textContent.trim());
    const sb = sec.getBoundingClientRect(), scb = sc.getBoundingClientRect();
    return { compact: sec.classList.contains('is-compact'), overflows: sc.scrollHeight > sc.clientHeight + 1,
      toggle: t && !t.hidden ? t.textContent.trim() : null, expanded: t && t.getAttribute('aria-expanded'),
      border: cs.borderTopWidth, shadow: cs.boxShadow, position: cs.position, vis, all: sec.querySelectorAll('li').length,
      inView: sb.top >= scb.top - 1 && sb.bottom <= scb.bottom + 1, gapBelow: Math.round(scb.bottom - sb.bottom),
      cookie: document.cookie };
  })()`;
  await send('Network.deleteCookies', { name: 'agora_account', url: BASE });
  await go(`/r/${QUIET.slug}`);
  let acc = await ev(account);
  check(!acc.overflows && !acc.compact && acc.toggle === null && acc.vis.length === acc.all && acc.vis.includes('Help')
    && acc.border === '0px' && acc.shadow === 'none' && acc.position === 'static',
    'short sidebar: every Account link shows, with no "N more", border or shadow (as before)', acc);
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 460, deviceScaleFactor: 1, mobile: false });
  acc = await waitFor(`(() => { const a = ${account}; return a.compact ? a : null; })()`, 3000) || await ev(account);
  check(acc.compact && /^\d+ more$/.test(acc.toggle || '') && acc.expanded === 'false' && acc.position === 'sticky' && acc.shadow !== 'none'
    && acc.border !== '0px' && acc.vis.join('|') === 'Teams|Agents|Artifacts' && acc.inView,
    'overflowing sidebar: Account pins at the bottom, collapsed to Teams, Agents, Artifacts and "N more"', acc);
  check(acc.gapBelow <= 1, 'overflowing sidebar: the pinned section sits flush with the scroller\'s bottom', acc.gapBelow);
  await shot('desktop-account-pinned');
  await ev(`document.querySelector('.sidebar-scroll').scrollTop = 0`);
  await press('[data-account-toggle]');
  acc = await waitFor(`(() => { const a = ${account}; return a.toggle === 'Less' ? a : null; })()`, 3000) || await ev(account);
  check(acc.toggle === 'Less' && acc.expanded === 'true' && acc.vis.length === acc.all && /agora_account=open/.test(acc.cookie),
    'overflowing sidebar: "N more" opens every link, says Less and remembers it', acc);
  await go(`/settings/keys`);
  acc = await ev(account);
  check(acc.compact && acc.toggle === 'Less' && acc.vis.length === acc.all, 'the open state survives a page load', acc);
  await press('[data-account-toggle]');
  acc = await waitFor(`(() => { const a = ${account}; return /more$/.test(a.toggle || '') ? a : null; })()`, 3000) || await ev(account);
  check(acc.vis.join('|') === 'Teams|Agents|Artifacts|API keys' && /agora_account=collapsed/.test(acc.cookie),
    'collapsed again, the current page\'s link (API keys) stays as a fourth row', acc);
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  acc = await waitFor(`(() => { const a = ${account}; return a.compact ? null : a; })()`, 3000) || await ev(account);
  check(!acc.compact && acc.toggle === null && acc.vis.length === acc.all, 'a taller window fits again: the section is back to plain', acc);

  // ---- Web Push (0119) -------------------------------------------------------
  // Kampanile's subscribe module reaches agora.js under the page's CSP, asks
  // for permission inside the click, and registers its worker. The prompt's
  // answer and the push service are stood in for, so nothing leaves this
  // machine; the device is removed again before anything could be sent to it.
  console.log('desktop: the Turn on notifications button');
  const pushSay = () => ev(`document.querySelector('[data-push-status]').textContent`);
  // The headless shell always says notifications are denied.
  const asked = (await send('Page.addScriptToEvaluateOnNewDocument', { source: `Object.defineProperty(Notification, 'permission', { get: () => 'default' });` })).result.identifier;
  const pushPage = async answer => {
    await go('/settings/profile');
    await waitFor(`!document.querySelector('[data-push-buttons]').hidden`);
    await ev(`(() => {
      window.__ask = null; let inClick = false;
      addEventListener('click', () => { inClick = true; setTimeout(() => { inClick = false; }, 0); }, true);
      Notification.requestPermission = () => { window.__ask = inClick; return Promise.resolve(${JSON.stringify(answer)}); };
      PushManager.prototype.subscribe = async function () {
        const b64 = b => btoa(String.fromCharCode(...new Uint8Array(b))).split('+').join('-').split('/').join('_').split('=').join('');
        const k = await crypto.subtle.generateKey({ name: 'ECDH', namedCurve: 'P-256' }, true, ['deriveBits']);
        const p256dh = b64(await crypto.subtle.exportKey('raw', k.publicKey));
        return { toJSON: () => ({ endpoint: 'https://fcm.googleapis.com/fcm/send/ui-test', expirationTime: null, keys: { p256dh, auth: b64(new Uint8Array(16)) } }) };
      };
      return true;
    })()`);
  };
  await pushPage('default');
  check(await ev(`!!window.agoraPush && !document.querySelector('[data-push-subscribe]').hidden && document.querySelector('[data-push-unsubscribe]').hidden`), 'the subscribe module is loaded and Turn on is offered', await pushSay());
  await ev(`document.querySelector('[data-push-subscribe]').scrollIntoView({ block: 'center' })`);
  await press('[data-push-subscribe]');
  check(await waitFor(`document.querySelector('[data-push-status]').textContent === 'Notifications stay off.'`), 'dismissing the prompt says so', await pushSay());
  check(await ev('window.__ask') === true, 'permission is asked inside the click', await ev('window.__ask'));
  await pushPage('denied');
  await ev(`document.querySelector('[data-push-subscribe]').scrollIntoView({ block: 'center' })`);
  await press('[data-push-subscribe]');
  check(await waitFor(`/blocked for Agora/.test(document.querySelector('[data-push-status]').textContent)`), 'a refused prompt says so', await pushSay());
  await pushPage('granted');
  await ev(`document.querySelector('[data-push-subscribe]').scrollIntoView({ block: 'center' })`);
  await press('[data-push-subscribe]');
  check(await waitFor(`location.search === '?done=push-on' && !!document.querySelector('[data-push-endpoint="https://fcm.googleapis.com/fcm/send/ui-test"]')`), 'turning on registers this device', await pushSay());
  check(await ev(`navigator.serviceWorker.getRegistration('/').then(r => !!r && r.scope === location.origin + '/' && new URL((r.active || r.waiting || r.installing).scriptURL).pathname === '/sw.js')`), 'the service worker is /sw.js at scope /', null);
  await ev(`document.querySelector('[data-push-endpoint] form button').scrollIntoView({ block: 'center' })`);
  await press('[data-push-endpoint] form button');
  check(await waitFor(`location.search === '?done=push-removed' && !document.querySelector('[data-push-endpoint]')`), 'Remove takes the device off again', await ev('location.search'));
  await ev(`navigator.serviceWorker.getRegistration('/').then(r => r && r.unregister())`);
  await send('Page.removeScriptToEvaluateOnNewDocument', { identifier: asked });

  // ---- a stale tab after a deploy (0080) ---------------------------------
  console.log('desktop: an open tab moves to a new build');
  const build = await ev(`document.querySelector('meta[name="agora-build"]').content`);
  check(!!build && build !== 'dev', 'the page names its build', build);
  // A deploy while the tab is open and idle: the server restarts on the
  // next build, the stream reconnects, and the tab moves onto it by itself.
  if (process.env.AGORA_REDEPLOY) {
    await go(`/r/${QUIET.slug}`);
    await ev('(() => { window.__beforeDeploy = 1; return true; })()');
    execSync(process.env.AGORA_REDEPLOY, { stdio: 'inherit' });
    const next = (await (await fetch(`${BASE}/healthz`)).text()).replace(/^ok /, '').trim();
    check(next === build + '-next', 'the server now runs the next build', next);
    check(await waitFor(`window.__beforeDeploy === undefined && document.querySelector('meta[name="agora-build"]').content === ${JSON.stringify(next)}`, 30000),
      'an idle open tab reloads onto the new build by itself', await ev(`document.querySelector('meta[name="agora-build"]').content`));
  } else {
    console.log('  skip  redeploy (no AGORA_REDEPLOY)');
  }
  // Busy: text in the composer. Another tab has seen a newer build; this
  // one offers a reload and keeps the text.
  await waitFor(`document.readyState === 'complete'`);
  await press('form.composer textarea');
  await send('Input.insertText', { text: 'half-typed thought' });
  await ev(`(() => { window.__notReloaded = 1;
    localStorage.setItem('agora.build.seen', JSON.stringify({ build: 'next-build', at: Date.now() }));
    window.dispatchEvent(new StorageEvent('storage', { key: 'agora.build.seen', newValue: localStorage.getItem('agora.build.seen') }));
    return true; })()`);
  check(await waitFor(`!!document.querySelector('#update-bar') && !document.querySelector('#update-bar').hidden`, 3000), 'a busy tab shows "Agora was updated" instead of reloading', null);
  check(await ev(`window.__notReloaded === 1 && document.querySelector('form.composer textarea').value === 'half-typed thought'`), 'the typed text is still there', null);
  await shot('desktop-update-bar');
  await ev(`(() => { const t = document.querySelector('form.composer textarea'); t.value = ''; t.dispatchEvent(new Event('input', { bubbles: true })); t.blur(); return true; })()`);
  await press('#update-bar button');
  check(await waitFor(`window.__notReloaded === undefined && document.readyState === 'complete'`, 10000), 'Reload reloads the tab', null);
  check(await ev(`!document.querySelector('#update-bar')`), 'the fresh tab shows no bar', null);

  // ---- artifacts (0075) ----------------------------------------------------
  console.log('desktop: publish an artifact; it runs, sandboxed');
  // The page's script reports what it can reach, when its parent asks.
  const probe = `
    const report = { origin: self.origin };
    const out = document.getElementById('out');
    if (out) out.textContent = 'script ran';
    report.text = out && out.textContent;
    try { report.cookie = document.cookie; } catch (e) { report.cookie = 'threw ' + e.name; }
    report.color = getComputedStyle(document.body).color;
    const done = Promise.all([
      fetch('/api/v1/me', { credentials: 'include' }).then(r => { report.api = 'status ' + r.status; }, () => { report.api = 'blocked'; }),
      fetch('data.json').then(r => r.json()).then(d => { report.data = d.n; }, () => { report.data = 'failed'; }),
    ]);
    addEventListener('message', ev => { if (ev.data === 'report?') done.then(() => ev.source.postMessage({ artifactReport: report }, '*')); });`;
  // askFrame asks the framed artifact for its report, from the /a/{id} page.
  const askFrame = () => ev(`new Promise(res => {
    const f = document.querySelector('[data-artifact-frame]');
    if (!f) return res(null);
    addEventListener('message', e => { if (e.data && e.data.artifactReport) res(e.data.artifactReport); });
    const ask = () => { try { f.contentWindow.postMessage('report?', '*'); } catch (e) {} };
    ask(); setInterval(ask, 200); setTimeout(() => res(null), 8000);
  })`);
  // The web app publishes nothing (0092): agents and the API do. No
  // /a/new, no New button, no publish form.
  check(await ev(`fetch('/a/new').then(r => r.status)`) === 404, '/a/new is gone (404)', null);
  await go('/a');
  check(await waitFor(`!!document.querySelector('[data-artifact-filters]')`) && !(await ev(`!!document.querySelector('a[href="/a/new"]')`)), 'the Artifacts page has no New artifact button', null);
  // Version 1 through the API: one page with its script inline. Its url is
  // the short link.
  const v1 = await ev(`fetch('/api/v1/artifacts', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
    title: ${JSON.stringify(`UI artifact ${stamp}`)}, files: [{ path: 'index.html', content: ${JSON.stringify(`<!doctype html><p id="out">waiting</p><script>${probe}</script>`)} }] }) })
    .then(r => r.json().then(j => ({ status: r.status, id: j.artifact && j.artifact.id, url: j.url })))`);
  check(v1 && v1.status === 201 && v1.url === `${BASE}/a/${short(v1.id)}`, 'an artifact publishes through the API; its url is /a/<22-character short id>', v1);
  const artId = v1 && v1.id, artPath = `/a/${short(artId)}`;
  await go(`/a/${artId}`);
  check(await waitFor(`location.pathname === ${JSON.stringify(artPath)} && !!document.querySelector('[data-artifact-frame]')`, 10000), 'the UUID link moves to the short link and shows the artifact', await ev('location.pathname'));
  check(!(await ev(`!!document.querySelector('textarea[name=html], form[enctype="multipart/form-data"]')`)) && !(await ev(`document.body.textContent.includes('Publish')`)), 'the artifact page has no publish form', null);
  let rep = await askFrame();
  check(rep && rep.text === 'script ran', 'the artifact\'s script ran in its frame', rep);
  check(rep && rep.origin === 'null', 'the artifact runs in an opaque origin', rep && rep.origin);
  check(rep && (rep.cookie === '' || /^threw/.test(rep.cookie)), 'the artifact cannot read cookies', rep && rep.cookie);
  check(rep && rep.api === 'blocked', 'the artifact cannot call Agora\'s API as the viewer', rep && rep.api);

  // The viewer (0092): a slim bar, and the frame filling the rest of the
  // window to the right of the sidebar, edge to edge.
  const viewerRects = `(() => {
    const r = s => { const e = document.querySelector(s); if (!e) return null; const b = e.getBoundingClientRect(); const cs = getComputedStyle(e);
      return cs.display === 'none' ? null : { top: Math.round(b.top), bottom: Math.round(b.bottom), left: Math.round(b.left), right: Math.round(b.right), width: Math.round(b.width), height: Math.round(b.height) }; };
    const f = document.querySelector('[data-artifact-frame]'), cs = f && getComputedStyle(f);
    return { w: innerWidth, h: innerHeight, bar: r('[data-viewer-bar]'), frame: r('[data-artifact-frame]'), side: r('#sidebar'),
      border: cs && cs.borderTopWidth + ' ' + cs.borderLeftWidth, radius: cs && cs.borderTopLeftRadius, scroll: document.scrollingElement.scrollHeight - innerHeight };
  })()`;
  const fills = (g, left) => g && g.bar && g.frame && g.frame.top === g.bar.bottom && g.frame.bottom === g.h && g.frame.right === g.w && g.frame.left === left
    && g.bar.height <= 64 && g.border === '0px 0px' && g.radius === '0px' && g.scroll <= 0;
  let vg = await ev(viewerRects);
  check(fills(vg, vg.side ? vg.side.right : 0) && vg.side, 'the frame fills the window below the bar, right of the sidebar, with no border or margin', vg);
  check(await ev(`(() => { const m = document.querySelector('[data-artifact-meta]'); return !!m && /^by .+ · version 1 · updated /.test(m.textContent.trim()); })()`), 'the bar says by whom, which version and when', await ev(`(document.querySelector('[data-artifact-meta]') || {}).textContent`));
  await shot('desktop-artifact');
  // The sidebar toggle: hides the sidebar, the frame widens to the whole
  // window; the choice survives a reload; and it comes back.
  check(await ev(`document.querySelector('[data-side-toggle]').getAttribute('aria-expanded') === 'true'`), 'the sidebar toggle says the sidebar is shown', null);
  await press('[data-side-toggle]');
  await settle();
  vg = await ev(viewerRects);
  check(!vg.side && fills(vg, 0) && vg.frame.width === vg.w, 'hiding the sidebar widens the frame to the whole window', vg);
  check(await ev(`document.querySelector('[data-side-toggle]').getAttribute('aria-expanded') === 'false'`), 'the toggle says the sidebar is hidden', null);
  await shot('desktop-artifact-sidebar-hidden');
  await go(artPath);
  vg = await ev(viewerRects);
  check(!vg.side && fills(vg, 0), 'after a reload the sidebar stays hidden', vg);
  await press('[data-side-toggle]');
  await settle();
  await go(artPath);
  vg = await ev(viewerRects);
  check(vg.side && fills(vg, vg.side.right), 'shown again, it stays shown after a reload', vg);
  // Ctrl+\ toggles it too.
  await send('Input.dispatchKeyEvent', { type: 'keyDown', key: '\\', code: 'Backslash', modifiers: 2, windowsVirtualKeyCode: 220 });
  await send('Input.dispatchKeyEvent', { type: 'keyUp', key: '\\', code: 'Backslash', modifiers: 2, windowsVirtualKeyCode: 220 });
  await settle();
  check(!(await ev(viewerRects)).side, 'Ctrl+\\ hides the sidebar', null);
  await send('Input.dispatchKeyEvent', { type: 'keyDown', key: '\\', code: 'Backslash', modifiers: 2, windowsVirtualKeyCode: 220 });
  await send('Input.dispatchKeyEvent', { type: 'keyUp', key: '\\', code: 'Backslash', modifiers: 2, windowsVirtualKeyCode: 220 });
  await settle();
  check(!!(await ev(viewerRects)).side, 'and shows it again', null);

  // A content link copied out of the browser opens nothing signed out
  // (0091): the frame's link has used up its one-time ticket. Node's
  // fetch sends no cookies.
  const leak = async u => { const r = await fetch(u); return { status: r.status, body: (await r.text()).slice(0, 60) }; };
  const lf = await leak(await ev(`document.querySelector('[data-artifact-frame]').src`));
  check(lf.status === 404, 'the frame\'s link, copied after it loaded, opens nothing signed out', lf);
  // Open in a new tab: /a/{id}/full sends a real tab to a fresh content
  // link; it opens, its address opens nothing signed out, and reloading it
  // works for the signed-in viewer (the session reaches the content path).
  check(await ev(`document.querySelector('[data-open-tab]').getAttribute('href') === ${JSON.stringify(artPath + '/full')}`), 'Open in a new tab links to /a/{id}/full', null);
  await go(artPath + '/full');
  check(await waitFor(`location.pathname.startsWith(${JSON.stringify(artPath + '/c/')}) && (document.getElementById('out') || {}).textContent === 'script ran'`, 10000), 'Open in a new tab opens the artifact on its own, its script running', await ev('location.href'));
  const tabURL = await ev('location.href');
  const lt = await leak(tabURL);
  check(lt.status === 404, 'the tab\'s address opens nothing signed out', lt);
  await go(new URL(tabURL).pathname);
  check(await waitFor(`(document.getElementById('out') || {}).textContent === 'script ran'`, 8000), 'reloading the tab works for the signed-in viewer', await ev('document.body.textContent.slice(0, 80)'));
  await go(artPath);
  // Headers: content under /a/{id}/c/ carries the sandbox policy and may be
  // framed by Agora; the viewer page under the same /a/{id} carries Agora's.
  const hdrs = await ev(`Promise.all([fetch(${JSON.stringify(new URL(tabURL).pathname)}), fetch(${JSON.stringify(artPath)})]).then(([c, p]) => ({
    content: [c.status, c.headers.get('content-security-policy'), c.headers.get('x-frame-options')], page: [p.status, p.headers.get('content-security-policy'), p.headers.get('x-frame-options')] }))`);
  check(hdrs.content[0] === 200 && /^sandbox allow-scripts/.test(hdrs.content[1] || '') && hdrs.content[2] === null && (hdrs.content[1] || '').includes(`${BASE}${artPath}/c/`),
    'content at /a/{id}/c/… is sandboxed, framable by Agora, limited to its own path', hdrs.content);
  check(hdrs.page[0] === 200 && hdrs.page[2] === 'DENY' && /frame-ancestors 'none'/.test(hdrs.page[1] || '') && !/sandbox/.test(hdrs.page[1] || ''), 'the viewer page keeps Agora\'s own headers', hdrs.page);

  // Version 2 through the API: files linked by relative paths load from
  // the artifact's own signed link.
  const v2 = await ev(`fetch('/api/v1/artifacts/${artId}/versions', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
    base_version: 1, files: [
      { path: 'index.html', content: '<!doctype html><link rel="stylesheet" href="css/site.css"><p id="out">waiting</p><script src="app.js"></script>' },
      { path: 'css/site.css', content: 'body { color: rgb(1, 2, 3) }' },
      { path: 'app.js', content: ${JSON.stringify(probe)} },
      { path: 'data.json', content: '{"n": 42}' },
    ] }) }).then(r => r.status)`);
  check(v2 === 200, 'a new version publishes through the API', v2);
  const stale = await ev(`fetch('/api/v1/artifacts/${artId}/versions', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ base_version: 1, files: [{ path: 'index.html', content: 'late' }] }) }).then(r => r.status)`);
  check(stale === 409, 'an update from a stale version gets 409', stale);
  await go(artPath);
  check(await waitFor(`!!document.querySelector('[data-artifact-meta]') && document.querySelector('[data-artifact-meta]').textContent.includes('version 2')`), 'the page shows version 2', null);
  rep = await askFrame();
  check(rep && rep.text === 'script ran' && rep.color === 'rgb(1, 2, 3)', 'its script and stylesheet load from relative paths', rep);
  check(rep && rep.data === 42, 'it can fetch its own data file', rep && rep.data);
  check(rep && rep.api === 'blocked' && rep.origin === 'null', 'and still cannot call Agora', rep);

  // ---- sharing artifacts (0076, 0092) ---------------------------------------
  console.log('desktop: Share: add and remove access, copy the link; a room member opens it, an outsider cannot');
  const SHARE = seed.share_room;
  const shareOpen = `!!document.querySelector('details[data-share][open] #share-member')`;
  check(!(await ev(shareOpen)), 'the Share panel starts closed', null);
  await press('details[data-share] > summary');
  check(await waitFor(shareOpen, 3000), 'Share opens its panel, with a field to add people', null);
  await shot('desktop-artifact-share');
  // It floats in the middle of the window over a dimmed page (0269).
  const floats = await ev(`(() => { const p = document.querySelector('.share-panel'), b = p.getBoundingClientRect(), s = document.querySelector('details[data-share] > summary');
    const under = [[8, 8], [8, innerHeight - 8], [innerWidth - 8, innerHeight - 8], [120, innerHeight / 2]].map(([x, y]) => document.elementFromPoint(x, y) === s);
    return { x: b.left + b.width / 2 - innerWidth / 2, y: b.top + b.height / 2 - innerHeight / 2, top: b.top, left: b.left, bottom: innerHeight - b.bottom, radius: parseFloat(getComputedStyle(p).borderTopLeftRadius), under, dim: getComputedStyle(s, '::before').backgroundColor }; })()`);
  check(floats && Math.abs(floats.x) < 1 && Math.abs(floats.y) < 1 && Math.min(floats.top, floats.left, floats.bottom) >= 31 && floats.radius >= 12 && floats.under.every(Boolean) && !/, 0\)$|transparent/.test(floats.dim),
    'the sheet is centered with a margin and rounded corners, and the whole page behind it, sidebar included, is dimmed', floats);
  check(await waitFor(`document.activeElement === document.querySelector('.share-panel')`, 2000), 'opening it moves the focus in', null);
  const tab = async shift => { for (const type of ['keyDown', 'keyUp']) await send('Input.dispatchKeyEvent', { type, key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9, modifiers: shift ? 8 : 0 }); };
  await tab(true);
  const tabLast = await ev(`document.querySelector('.share-foot').contains(document.activeElement)`);
  await tab(false);
  check(tabLast && await ev(`document.activeElement.matches('.share-copy')`), 'Tab stays in the sheet, both ways', tabLast);
  await press('[data-share-close]');
  check(await waitFor(`!document.querySelector('details[data-share][open]')`, 2000), 'its close button closes it', null);
  await press('details[data-share] > summary');
  await waitFor(shareOpen, 3000);
  // A real click on the artifact itself, outside the panel, closes it
  // (0095): the click lands where the frame is, which used to swallow it.
  const outside = await ev(`(() => { const f = document.querySelector('[data-artifact-frame]').getBoundingClientRect(); return { x: f.left + 40, y: f.bottom - 40 }; })()`);
  for (const type of ['mousePressed', 'mouseReleased']) await send('Input.dispatchMouseEvent', { type, x: outside.x, y: outside.y, button: 'left', clickCount: 1 });
  check(await waitFor(`!document.querySelector('details[data-share][open]')`, 3000), 'clicking the artifact outside the Share panel closes it', null);
  await press('details[data-share] > summary');
  check(await waitFor(shareOpen, 3000), 'Share opens again', null);
  await press('#share-member');
  check(await ev(shareOpen), 'clicking inside the panel keeps it open', null);
  // Copy link: the page's short link.
  await press('details[data-share] [data-artifact-copy]');
  const artLink = await waitFor('navigator.clipboard.readText().then(t => t.includes("/a/") && t)', 3000);
  check(artLink === `${BASE}${artPath}` && /\/a\/[1-9A-HJ-NP-Za-km-z]{22}$/.test(artLink), 'Copy link copies /a/<22-character short id>', artLink);
  // Add a person, see the grant, remove it.
  const grantFor = who => `[...document.querySelectorAll('#access [data-grant]')].find(li => li.textContent.includes(${JSON.stringify('@' + who)}))`;
  await press('#share-member');
  await send('Input.insertText', { text: '@' + seed.outsider.handle });
  await press('form:has(#share-member) button[type=submit]');
  check(await waitFor(`location.pathname === ${JSON.stringify(artPath)} && ${shareOpen} && !!${grantFor(seed.outsider.handle)}`, 10000),
    `Add gives @${seed.outsider.handle} access; the panel is open again with the grant listed`, await ev(`(document.querySelector('#access') || {}).textContent`));
  await press(`[data-grant] button[aria-label="Remove @${seed.outsider.handle}"]`);
  check(await waitFor(`location.pathname === ${JSON.stringify(artPath)} && ${shareOpen} && !${grantFor(seed.outsider.handle)}`, 10000),
    `Remove takes @${seed.outsider.handle}'s access away`, await ev(`(document.querySelector('#access') || {}).textContent`));
  // Share with the room.
  await ev(`(() => { const s = document.querySelector('#share-room');
    s.value = [...s.options].find(o => o.textContent === ${JSON.stringify('#' + SHARE.slug)}).value; return true; })()`);
  await press('.share-more details:has(#share-room) > summary');
  await press('form:has(#share-room) button[type=submit]');
  check(await waitFor(`location.pathname === ${JSON.stringify(artPath)} && [...document.querySelectorAll('#access [data-grant]')].some(li => li.textContent.includes(${JSON.stringify('#' + SHARE.slug)}))`, 10000),
    `the Share panel lists #${SHARE.slug}`, await ev(`(document.querySelector('#access') || {}).textContent`));
  await shot('desktop-artifact-access');
  // The sheet's layout (0264), with scrollbars that take space.
  await send('Emulation.setScrollbarsHidden', { hidden: false });
  const shareLayout = `(() => { const p = document.querySelector('.share-panel'), l = p.querySelector('.share-list'), pb = p.getBoundingClientRect();
    const scrolls = [p, ...p.querySelectorAll('*')].filter(e => !e.matches('.sr-only') && /auto|scroll/.test(getComputedStyle(e).overflowY) && e.scrollHeight > e.clientHeight + 1).map(e => e.className);
    const edge = e => l.contains(e) ? l.getBoundingClientRect().left + l.clientLeft + l.clientWidth : pb.right;
    const cut = [...p.querySelectorAll('a, button, select, input, summary, .share-role')].filter(e => { const b = e.getBoundingClientRect(); return b.width > 0 && b.right > edge(e) + 0.5; }).map(e => e.outerHTML.slice(0, 80));
    const seen = s => { const b = p.querySelector(s).getBoundingClientRect(); return b.top >= pb.top - 0.5 && b.bottom <= Math.min(pb.bottom, innerHeight) + 0.5; };
    return { scrolls, cut, sideways: p.scrollWidth > p.clientWidth || l.scrollWidth > l.clientWidth, head: seen('.share-head'), foot: seen('.share-foot'), bar: l.offsetWidth - l.clientWidth, inside: pb.bottom <= innerHeight }; })()`;
  let sh = await ev(shareLayout);
  check(sh.scrolls.length === 0 && !sh.cut.length && !sh.sideways && sh.head && sh.foot, 'a short Share sheet has nothing to scroll and nothing cut off', sh);
  await press('details[data-share] [data-artifact-copy]');
  await waitFor(`document.querySelector('.share-copy.is-copied')`, 2000);
  sh = await ev(shareLayout);
  check(await ev(`!!document.querySelector('.share-copy.is-copied')`) && sh.scrolls.length === 0, '"Copied" adds no scrollbar', sh);
  await shot('desktop-artifact-copied');
  await ev(`(() => { const l = document.querySelector('.share-list'), li = l.querySelector('[data-grant]'); for (let i = 0; i < 40; i++) { const c = li.cloneNode(true); c.querySelector('.share-name').textContent = 'A rather long name for somebody or something ' + i; l.appendChild(c); } document.querySelector('#share-title').textContent = 'Share “' + 'A very long title '.repeat(12) + '”'; return true; })()`);
  sh = await ev(shareLayout);
  check(sh.bar > 2, 'the browser shows scrollbars that take space (or the next check proves nothing)', sh);
  check(sh.scrolls.length === 1 && sh.scrolls[0] === 'share-list' && !sh.cut.length && !sh.sideways && sh.head && sh.foot && sh.inside, 'with 40 entries only the list scrolls; the head and foot stay, and nothing is cut off', sh);
  await shot('desktop-artifact-share-long');
  await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: 'dark' }] });
  await sleep(500); // the colors fade
  await shot('desktop-artifact-share-dark');
  await send('Emulation.setEmulatedMedia', { features: [] });
  await sleep(500);
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 480, deviceScaleFactor: 1, mobile: false });
  sh = await ev(shareLayout);
  check(sh.scrolls.length === 1 && sh.scrolls[0] === 'share-body' && sh.head && sh.inside && !sh.cut.length, 'in a short window everything below the head scrolls', sh);
  await shot('desktop-artifact-share-short');
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await send('Emulation.setScrollbarsHidden', { hidden: true });
  // Escape closes the panel.
  await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
  await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
  check(await waitFor(`!document.querySelector('details[data-share][open]')`, 2000), 'Escape closes the Share panel', null);
  const asSeeded = async who => {
    await send('Network.clearBrowserCookies');
    for (const c of who.cookies) await send('Network.setCookie', { name: c.name, value: c.value, url: BASE });
  };
  try {
    await asSeeded(seed.member);
    await go(artPath);
    rep = await askFrame();
    check(rep && rep.text === 'script ran', `@${seed.member.handle}, in #${SHARE.slug}, opens the artifact`, rep);
    await press('details[data-share] > summary');
    check(await waitFor(`!!document.querySelector('details[data-share][open]') && !document.querySelector('#share-member') && document.querySelector('details[data-share]').textContent.includes('Only they can share it')`, 3000),
      'a viewer\'s Share panel has no controls, only who owns it and Copy link', await ev(`(document.querySelector('details[data-share]') || {}).textContent`));
    check(await ev(`document.querySelector('[data-artifact-meta]').textContent.includes(${JSON.stringify(seed.email.split('@')[0].replace(/^./, c => c.toUpperCase()))})`),
      'a viewer sees who owns it', await ev(`document.querySelector('[data-artifact-meta]').textContent`));
    await asSeeded(seed.outsider);
    const status = await ev(`fetch(${JSON.stringify(artPath)}).then(r => r.status)`);
    await go(artPath);
    check(status === 404 && !(await ev(`!!document.querySelector('[data-artifact-frame]')`)), `@${seed.outsider.handle}, not in the room, gets not found`, status);
    await shot('desktop-artifact-outsider');
  } finally {
    await asSeeded(seed);
  }

  // ---- public artifacts (0092) -----------------------------------------------
  console.log('desktop: General access "Anyone with the link"; a signed-out browser opens it, and is refused a private one');
  await go(artPath);
  await press('details[data-share] > summary');
  await ev(`(() => { window.__beforeSave = 1; return true; })()`);
  await press('details[data-share] input[name=public][value="1"]');
  check(await waitFor(`window.__beforeSave === undefined && location.pathname === ${JSON.stringify(artPath)} && !!document.querySelector('details[data-share][open] input[name=public][value="1"]:checked')`, 10000),
    'choosing "Anyone with the link" makes it public at once (no Save needed)', null);
  // A private artifact to be refused.
  const roster0 = await ev(`fetch('/api/v1/artifacts', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ title: 'UI private ${stamp}', files: [{ path: 'index.html', content: '<p>private</p>' }] }) }).then(r => r.json()).then(j => j.artifact.id)`);
  // A browser that is not signed in: no cookies at all.
  const signedOut = async () => { await send('Network.clearBrowserCookies'); };
  const anonPage = `(() => ({ path: location.pathname, sidebar: !!document.querySelector('#sidebar, .sidebar'), note: (document.querySelector('[data-artifact-unverified]') || {}).textContent,
    signIn: (document.querySelector('a[data-sign-in]') || {}).getAttribute ? document.querySelector('a[data-sign-in]').getAttribute('href') : null,
    share: !!document.querySelector('[data-artifact-copy]'), frame: !!document.querySelector('[data-artifact-frame]'), controls: !!document.querySelector('details[data-share], [data-artifact-menu], [data-side-toggle]') }))()`;
  try {
    await signedOut();
    await go(artPath);
    const ap = await ev(anonPage);
    check(ap.path === artPath && ap.frame, 'signed out, the public artifact opens', ap);
    check(!ap.sidebar && !ap.controls, 'signed out, there is no sidebar and no app controls', ap);
    check(ap.note === 'Content is user-generated and unverified.', 'the bar says the content is user-generated and unverified', ap);
    check(ap.signIn === '/auth/login?return_to=' + encodeURIComponent(artPath) && ap.share, 'the bar offers Share (copy link) and Sign in, back to this artifact', ap);
    rep = await askFrame();
    check(rep && rep.text === 'script ran' && rep.origin === 'null' && rep.api === 'blocked', 'signed out, its script runs, still sandboxed', rep);
    vg = await ev(viewerRects);
    check(fills(vg, 0) && vg.frame.width === vg.w, 'signed out, the frame fills the whole window below the bar', vg);
    await shot('desktop-artifact-public');
    // A private artifact: refused (sent to sign in), no frame.
    await go(`/a/${short(roster0)}`);
    check(await waitFor(`!document.querySelector('[data-artifact-frame]') && !location.pathname.startsWith('/a/')`, 8000), 'signed out, a private artifact is refused (sign in), with no frame', await ev('location.pathname'));
  } finally {
    await asSeeded(seed);
  }
  // Private again: the signed-out browser is refused at once.
  await go(artPath);
  await press('details[data-share] > summary');
  await ev(`(() => { window.__beforeSave = 1; return true; })()`);
  await press('details[data-share] input[name=public][value="0"]');
  check(await waitFor(`window.__beforeSave === undefined && !!document.querySelector('details[data-share][open] input[name=public][value="0"]:checked')`, 10000), '"Only people with access" makes it private again', null);
  try {
    await signedOut();
    await go(artPath);
    check(await waitFor(`!document.querySelector('[data-artifact-frame]') && !location.pathname.startsWith('/a/')`, 8000), 'made private, the signed-out browser is refused', await ev('location.pathname'));
  } finally {
    await asSeeded(seed);
  }

  // ---- CDNs (0085) -----------------------------------------------------------
  console.log('desktop: an artifact loads a script from an allowed CDN, not from elsewhere');
  // Version 3: a small, versioned script from cdnjs (allowed) and one from
  // ajax.googleapis.com (not on the list). A securitypolicyviolation event
  // tells a CSP block apart from a network failure.
  const CDN_OK = 'https://cdnjs.cloudflare.com/ajax/libs/dayjs/1.11.10/dayjs.min.js'; // 7 KB, UMD: defines dayjs
  const CDN_NO = 'https://ajax.googleapis.com/ajax/libs/jquery/3.7.1/jquery.min.js';
  const cdnProbe = `
    const report = { origin: self.origin, text: 'script ran', ok: cdn.ok, no: cdn.no,
      lib: typeof dayjs === 'function' ? dayjs('2026-01-02').format('D MMM YYYY') : 'missing', jquery: typeof jQuery };
    const done = Promise.all([
      fetch(${JSON.stringify(CDN_OK)}).then(() => { report.fetch = 'reached'; }, () => { report.fetch = 'blocked'; }),
      new Promise(r => setTimeout(r, 300)),
    ]).then(() => { report.violations = cdn.violations.slice(); });
    addEventListener('message', ev => { if (ev.data === 'report?') done.then(() => ev.source.postMessage({ artifactReport: report }, '*')); });`;
  const v3 = await ev(`fetch('/api/v1/artifacts/${artId}/versions', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
    base_version: 2, replace: true, files: [
      { path: 'index.html', content: ${JSON.stringify(`<!doctype html><p id="out">cdn</p>
<script>window.cdn = { violations: [] }; addEventListener('securitypolicyviolation', e => cdn.violations.push(e.effectiveDirective + ' ' + e.blockedURI));</script>
<script src="${CDN_OK}" onload="cdn.ok = 'loaded'" onerror="cdn.ok = 'error'"></script>
<script src="${CDN_NO}" onload="cdn.no = 'loaded'" onerror="cdn.no = 'error'"></script>
<script src="app.js"></script>`)} },
      { path: 'app.js', content: ${JSON.stringify(cdnProbe)} },
    ] }) }).then(r => r.status)`);
  check(v3 === 200, 'version 3, with CDN scripts, publishes', v3);
  await go(artPath);
  rep = await askFrame();
  const blocked = (rep && rep.violations || []);
  const blockedOk = blocked.some(v => v.includes('cdnjs.cloudflare.com') && v.startsWith('script'));
  if (rep && rep.ok === 'error' && !blockedOk) {
    // Not the policy: the browser couldn't fetch it. Say so plainly.
    check(false, `the allowed CDN script loads: NETWORK FAILURE fetching ${CDN_OK} (no CSP violation; the CSP did not block it, but this run could not verify it loads)`, rep);
  } else {
    check(rep && rep.ok === 'loaded' && rep.lib === '2 Jan 2026' && !blockedOk, 'a script from cdnjs.cloudflare.com loads and runs', rep);
  }
  check(rep && rep.no !== 'loaded' && rep.jquery === 'undefined' && blocked.some(v => v.includes('ajax.googleapis.com')),
    'a script from ajax.googleapis.com (not on the list) is blocked by the CSP', rep);
  check(rep && rep.fetch === 'blocked' && blocked.some(v => v.startsWith('connect-src')), 'the page still cannot fetch from the CDN (connect-src)', rep);
  await shot('desktop-artifact-cdn');

  // ---- artifact cards and the Artifacts page (0078) ---------------------------
  console.log('desktop: a message linking to the artifact shows its card; the sidebar opens the Artifacts page');
  const artTitle = `UI artifact ${stamp}`;
  await go(`/r/${BUSY.slug}`);
  check(await atPath(`/r/${BUSY.slug}`), `#${BUSY.slug} opens`, await ev('location.pathname'));
  const cardText = `the page ${stamp}: ${BASE}${artPath}`;
  r = await sendMessage(cardText);
  check(r.shown, 'the message with the artifact link appears', r);
  const cardIn = `(() => { const li = [...document.querySelectorAll('[data-main-list] > li')].find(li => li.textContent.includes(${JSON.stringify(`the page ${stamp}`)}));
    const c = li && li.querySelector('a.artifact-card[href="${artPath}"][data-artifact-card="${artId}"] .artifact-card-title'); return c && c.textContent; })()`;
  check(await waitFor(cardIn, 8000) === artTitle, 'the live message shows the artifact\'s card with its title', await ev(cardIn));
  await go(`/r/${BUSY.slug}`);
  check(await waitFor(cardIn, 8000) === artTitle, 'after a reload, the card is still there', await ev(cardIn));
  await shot('desktop-artifact-card');
  await press('a[data-side-artifacts]');
  check(await waitFor(`location.pathname === '/a' && !!document.querySelector('[data-artifact-list]')`, 10000), 'the sidebar\'s Artifacts link opens /a', await ev('location.pathname'));
  check(await waitFor(`(() => { const li = document.querySelector('[data-artifact="${artId}"]'); return !!li && li.textContent.includes(${JSON.stringify(artTitle)}); })()`),
    'the Artifacts page lists the artifact', await ev(`(document.querySelector('[data-artifact-list]') || {}).textContent`));
  await shot('desktop-artifacts-page');

  // ---- deleting and restoring an artifact (0077) ----------------------------
  console.log('desktop: delete an artifact from its danger zone, see it pending, restore it');
  const delTitle = `UI doomed ${stamp}`;
  const delId = await ev(`fetch('/api/v1/artifacts', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ title: ${JSON.stringify(delTitle)}, files: [{ path: 'index.html', content: '<p>doomed</p>' }] }) })
    .then(r => r.json()).then(j => j.artifact && j.artifact.id)`);
  check(!!delId, 'a second artifact is published through the API', delId);
  await go(`/a/${short(delId)}`);
  await press('[data-artifact-menu] > summary');
  check(await waitFor(`!!document.querySelector('[data-artifact-menu][open] [data-artifact-versions]') && !!document.querySelector('[data-artifact-menu][open] [data-artifact-files]')`, 3000), 'the menu holds versions, files and Delete', null);
  await shot('desktop-artifact-menu');
  await ev(`document.querySelector('[data-artifact-danger] summary').scrollIntoView({ block: 'center' })`);
  await settle();
  await press('[data-artifact-danger] summary');
  check(await waitFor(`!!document.querySelector('[data-artifact-danger] details[open] button[type=submit]')`), 'the danger zone asks to confirm', null);
  await press('[data-artifact-danger] details[open] button[type=submit]');
  check(await waitFor(`location.pathname === '/a/${short(delId)}' && !!document.querySelector('[data-artifact-pending]') && !document.querySelector('[data-artifact-frame]')`, 10000),
    'after Delete, its page says deleted, restorable until, with no frame', await ev(`(document.querySelector('main') || {}).textContent`));
  await shot('desktop-artifact-deleted');
  await go('/a');
  check(await waitFor(`(() => { const s = document.querySelector('[data-artifact-pending-list]'); return !!s && s.textContent.includes(${JSON.stringify(delTitle)}); })()`),
    'the Artifacts page lists it under Pending deletion', await ev(`(document.querySelector('[data-artifact-pending-list]') || {}).textContent`));
  check(!(await ev(`!!document.querySelector('[data-artifact-list] [data-artifact="${delId}"]')`)), 'it is not in the main list', null);
  await ev(`document.querySelector('[data-artifact-pending-list] [data-artifact="${delId}"] button[type=submit]').scrollIntoView({ block: 'center' })`);
  await settle();
  await press(`[data-artifact-pending-list] [data-artifact="${delId}"] button[type=submit]`);
  check(await waitFor(`location.pathname === '/a/${short(delId)}' && !!document.querySelector('[data-artifact-frame]')`, 10000), 'Restore brings it back, framed', await ev('location.pathname'));

  // ---- agent cards keep their content inside (0089) ------------------------
  console.log('desktop: agent cards hold their text');
  const agentRes = await ev(`fetch('/api/v1/agents', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: 'Layout Probe', handle: 'probe-${stamp}', runtime: 'claude',
      role: 'Engineer: a role long enough to need clamping on a narrow card in the grid view of the agents page.' }) }).then(r => r.status)`);
  check(agentRes === 201, 'a test agent is created', agentRes);
  await go('/agents?view=grid');
  // The longest runner line there is: a pinned runner with a long name.
  const spill = await ev(`(() => {
    for (const r of document.querySelectorAll('.agent-card .runner')) {
      const dot = r.querySelector('.dot');
      r.textContent = 'pinned to brennan-mac-mini-m4-with-a-long-hostname.local, online';
      if (dot) r.prepend(dot);
    }
    const out = [];
    for (const card of document.querySelectorAll('.agent-card')) {
      const c = card.getBoundingClientRect();
      for (const el of card.querySelectorAll('*')) {
        const b = el.getBoundingClientRect();
        if (b.width && (b.left < c.left - 1 || b.right > c.right + 1)) out.push(el.className || el.tagName);
      }
    }
    return out;
  })()`);
  check(Array.isArray(spill) && spill.length === 0, 'nothing on an agent card spills outside it, even a long runner line', spill);
  await shot('desktop-agents-grid');

  // ---- full-access warnings (0107) ------------------------------------------
  console.log('desktop: a risky full-access agent shows its warnings and fixes');
  const risky = `risky-${stamp}`;
  const riskyRes = await ev(`fetch('/api/v1/agents', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: 'Risky Probe', handle: '${risky}', runtime: 'claude', model: 'claude-haiku-5-5', access: 'full', mention_policy: 'room' }) }).then(r => r.status)`);
  check(riskyRes === 201, 'a full-access agent on Haiku is created', riskyRes);
  await go(`/agents/${risky}`);
  const riskW = await ev(`[...document.querySelectorAll('[data-risk-warning]')].map(e => e.getAttribute('data-risk-warning'))`);
  check(Array.isArray(riskW) && riskW.join() === 'others_can_wake,small_model', 'the agent page shows both warnings', riskW);
  await shot('desktop-agent-warnings');
  await go('/agents?view=grid');
  check(await ev(`document.querySelectorAll('.agent-card-warnings [data-risk-warning]').length`) === 2, 'its card in the grid shows them, compact', null);
  await shot('desktop-agents-grid-warnings');

  // ---- removing a runner (0088) ---------------------------------------------
  console.log('desktop: Remove a runner on Run your agents');
  await go('/agents/runners');
  const runnerRow = `[...document.querySelectorAll('tr')].find(tr => tr.textContent.includes(${JSON.stringify(seed.runner)}))`;
  check(await waitFor(`!!${runnerRow}`), 'Run your agents lists the runner', seed.runner);
  const buttons = await ev(`(() => { const tr = ${runnerRow};
    const rm = tr.querySelector('[data-runner-remove] > summary'), rv = tr.querySelector('details:not([data-runner-remove]) > summary');
    if (!rm || !rv) return null; const a = rm.getBoundingClientRect(), b = rv.getBoundingClientRect();
    return { remove: rm.textContent.trim(), revoke: rv.textContent.trim(), sameLine: Math.abs(a.top - b.top) < 4, apart: a.right <= b.left || b.right <= a.left }; })()`);
  check(buttons && buttons.remove === 'Remove' && buttons.revoke === 'Revoke' && buttons.sameLine && buttons.apart, 'Remove sits next to Revoke', buttons);
  await ev(`${runnerRow}.querySelector('[data-runner-remove] > summary').scrollIntoView({ block: 'center' })`);
  await settle();
  await press('[data-runner-remove] > summary');
  check(await waitFor(`(() => { const d = document.querySelector('[data-runner-remove][open]'); return !!d && d.textContent.includes('It is online, so it is told to remove itself'); })()`),
    'Remove asks to confirm, saying the runner removes itself', await ev(`(document.querySelector('[data-runner-remove]') || {}).textContent`));
  await shot('desktop-runner-remove');
  await press('[data-runner-remove][open] button[type=submit]');
  check(await waitFor(`location.pathname === '/agents/runners' && document.body.textContent.includes('Runner removed.') && !${runnerRow}`, 10000),
    'after Remove the runner is gone from the list, with a notice', await ev(`location.pathname + location.search`));

  // ---- OpenCode's model picker (0093) ---------------------------------------
  console.log('desktop: OpenCode models from a runner, grouped by author with names and prices');
  // A runner of this account reports OpenCode with lmstudio models and
  // OpenRouter models with their details, as kolo from 0093 does.
  const models = await ev(`(async () => {
    const k = await (await fetch('/api/v1/keys', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ label: 'models-${stamp}', preset: 'runner' }) })).json();
    const info = [
      ['openrouter/~anthropic/claude-fable-latest', 'Claude Fable Latest', 1000000, 8, 40, '2026-06-09'],
      ['openrouter/anthropic/claude-sonnet-5.5', 'Claude Sonnet 5.5', 1000000, 2, 10, '2026-09-28'],
      ['openrouter/anthropic/claude-haiku-5.5', 'Claude Haiku 5.5', 1000000, 0.1, 0.5, '2026-10-07'],
      ['openrouter/deepseek/deepseek-v4-pro', 'DeepSeek V4 Pro', 1048576, 0.9, 1.5, '2026-04-24'],
      ['openrouter/google/gemini-3.1-pro-preview', 'Gemini 3.1 Pro Preview', 1048576, 2, 12, '2026-02-19'],
      ['openrouter/google/gemma-4-31b-it:free', 'Gemma 4 31B (free)', 262144, 0, 0, '2026-04-02'],
      ['openrouter/~openai/gpt-sol-latest', 'GPT Sol Latest', 1050000, 2, 10, '2026-09-11'],
      ['openrouter/qwen/qwen3.6-27b', 'Qwen3.6 27B', 262144, 0.32, 3.2, '2026-04-22'],
      ['openrouter/mistralai/devstral-2512', 'Devstral 2', 262144, 0.4, 2, '2025-12-09'],
      ['openrouter/~z-ai/glm-latest', 'GLM Latest', 1048576, 0.0699, 1.4, '2026-08-19'],
      ['openrouter/~moonshotai/kimi-latest', 'Kimi Latest', 1048576, 0.1824, 11.0055, '2026-04-27'],
      ['openrouter/openrouter/auto', 'Auto Router', 2000000, 0, 0, '2023-11-08'],
      ['openrouter/x-ai/grok-4.3', 'Grok 4.3', 2000000, 1.25, 2.5, '2026-07-14'],
      ['openrouter/deepseek/deepseek-v4-flash', 'DeepSeek V4 Flash', 1048576, 0.14, 0.28, '2026-04-24'],
      ['openrouter/openai/gpt-6-astra', 'GPT-6 Astra', 1050000, 5, 30, '2026-10-01'],
      ['openrouter/meta-llama/llama-4-maverick', 'Llama 4 Maverick', 1048576, 0.15, 0.6, '2025-04-05'],
    ].map(([id, name, context, input, output, released]) => ({ id, name, context, cost: { input, output }, released }));
    const models = ['lmstudio/qwen/qwen3.6-27b', 'lmstudio/openai/gpt-oss-20b', 'opencode/big-pickle', ...info.map(m => m.id)];
    const r = await fetch('/api/v1/runner/heartbeat', { method: 'POST', credentials: 'omit',
      headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + k.secret },
      body: JSON.stringify({ name: 'models-${stamp}', hostname: 'models-${stamp}.lan', version: 'kolo ui',
        runtimes: { opencode: { version: '1.19.6', models, model_info: info } } }) });
    return r.status;
  })()`);
  check(models === 200, 'a runner reports OpenCode models with details', models);
  await go('/agents/new');
  check(await waitFor(`!!document.querySelector('#agent-runtime option[value=opencode]')`), 'the new-agent form offers OpenCode', null);
  await ev(`(() => { const s = document.querySelector('#agent-runtime'); s.value = 'opencode'; s.dispatchEvent(new Event('change', { bubbles: true })); })()`);
  const picker = () => ev(`(() => {
    const m = document.querySelector('#agent-model');
    const groups = [...m.querySelectorAll('optgroup')].map(g => ({ label: g.label, options: [...g.querySelectorAll('option')].map(o => o.textContent) }));
    const fable = m.querySelector('option[value="openrouter/~anthropic/claude-fable-latest"]');
    const f = document.querySelector('#agent-model-filter');
    return { groups, fable: fable && fable.textContent, fableTitle: fable && fable.title, filter: !!f && !f.closest('[hidden]'),
      count: (document.querySelector('.model-filter-count') || {}).textContent };
  })()`);
  let pk = await picker();
  const labels = pk.groups.map(g => g.label);
  check(labels.includes('lmstudio') && labels.includes('opencode') && labels.includes('OpenRouter · anthropic') && labels.includes('OpenRouter · google'),
    'the picker has lmstudio, opencode and OpenRouter author groups', labels);
  check(labels.indexOf('lmstudio') === 0 && labels.indexOf('OpenRouter · anthropic') < labels.indexOf('OpenRouter · z-ai'),
    'lmstudio first, then the authors in order', labels);
  check(pk.fable === 'Claude Fable Latest — 1M ctx · $8/$40' && pk.fableTitle === 'openrouter/~anthropic/claude-fable-latest',
    'an OpenRouter model shows its name, context and price, its ID as the title', pk);
  const anthropic = (pk.groups.find(g => g.label === 'OpenRouter · anthropic') || {}).options || [];
  check(anthropic.join('|') === 'Claude Haiku 5.5 — 1M ctx · $0.1/$0.5|Claude Sonnet 5.5 — 1M ctx · $2/$10|Claude Fable Latest — 1M ctx · $8/$40',
    'within an author the newest come first', anthropic);
  check(((pk.groups.find(g => g.label === 'OpenRouter · google') || {}).options || []).includes('Gemma 4 31B (free) — 262K ctx · free'), 'a free model says free', pk.groups);
  check(pk.filter && /^\d+ models$/.test(pk.count || ''), 'the long list gets a filter box', pk);
  // Show the list open for the screenshot (a native dropdown isn't captured).
  await ev(`(() => { const m = document.querySelector('#agent-model'); m.size = 16; m.scrollIntoView({ block: 'center' }); })()`);
  await settle();
  await shot('desktop-agent-models');
  await press('#agent-model-filter');
  await send('Input.insertText', { text: 'claude latest' });
  await settle();
  pk = await picker();
  const shown = pk.groups.flatMap(g => g.options);
  check(shown.length === 1 && shown[0].startsWith('Claude Fable Latest') && /^1 of \d+ models$/.test(pk.count || ''), 'the filter matches words of the name', { shown, count: pk.count });
  await shot('desktop-agent-models-filtered');
  await ev(`(() => { const m = document.querySelector('#agent-model'); m.size = 0; })()`);

  // ---- the Image model picker (0096) ----------------------------------------
  console.log('desktop: the Image model picker lists OpenRouter image models by author with prices');
  // scripts/ui-test.sh serves a fake OpenRouter catalogue (OPENROUTER_URL):
  // 17 models that make images, and two text models.
  await go('/agents/new');
  check(await waitFor(`!!document.querySelector('#agent-image-model')`), 'the new-agent form has an Image model select', null);
  const imgPicker = () => ev(`(() => {
    const m = document.querySelector('#agent-image-model');
    const groups = [...m.querySelectorAll('optgroup')].map(g => ({ label: g.label, options: [...g.querySelectorAll('option')].map(o => o.textContent) }));
    const f = document.querySelector('#agent-image-model-filter');
    return { value: m.value, first: m.options[0] && m.options[0].textContent, groups, values: [...m.options].map(o => o.value),
      label: (document.querySelector('label[for=agent-image-model]') || {}).textContent,
      filter: !!f && !f.closest('[hidden]'), count: (f && f.parentNode.querySelector('.model-filter-count') || {}).textContent };
  })()`);
  let ip = await imgPicker();
  check(ip.value === '' && ip.first === 'None' && /Image model/.test(ip.label || '') && /optional/.test(ip.label || ''), 'Image model is optional, None by default', ip);
  const ilabels = ip.groups.map(g => g.label);
  check(ilabels.includes('OpenRouter · google') && ilabels.includes('OpenRouter · openai') && ilabels.includes('OpenRouter · black-forest-labs'), 'image models are grouped by author', ilabels);
  check(!ip.values.some(v => v.includes('deepseek') || v.includes('claude-fable')), 'text models are not offered as image models', ip.values);
  const google = (ip.groups.find(g => g.label === 'OpenRouter · google') || {}).options || [];
  check(google[0] === 'Gemini 3.1 Flash Lite Image — $0.1/$0.4 · images $20/M tok' && google[1] === 'Gemini 3.1 Flash Image — $0.3/$2.5 · images $30/M tok',
    'each shows its name and prices, newest first', google);
  check(ip.filter && ip.count === '17 models', 'the list gets a filter box', ip);
  await ev(`(() => { const m = document.querySelector('#agent-image-model'); m.size = 12; m.scrollIntoView({ block: 'center' }); })()`);
  await settle();
  await shot('desktop-agent-image-models');
  await press('#agent-image-model-filter');
  await send('Input.insertText', { text: 'flash lite' });
  await settle();
  ip = await imgPicker();
  const ishown = ip.groups.flatMap(g => g.options);
  check(ishown.length === 1 && ishown[0].startsWith('Gemini 3.1 Flash Lite Image') && ip.count === '1 of 17 models', 'the filter matches words of the name', { ishown, count: ip.count });
  await shot('desktop-agent-image-models-filtered');
  // Choose it and create the agent: the agent page shows it selected.
  const imgHandle = 'flyers' + stamp.slice(-5);
  await ev(`(() => {
    const m = document.querySelector('#agent-image-model'); m.size = 0;
    m.value = 'openrouter/google/gemini-3.1-flash-lite-image'; m.dispatchEvent(new Event('change', { bubbles: true }));
    document.querySelector('#agent-name').value = 'Flyers';
    document.querySelector('#agent-handle').value = ${JSON.stringify(imgHandle)};
  })()`);
  await ev(`document.querySelector('[data-agent-form]').requestSubmit()`);
  check(await waitFor(`location.pathname === ${JSON.stringify('/agents/' + imgHandle)} && document.readyState === 'complete'`, 10000), 'the agent is created', await ev('location.pathname'));
  await waitFor(`!!document.querySelector('#agent-image-model')`);
  ip = await imgPicker();
  check(ip.value === 'openrouter/google/gemini-3.1-flash-lite-image', 'its page shows the image model selected', ip.value);
  const saved = await ev(`fetch('/api/v1/agents/${imgHandle}').then(r => r.json()).then(j => j.agent.image_model)`);
  check(saved === 'openrouter/google/gemini-3.1-flash-lite-image', 'the API has the image model', saved);

  // ---- avatars in an artifact (0090) ----------------------------------------
  console.log('desktop: an artifact with an avatar copied in by Agora shows the image');
  // The seed account sets its own avatar (a canvas drawn here), then
  // publishes a page whose avatars/me.png is an avatar entry: Agora copies
  // the bytes, and the sandboxed page loads them by their relative path.
  const avatarSet = await ev(`(async () => {
    const c = document.createElement('canvas'); c.width = c.height = 64;
    const g = c.getContext('2d'); g.fillStyle = '#c33'; g.fillRect(0, 0, 64, 64); g.fillStyle = '#fff'; g.fillRect(16, 16, 32, 32);
    const png = await new Promise(r => c.toBlob(r, 'image/png'));
    return (await fetch('/api/v1/me/avatar', { method: 'PUT', headers: { 'Content-Type': 'image/png' }, body: png })).status;
  })()`);
  check(avatarSet === 200, 'the account sets its own avatar', avatarSet);
  const avatarProbe = `
    const report = { origin: self.origin, text: 'script ran' };
    const img = document.getElementById('av');
    const done = new Promise(r => { if (img.complete) r(); else { img.onload = r; img.onerror = r; } })
      .then(() => { report.w = img.naturalWidth; report.h = img.naturalHeight; report.shown = img.getBoundingClientRect().width; });
    addEventListener('message', ev => { if (ev.data === 'report?') done.then(() => ev.source.postMessage({ artifactReport: report }, '*')); });`;
  const roster = await ev(`(async () => {
    const me = await (await fetch('/api/v1/me')).json();
    const r = await fetch('/api/v1/artifacts', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
      title: 'Hackers ${stamp}', files: [
        { path: 'index.html', content: ${JSON.stringify(`<!doctype html><h1>Hackers</h1><img id="av" src="avatars/me.png" alt="me" width="64" height="64"><script src="app.js"></script>`)} },
        { path: 'app.js', content: ${JSON.stringify(avatarProbe)} },
        { path: 'avatars/me.png', avatar: me.member.handle },
      ] }) });
    const j = await r.json();
    return { status: r.status, id: j.artifact && j.artifact.id, png: (j.files || []).filter(f => f.path === 'avatars/me.png').map(f => f.content_type + ' ' + f.size)[0] };
  })()`);
  check(roster && roster.status === 201 && /^image\/png [1-9]/.test(roster.png || ''), 'an artifact with an avatar entry publishes, the avatar copied as a PNG', roster);
  if (roster && roster.id) {
    await go('/a/' + roster.id);
    rep = await askFrame();
    check(rep && rep.text === 'script ran' && rep.origin === 'null', 'the roster page runs in its sandboxed frame', rep);
    check(rep && rep.w > 0 && rep.h > 0 && rep.shown > 0, 'the copied avatar renders in the frame', rep);
    await shot('desktop-artifact-avatar');
  }

  // ---- enable artifacts for all my agents (0090) -----------------------------
  console.log('desktop: the Agents page enables artifacts for agents made without them');
  const oldAgent = await ev(`fetch('/api/v1/agents', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: 'Old Agent', handle: 'old-${stamp}', runtime: 'claude', scopes: ['rooms:read', 'messages:write'] }) }).then(r => r.status)`);
  check(oldAgent === 201, 'an agent without artifact scopes is created', oldAgent);
  await go('/agents');
  check(await waitFor(`!!document.querySelector('[data-enable-artifacts] details.confirm summary')`), 'the Agents page offers to enable artifacts', null);
  await ev(`document.querySelector('[data-enable-artifacts] summary').scrollIntoView({ block: 'center' })`);
  await settle();
  await press('[data-enable-artifacts] summary');
  check(await waitFor(`!!document.querySelector('[data-enable-artifacts] details[open] button[type=submit]')`), 'it asks to confirm', null);
  await shot('desktop-enable-artifacts');
  await press('[data-enable-artifacts] details[open] button[type=submit]');
  check(await waitFor(`location.search.includes('done=artifacts') && document.body.textContent.includes('Artifacts enabled for 1 agent') && !document.querySelector('[data-enable-artifacts]')`, 10000),
    'enabling says so, and the offer is gone', await ev(`location.pathname + location.search`));
  const oldScopes = await ev(`fetch('/api/v1/agents/old-${stamp}').then(r => r.json()).then(j => j.agent.scopes.join(' '))`);
  check(/artifacts:read/.test(oldScopes || '') && /artifacts:write/.test(oldScopes || ''), 'the agent now has artifacts:read and artifacts:write', oldScopes);

  // ---- run usage (0097) -------------------------------------------------------
  console.log('desktop: a run\'s cost shows on its reply and on Agents → Activity');
  // A fake runner (a runner key of its own, as the Go tests do; the seed's
  // runner was removed above): claim the agent's run, post its reply with
  // the run token, finish it with usage.
  const costly = 'cost-' + stamp;
  const runnerKey = await ev(`fetch('/api/v1/keys', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ label: 'usage-runner-${stamp}', preset: 'runner' }) }).then(r => r.json()).then(j => j.secret)`);
  const made = await ev(`(async () => {
    const a = await fetch('/api/v1/agents', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: 'Costly Agent', handle: '${costly}', runtime: 'claude', scopes: ['rooms:read', 'messages:write'] }) });
    const m = await fetch('/api/v1/rooms/${QUIET.slug}/members', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ member: '${costly}' }) });
    const p = await fetch('/api/v1/rooms/${QUIET.slug}/messages', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ body: '@${costly} what does this cost?' }) });
    return [a.status, m.status, p.status].join(' ');
  })()`);
  check(made === '201 200 201', 'an agent is made, added to a room and mentioned', made);
  const runner = (method, path, body, key) => fetch(BASE + path, { method, headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + (key || runnerKey) },
    body: body && JSON.stringify(body) }).then(async r => ({ status: r.status, body: await r.json().catch(() => null) }));
  const hb = await runner('POST', '/api/v1/runner/heartbeat', { name: 'usage-box-' + stamp, hostname: 'usage-box.lan', version: 'kolo ui', runtimes: { claude: { version: '2' } } });
  check(hb.status === 200, 'a fake runner reports in', hb.status);
  let claimed = null, lastClaim = null;
  for (let i = 0; i < 8 && !claimed; i++) {
    const c = lastClaim = await runner('POST', '/api/v1/runner/claim', { wait: 0 });
    const run = c.body && c.body.run;
    if (!run) { await sleep(500); continue; }
    if (run.agent && run.agent.handle === costly) { claimed = run; break; }
    await runner('POST', `/api/v1/runner/runs/${run.id}/finish`, { status: 'failed', error: 'not this test\'s run' });
  }
  check(!!claimed, 'the fake runner claims the agent\'s run', claimed ? claimed.id : lastClaim);
  if (claimed) {
    const posted = await runner('POST', `/api/v1/rooms/${QUIET.slug}/messages`, { body: `About a fifth of a cent ${stamp}.` }, claimed.token);
    const replyId = posted.body && ((posted.body.message || {}).id || posted.body.id);
    const fin = await runner('POST', `/api/v1/runner/runs/${claimed.id}/finish`, { status: 'done', reply_message_id: replyId, usage: {
      runtime: 'claude', model: 'claude-haiku-5-5', input_tokens: 2, output_tokens: 4, reasoning_tokens: 0, cache_read_tokens: 11851, cache_write_tokens: 22197,
      cost_usd: 0.0046, cost_kind: 'api_equivalent', turns: 1, fresh: true, fresh_reason: 'no_session', prompt_chars: 8392, duration_ms: 4200 } });
    check(posted.status === 201 && fin.status === 200 && fin.body && fin.body.run && fin.body.run.usage && fin.body.run.usage.tokens === 34054,
      'the run posts its reply and finishes with its usage', { posted: posted.status, fin: fin.status, usage: fin.body && fin.body.run && fin.body.run.usage });
    await go('/agents/activity');
    const act = await ev(`(() => {
      const row = document.querySelector('[data-recent-runs] [data-run-cost]');
      const card = document.querySelector('[data-usage-card] [data-usage-total]');
      const b = row && row.getBoundingClientRect();
      return { text: row && row.textContent, title: row && row.title, visible: !!b && b.width > 0 && b.right <= innerWidth, total: card && card.textContent,
        agent: !!document.querySelector('[data-usage-card] [data-usage-agent="@${costly}"]') };
    })()`);
    check(act.text === '≈ $0.0046 API-equivalent · 34k tokens' && act.visible, 'Activity shows the run\'s cost', act);
    check(/claude-haiku-5-5/.test(act.title || '') && /cache read 11,851/.test(act.title || '') && /API-equivalent: a subscription run/.test(act.title || ''), 'hovering it gives the details', act.title);
    check(act.agent && /API-equivalent \$0\.0046/.test(act.total || ''), 'the usage card sums it by agent', act);
    await ev(`document.querySelector('[data-recent-runs]').scrollIntoView({ block: 'center' })`);
    await settle();
    await shot('desktop-activity-run-cost');
    await go(`/r/${QUIET.slug}`);
    const onReply = await ev(`(() => { const c = document.querySelector('#m-${replyId} [data-run-cost]'); return c && c.textContent; })()`);
    check(onReply === '≈ $0.0046 API-equivalent · 34k tokens', 'the owner sees the cost on the agent\'s reply', onReply);
  }

  // ---- watch and stop runs from the room (0101) ------------------------------
  console.log('desktop: live working row streams steps and can be stopped from the room');
  await go(`/r/${QUIET.slug}`);
  const trig0101 = await ev(`fetch('/api/v1/rooms/${QUIET.slug}/messages', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ body: '@${costly} inspect the web layer' }) }).then(r => r.status)`);
  check(trig0101 === 201, 'mention starts a run to watch and stop', trig0101);
  let liveRun = null;
  for (let i = 0; i < 8 && !liveRun; i++) {
    const c = await runner('POST', '/api/v1/runner/claim', { wait: 0 });
    const run = c.body && c.body.run;
    if (!run) { await sleep(300); continue; }
    if (run.agent && run.agent.handle === costly) { liveRun = run; break; }
    await runner('POST', `/api/v1/runner/runs/${run.id}/finish`, { status: 'failed', error: 'other run' });
  }
  check(!!liveRun, 'fake runner claims the watched run', liveRun && liveRun.id);
  if (liveRun) {
    const s1 = await runner('POST', `/api/v1/runner/runs/${liveRun.id}/steps`, {
      steps: [
        { text: 'Reading internal/web/web.go', tool: 'read' },
        { text: 'Running go test ./...', tool: 'bash' },
      ],
    });
    check(s1.status === 200 && s1.body && s1.body.ok && !s1.body.stop, 'runner streams steps to /steps', s1);
    const liveRow = await waitFor(`(() => {
      const row = document.querySelector('[data-status-entry][data-run-id="${liveRun.id}"]');
      if (!row) return null;
      const step = row.querySelector('[data-status-current-step]');
      const elapsed = row.querySelector('[data-status-elapsed]');
      const stop = row.querySelector('[data-status-stop="${liveRun.id}"]');
      if (!step || !elapsed || !stop) return null;
      return { state: row.getAttribute('data-status-state'), step: step.textContent, elapsed: elapsed.textContent, stopText: stop.textContent, text: row.textContent };
    })()`, 8000);
    check(!!liveRow && liveRow.state === 'running' && liveRow.step === 'Running go test ./...' && /\d+s/.test(liveRow.elapsed),
      'room shows live working row with elapsed time and current step', liveRow);
    // Expand the recent steps drawer.
    await press(`[data-run-id="${liveRun.id}"] [data-status-toggle]`);
    const expanded = await waitFor(`(() => {
      const items = [...document.querySelectorAll('[data-run-id="${liveRun.id}"] .status-step-item-text')].map(e => e.textContent);
      return items.length === 2 ? items : null;
    })()`, 4000);
    check(Array.isArray(expanded) && expanded[0] === 'Reading internal/web/web.go' && expanded[1] === 'Running go test ./...',
      'expanding the working row shows recent steps', expanded);
    await shot('desktop-run-working');
    // Click Stop from the room.
    await press(`[data-status-stop="${liveRun.id}"]`);
    const stoppedRow = await waitFor(`(() => {
      const row = document.querySelector('[data-status-entry][data-run-id="${liveRun.id}"]');
      if (!row || row.getAttribute('data-status-state') !== 'stopped') return null;
      return { text: row.textContent, hasStop: !!row.querySelector('[data-status-stop]') };
    })()`, 8000);
    check(!!stoppedRow && /was stopped by /.test(stoppedRow.text) && !stoppedRow.hasStop,
      'clicking Stop cancels the run and shows who stopped it', stoppedRow);
    const s2 = await runner('POST', `/api/v1/runner/runs/${liveRun.id}/steps`, {});
    check(s2.status === 200 && s2.body && s2.body.stop === true, 'next /steps poll tells the runner to stop promptly', s2);
    const finStop = await runner('POST', `/api/v1/runner/runs/${liveRun.id}/finish`, {
      status: 'cancelled',
      usage: { runtime: 'claude', model: 'claude-haiku-5-5', input_tokens: 410, output_tokens: 55, cost_usd: 0.0005, cost_kind: 'billed', turns: 1, tool_calls: 2 },
    });
    check(finStop.status === 200 && finStop.body && finStop.body.run && finStop.body.run.usage && finStop.body.run.usage.input_tokens === 410,
      'cancelled run still records its usage', finStop);
    // Reload the page: settled stopped entry and its steps still appear.
    await go(`/r/${QUIET.slug}`);
    const afterReload = await waitFor(`(() => {
      const row = document.querySelector('[data-status-entry][data-run-id="${liveRun.id}"]');
      return row ? { state: row.getAttribute('data-status-state'), text: row.textContent } : null;
    })()`, 8000);
    check(!!afterReload && afterReload.state === 'stopped' && /was stopped by /.test(afterReload.text),
      'reloading the room keeps the stopped status entry', afterReload);
    await shot('desktop-run-stopped');
  }

  // ---- watch an agent's terminal (0182) --------------------------------------
  console.log('desktop: the agent\'s owner sees Watch on a working run (a new tab, never embedded); another member does not');
  {
    const SHARE = seed.share_room;
    const watchURL = 'https://uibox.tail0182.ts.net:8443/#/t/kolo-' + costly + '/observer';
    const addW = await ev(`fetch('/api/v1/rooms/${SHARE.slug}/members', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ member: '${costly}' }) }).then(r => r.status)`);
    await go(`/r/${SHARE.slug}`);
    const trigW = await ev(`fetch('/api/v1/rooms/${SHARE.slug}/messages', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ body: '@${costly} work where I can watch' }) }).then(r => r.status)`);
    check(addW === 200 && trigW === 201, 'the agent joins the shared room and is mentioned there', { addW, trigW });
    let wRun = null;
    for (let i = 0; i < 8 && !wRun; i++) {
      const c = await runner('POST', '/api/v1/runner/claim', { wait: 0 });
      const run = c.body && c.body.run;
      if (!run) { await sleep(300); continue; }
      if (run.agent && run.agent.handle === costly) { wRun = run; break; }
      await runner('POST', `/api/v1/runner/runs/${run.id}/finish`, { status: 'failed', error: 'other run' });
    }
    check(!!wRun, 'fake runner claims the run to watch', wRun && wRun.id);
    if (wRun) {
      const badHb = await runner('POST', `/api/v1/runner/runs/${wRun.id}/heartbeat`, { watch_url: 'javascript:alert(1)' });
      check(badHb.status === 200 && badHb.body && badHb.body.watch_url_error, 'a javascript: watch link is refused without failing the heartbeat', badHb);
      const okHb = await runner('POST', `/api/v1/runner/runs/${wRun.id}/heartbeat`, { budget_seconds: 600, watch_url: watchURL });
      check(okHb.status === 200 && okHb.body && !okHb.body.watch_url_error, 'the runner sends the terminal\'s watch link with the run heartbeat', okHb);
      const watchSel = `[data-status-entry][data-run-id="${wRun.id}"] [data-status-watch]`;
      const w = await waitFor(`(() => {
        const a = document.querySelector(${JSON.stringify(watchSel)});
        if (!a) return null;
        const b = a.getBoundingClientRect();
        return { tag: a.tagName, text: a.textContent, href: a.getAttribute('href'), target: a.getAttribute('target'), rel: a.getAttribute('rel'),
          visible: b.width > 0 && b.height > 0 && b.right <= innerWidth, frames: [...document.querySelectorAll('iframe, frame, object, embed')].filter(f => (f.src || f.data || '').includes('tail0182')).length };
      })()`, 8000);
      check(!!w && w.tag === 'A' && w.text === 'Watch' && w.href === watchURL && w.target === '_blank' && w.rel === 'noopener noreferrer' && w.visible && w.frames === 0,
        'the owner sees Watch, a link to the terminal that opens in a new tab with noopener noreferrer, never embedded', w);
      await shot('desktop-run-watch');
      try {
        await asSeeded(seed.member);
        await go(`/r/${SHARE.slug}`);
        const mRow = await waitFor(`(() => {
          const row = document.querySelector('[data-status-entry][data-run-id="${wRun.id}"]');
          return row && row.getAttribute('data-status-state') === 'running' ? { watch: !!row.querySelector('[data-status-watch]'), text: row.textContent } : null;
        })()`, 8000);
        // A step after the member has the page open, so the live stream sends an upsert too.
        await runner('POST', `/api/v1/runner/runs/${wRun.id}/steps`, { steps: [{ text: 'Reading go.mod', tool: 'read' }] });
        await sleep(800);
        const mAfter = await ev(`(async () => {
          const api = await fetch('/api/v1/rooms/${SHARE.slug}/status').then(r => r.text());
          return { watch: !!document.querySelector('[data-status-watch]'), inPage: document.documentElement.outerHTML.includes('tail0182'),
            inAPI: api.includes('tail0182') || api.includes('watch_url') };
        })()`);
        check(!!mRow && !mRow.watch && !mAfter.watch && !mAfter.inPage && !mAfter.inAPI,
          `@${seed.member.handle}, another member, sees the agent working but no Watch link, and the URL is in neither the page nor the API`, { mRow, mAfter });
        await shot('desktop-run-watch-member');
      } finally {
        await asSeeded(seed);
      }
      await go(`/r/${SHARE.slug}`);
      check(!!(await waitFor(`!!document.querySelector(${JSON.stringify(watchSel)})`, 8000)), 'back as the owner, Watch is there after a reload', null);
      const finW = await runner('POST', `/api/v1/runner/runs/${wRun.id}/finish`, { status: 'done' });
      check(finW.status === 200 && !!(await waitFor(`!document.querySelector('[data-status-watch]') && !document.querySelector('[data-status-entry][data-run-id="${wRun.id}"]')`, 8000)),
        'when the run ends, Watch goes with its working row', finW.status);
    }
  }

  // ---- a dismissed failure stays dismissed (0159) ---------------------------
  console.log('desktop: a failed run\'s alert, dismissed, stays dismissed after a reload');
  const ALERTS = seed.alerts_room;
  const failedRow = `[data-agent-work] .status-entry.is-failed`;
  await go(`/r/${ALERTS.slug}`);
  check(await waitFor(`!!document.querySelector(${JSON.stringify(failedRow)})`, 8000), 'the room shows the failed run', await ev(`(document.querySelector('[data-agent-work]') || {}).outerHTML`));
  await press(`${failedRow} .status-dismiss`);
  check(await waitFor(`!document.querySelector(${JSON.stringify(failedRow)})`, 3000), 'Dismiss hides it', null);
  await go(`/r/${ALERTS.slug}`);
  await sleep(1500);
  check(!(await ev(`!!document.querySelector(${JSON.stringify(failedRow)})`)), 'after a reload it is still dismissed', null);
  // (0161) A room opens with its message box focused, ready to type.
  check(await waitFor(`document.activeElement && document.activeElement.id === 'composer-input'`, 3000), 'the room opens with the message box focused', await ev('document.activeElement && (document.activeElement.id || document.activeElement.tagName)'));

  // ---- floors and the room picker (0099, 0122) -----------------------------
  console.log('desktop: the room picker: floors are headings, the floor follows the room, Waiting elsewhere, Alt+arrows, Move to floor…, Basement, animations');
  // modifiers: Alt 1, Ctrl 2, Meta 4, Shift 8.
  const key = async (k, code, vk, text, modifiers = 0) => {
    await send('Input.dispatchKeyEvent', { type: 'keyDown', key: k, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk, modifiers, ...(text ? { text } : {}) });
    await send('Input.dispatchKeyEvent', { type: 'keyUp', key: k, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk, modifiers });
  };
  const apiDo = (method, path, body) => ev(`fetch(${JSON.stringify(path)}, { method: ${JSON.stringify(method)}, headers: { 'Content-Type': 'application/json' }${body ? `, body: ${JSON.stringify(JSON.stringify(body))}` : ''} })
    .then(r => r.text().then(t => ({ status: r.status, body: t ? JSON.parse(t) : null })))`);
  // The picker as the test reads it: open, focus, and each heading with its rooms.
  const pickerNow = `(() => { const b = document.querySelector('.jump-backdrop'); if (!b || b.hidden) return null;
    const sel = document.querySelector('#jump-list .jump-row.is-selected');
    return { focused: document.activeElement === document.querySelector('#jump-input'),
      selected: sel ? sel.textContent.replace(/\\s+/g, ' ').trim() : null, selectedIsRoom: !!sel && sel.getAttribute('role') === 'option' && !sel.classList.contains('jump-row-search'),
      options: [...document.querySelectorAll('#jump-list [role="option"]')].every(o => o.classList.contains('jump-row')),
      headingsSelectable: [...document.querySelectorAll('#jump-list .jump-section')].some(h => h.getAttribute('role') === 'option' || h.classList.contains('jump-row')),
      tabs: !!document.querySelector('.jump-tabs, [data-jump-tab]'),
      groups: [...document.querySelectorAll('#jump-list .jump-group')].map(g => ({ title: g.querySelector('.jump-section-name').textContent,
        here: !!g.querySelector('.jump-section .jump-here:not(.jump-section-count)'), match: g.querySelector('.jump-section').classList.contains('is-match'),
        mark: (g.querySelector('.jump-section mark') || {}).textContent || '',
        rooms: [...g.querySelectorAll('.jump-row')].map(r => r.textContent.replace(/\\s+/g, ' ').trim()) })) }; })()`;
  const sideNow = `(() => { const l = document.querySelector('#rooms-label');
    return { tag: l && l.tagName, text: l && l.textContent.trim(), opens: !!l && l.hasAttribute('data-jump-open'),
      rooms: [...document.querySelectorAll('#floor-rooms a.room-link')].map(a => a.getAttribute('data-slug')),
      elsewhere: [...document.querySelectorAll('.room-list-elsewhere a.room-link')].map(a => ({ slug: a.getAttribute('data-slug'), text: a.textContent.replace(/\\s+/g, ' ').trim() })),
      old: !!document.querySelector('[data-floors-open], .other-floors, .room-visiting, .floors-btn'),
      floorCookie: (document.cookie.match(/(?:^|; )agora_floor=([^;]*)/) || [])[1] || '' }; })()`;
  const meHandle = ((await apiDo('GET', '/api/v1/me')).body || { member: {} }).member.handle;
  const upName = `Upstairs ${stamp}`;
  const up = await apiDo('POST', '/api/v1/me/floors', { name: upName });
  const upId = up.body && up.body.floor && up.body.floor.id;
  check(up.status === 201 && !!upId, 'floors: a second floor through the API', up);
  check((await apiDo('PUT', `/api/v1/floors/${upId}/rooms/${SHARE.slug}`)).status === 200, `floors: #${SHARE.slug} moved onto it`, null);
  const groundId = (((await apiDo('GET', '/api/v1/me/floors')).body || {}).floors || []).find(f => f.ground).id;
  // In #BUSY (Ground floor) the sidebar shows Ground floor's rooms, under
  // its name: a link that opens the picker. No floors icon, no "Other
  // floors", no "visiting".
  await go(`/r/${BUSY.slug}`);
  let side = await ev(sideNow);
  check(side.tag === 'A' && side.text === 'Ground floor' && side.opens, 'floors: the floor\'s name above the rooms opens the room picker', side);
  check(side.rooms.includes(BUSY.slug) && side.rooms.includes(QUIET.slug) && !side.rooms.includes(SHARE.slug) && !side.old && side.floorCookie === groundId,
    'floors: the sidebar shows the room\'s floor (and remembers it), without the floors icon, "Other floors" or "visiting"', side);
  // Someone mentions you in #SHARE, on the other floor: live, it is listed
  // under "Waiting elsewhere", naming its floor.
  const mention = async text => {
    await asSeeded(seed.member);
    const res = await apiDo('POST', `/api/v1/rooms/${SHARE.slug}/messages`, { body: `@${meHandle} ${text}` });
    await asSeeded(seed);
    return res.status;
  };
  check(await mention(`picker ${stamp}`) === 201, `floors: @${seed.member.handle} mentions you in #${SHARE.slug}`, null);
  const waitingRow = `(() => { const a = document.querySelector('.room-list-elsewhere a.room-link[data-slug="${SHARE.slug}"]'); return a ? a.textContent.replace(/\\s+/g, ' ').trim() : null; })()`;
  let wr = await waitFor(waitingRow, 10000);
  check(!!wr && wr.includes(upName) && /@1/.test(wr), `floors: live, "Waiting elsewhere" lists #${SHARE.slug} with its floor and the mention`, wr || await ev(sideNow));
  if (!wr) await go(`/r/${BUSY.slug}`);
  await shot('desktop-waiting-elsewhere');
  // The floor's name opens the picker (keyboard: it takes focus, Enter):
  // Waiting first, naming the floor; then every floor as a heading, this
  // one first, "you're here"; only rooms can be chosen.
  await ev(`document.querySelector('#rooms-label').focus()`);
  check(await ev(`document.activeElement === document.querySelector('#rooms-label')`), 'picker: the floor\'s name takes keyboard focus', null);
  await key('Enter', 'Enter', 13, '\r');
  let pkr = await waitFor(pickerNow, 3000);
  check(!!pkr && pkr.focused, 'picker: Enter on the floor\'s name opens it, ready to type', pkr);
  const titles = pkr ? pkr.groups.map(g => g.title) : [];
  check(!!pkr && titles[0] === 'Waiting' && pkr.groups[0].rooms.some(t => t.includes(SHARE.name) && t.includes(upName)),
    'picker: Waiting comes first and names the room\'s floor', pkr && pkr.groups);
  check(!!pkr && titles[1] === 'Ground floor' && pkr.groups[1].here && titles.includes(upName) && pkr.groups.find(g => g.title === upName).rooms.some(t => t.includes(SHARE.name)),
    'picker: every floor is a heading with its rooms, this floor first and "you\'re here"', titles);
  check(!!pkr && pkr.options && !pkr.headingsSelectable && !pkr.tabs, 'picker: only rooms are options; no floors mode or tabs', pkr);
  check(!!pkr && pkr.selectedIsRoom && pkr.selected.includes(SHARE.name), 'picker: the first room waiting is selected', pkr && pkr.selected);
  for (let i = 0; i < 4; i++) {
    await key('ArrowDown', 'ArrowDown', 40);
    const p2 = await ev(pickerNow);
    if (!p2.selectedIsRoom) { check(false, 'picker: ↓ moves only between rooms', p2.selected); break; }
    if (i === 3) check(true, 'picker: ↓ moves only between rooms, past the headings');
  }
  await shot('desktop-picker');
  // Typing a floor's name lists its rooms under it, the name marked.
  await send('Input.insertText', { text: 'upstairs' });
  pkr = await waitFor(`(() => { const p = ${pickerNow}; return p && p.groups.length && p.groups[0].match ? p : null; })()`, 3000);
  check(!!pkr && pkr.groups[0].title === upName && pkr.groups[0].mark.toLowerCase() === 'upstairs' && pkr.groups[0].rooms.some(t => t.includes(SHARE.name)),
    'picker: typing a floor\'s name lists that floor\'s rooms', pkr && pkr.groups);
  await shot('desktop-picker-floor');
  // Enter opens the room; the sidebar moves to its floor.
  await key('Enter', 'Enter', 13, '\r');
  check(await atPath(`/r/${SHARE.slug}`), `picker: Enter opens #${SHARE.slug}`, await ev('location.pathname'));
  side = await ev(sideNow);
  check(side.text === upName && side.rooms.includes(SHARE.slug) && !side.rooms.includes(BUSY.slug) && side.floorCookie === upId && !side.old,
    'picker: opening a room on another floor moves the sidebar to that floor', side);
  check(await ev(`(document.querySelector('.room-floor') || {}).textContent === 'on ' + ${JSON.stringify(upName)}`), 'floors: the room\'s floor is named beside its title', await ev(`(document.querySelector('.room-floor') || {}).textContent`));
  // "/" opens the picker too; typing a room's name and Enter goes back to
  // Ground floor.
  await ev('document.activeElement && document.activeElement.blur()');
  await key('/', 'Slash', 191, '/');
  pkr = await waitFor(pickerNow, 3000);
  check(!!pkr && pkr.focused, 'picker: "/" opens it', pkr);
  await send('Input.insertText', { text: QUIET.name });
  await waitFor(`(() => { const p = ${pickerNow}; return p && p.selected && p.selected.includes(${JSON.stringify(QUIET.name)}); })()`, 3000);
  await key('Enter', 'Enter', 13, '\r');
  check(await atPath(`/r/${QUIET.slug}`), `picker: typing a room's name and Enter opens #${QUIET.slug}`, await ev('location.pathname'));
  side = await ev(sideNow);
  check(side.text === 'Ground floor' && side.floorCookie === groundId, 'picker: and the sidebar is back on Ground floor', side);
  // Alt+↓ / Alt+↑: the next and previous room on this floor.
  const neighbour = step => ev(`(() => { const l = [...document.querySelectorAll('#floor-rooms a.room-link')]; const i = l.findIndex(a => a.getAttribute('aria-current') === 'page');
    return l.length > 1 ? l[(i + ${step} + l.length) % l.length].getAttribute('href') : null; })()`);
  await ev('document.activeElement && document.activeElement.blur()');
  const nextHref = await neighbour(1);
  await key('ArrowDown', 'ArrowDown', 40, '', 1);
  check(!!nextHref && !!(await atPath(decodeURIComponent(nextHref))), 'keys: Alt+↓ opens the next room on the floor', { nextHref, at: await ev('location.pathname') });
  const prevHref = await neighbour(-1);
  await ev('document.activeElement && document.activeElement.blur()');
  await key('ArrowUp', 'ArrowUp', 38, '', 1);
  check(!!prevHref && !!(await atPath(decodeURIComponent(prevHref))), 'keys: Alt+↑ opens the previous one', { prevHref, at: await ev('location.pathname') });
  // A draft in the composer keeps Alt+↑/↓ for the caret.
  await press('form.composer textarea');
  await send('Input.insertText', { text: 'draft' });
  const here0 = await ev('location.pathname');
  await key('ArrowDown', 'ArrowDown', 40, '', 1);
  await sleep(600);
  check(await ev('location.pathname') === here0, 'keys: not while typing a draft', await ev('location.pathname'));
  await ev(`(() => { const t = document.querySelector('form.composer textarea'); t.value = ''; t.dispatchEvent(new Event('input', { bubbles: true })); t.blur(); })()`);
  // Alt+Shift+↓: the room waiting most, on any floor.
  check(await mention(`again ${stamp}`) === 201, `floors: another mention in #${SHARE.slug}`, null);
  await waitFor(waitingRow, 10000) || await go(here0);
  await ev('document.activeElement && document.activeElement.blur()');
  await key('ArrowDown', 'ArrowDown', 40, '', 1 | 8);
  check(await atPath(`/r/${SHARE.slug}`), `keys: Alt+Shift+↓ opens #${SHARE.slug}, waiting on another floor`, await ev('location.pathname'));
  // The sidebar's search box opens the picker; Escape closes it.
  await press('[data-side-search]');
  pkr = await waitFor(pickerNow, 3000);
  check(!!pkr && pkr.focused, 'picker: the sidebar\'s search box opens it', pkr);
  await key('Escape', 'Escape', 27);
  check(!!(await waitFor(`document.querySelector('.jump-backdrop').hidden`, 2000)), 'picker: Escape closes it', null);
  // Move to floor… in the room's own menu: #SHARE back to Ground floor.
  await press('details[data-room-menu] > summary');
  check(!!(await waitFor(`!!document.querySelector('details[data-room-menu][open] button[name="floor"][value="${groundId}"]')`, 3000)), 'floors: the room\'s menu offers Move to floor…', null);
  await shot('desktop-room-menu');
  await press(`details[data-room-menu] button[name="floor"][value="${groundId}"]`);
  check(!!(await waitFor(`location.pathname === '/r/${SHARE.slug}' && document.readyState === 'complete' && !document.querySelector('details[data-room-menu][open]')`, 8000)), 'floors: Move to floor… comes back to the room', await ev('location.pathname'));
  side = await ev(sideNow);
  check(side.text === 'Ground floor' && side.rooms.includes(SHARE.slug) && side.rooms.includes(BUSY.slug), `floors: #${SHARE.slug} is on Ground floor, and the sidebar with it`, side);
  // Delete a throwaway room: it drops to the Basement; Restore raises it back.
  const tmp = await apiDo('POST', '/api/v1/rooms', { name: `Old ${stamp}` });
  const tmpSlug = tmp.body && tmp.body.room && tmp.body.room.slug;
  await go(`/r/${tmpSlug}/settings`);
  await ev(`document.querySelector('#confirm-name').scrollIntoView({ block: 'center' })`);
  await press('#confirm-name');
  await send('Input.insertText', { text: tmpSlug });
  await waitFor(`!document.querySelector('[data-room-delete-form] [data-confirm-submit]').disabled`, 3000);
  await press('[data-room-delete-form] [data-confirm-submit]');
  check(!!(await waitFor(`!!document.querySelector('#s-danger') && !!document.querySelector('#s-danger').closest('.card.is-dropping')`, 1500)), 'floors: Delete room drops the room before it goes', null);
  check(await waitFor(`!location.pathname.endsWith('/settings')`, 8000), 'floors: the deletion went through', await ev('location.pathname'));
  await sleep(300); await settle();
  await go('/floors');
  check(await ev(`!document.querySelector('#f-choose') && !!document.querySelector('#basement')`), 'floors: the Floors page manages floors (no choosing one) and has the Basement', null);
  await ev(`document.querySelector('form[action="/floors/basement/${tmpSlug}/restore"]').scrollIntoView({ block: 'center' })`);
  await press(`form[action="/floors/basement/${tmpSlug}/restore"] button`);
  check(!!(await waitFor(`location.search.includes('restored=') && !!document.querySelector('[data-slug="${tmpSlug}"].is-raising')`, 3000)), 'floors: Restore raises the room back onto its floor', await ev('location.pathname + location.search'));
  // Remove an empty floor: it crumbles first.
  await sleep(600);
  const atticName = `Attic ${stamp}`;
  const attic = ((await apiDo('POST', '/api/v1/me/floors', { name: atticName })).body || {}).floor || {};
  await go('/floors');
  await ev(`document.querySelector('.floor-card[data-floor-id="${attic.id}"]').scrollIntoView({ block: 'center' })`);
  await press(`.floor-card[data-floor-id="${attic.id}"] details.confirm > summary`);
  await ev(`document.querySelector('form[action="/floors/${attic.id}/remove"] button').scrollIntoView({ block: 'center' })`);
  await press(`form[action="/floors/${attic.id}/remove"] button[type="submit"]`);
  check(!!(await waitFor(`!!document.querySelector('.floor-card[data-floor-id="${attic.id}"].is-crumbling')`, 1500)), 'floors: Remove floor crumbles the floor', null);
  check(await waitFor(`location.search.includes('done=floor')`, 8000), 'floors: the floor is removed', await ev('location.search'));
  // Each animation is under 600 ms; with reduced motion it is a plain fade.
  const anim = `['is-crumbling', 'is-dropping', 'is-raising'].map(c => { const e = document.createElement('div'); e.className = c; document.body.appendChild(e);
    const cs = getComputedStyle(e), r = { c, name: cs.animationName, ms: parseFloat(cs.animationDuration) * 1000 }; e.remove(); return r; })`;
  const motion = await ev(anim);
  check(motion.every(a => a.ms > 0 && a.ms < 600 && !/fade/.test(a.name)), 'floors: crumble, drop and raise each run under 600 ms', motion);
  await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-motion', value: 'reduce' }] });
  const reduced = await ev(anim);
  check(reduced.every(a => /^floors-fade-(in|out)$/.test(a.name) && a.ms > 0 && a.ms < 600), 'floors: with prefers-reduced-motion they are a plain fade', reduced);
  await send('Emulation.setEmulatedMedia', { features: [] });
  // Back to one floor for the checks that follow.
  check((await apiDo('DELETE', `/api/v1/floors/${upId}`)).status < 300, 'floors: the empty second floor removed', null);

  // ---- phone -------------------------------------------------------------
  console.log('phone: open a room from the menu, type and send');
  await send('Emulation.setDeviceMetricsOverride', { width: W, height: H, deviceScaleFactor: 3, mobile: true });
  await send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
  await send('Network.setUserAgentOverride', { userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1' });
  touch = true;
  await go('/');
  await press('[data-open-sidebar]');
  check(await waitFor(`(() => { const l = document.querySelector('a.room-link[href="/r/${QUIET.slug}"]'); if (!l) return false; const b = l.getBoundingClientRect(); return b.width > 0 && b.left >= 0 && b.right <= innerWidth; })()`), 'the Rooms menu opens', null);
  await shot('phone-menu');
  await press(`a.room-link[href="/r/${QUIET.slug}"]`);
  check(await atPath(`/r/${QUIET.slug}`), `the menu opens #${QUIET.slug}`, await ev('location.pathname'));
  r = await sendMessage(`phone hello ${stamp}`);
  check(r.shown, 'a typed message appears after Send', r);
  check(r.cleared, 'the composer is empty after sending', r);
  await ev('document.activeElement && document.activeElement.blur()');
  // The ☰ button's dot (0122): a mention waits in another room.
  check(await mention(`for the phone ${stamp}`) === 201, `phone: a mention waits in #${SHARE.slug}`, null);
  await go(`/r/${QUIET.slug}`);
  check(await ev(`!document.activeElement || document.activeElement.id !== 'composer-input'`), 'on a phone the message box is not focused, so the keyboard stays down (0161)', await ev('document.activeElement && (document.activeElement.id || document.activeElement.tagName)'));
  const dot = await ev(`(() => { const d = document.querySelector('.room-head [data-menu-dot]'); if (!d) return null; const r = d.getBoundingClientRect(); return { hidden: d.hidden, mention: d.classList.contains('is-mention'), w: r.width }; })()`);
  check(!!dot && !dot.hidden && dot.mention && dot.w > 0, 'phone: a dot on ☰ says a mention waits in another room', dot);
  // The room picker on a phone (0122): tapping the room's title opens it
  // as a tall sheet from the bottom, without the keyboard.
  // A short room name shows in full in the phone header (it was cut to "Ago…").
  const tn = await ev(`(() => { const n = document.querySelector('.room-head [data-room-name]'); return n ? { text: n.textContent, sw: n.scrollWidth, cw: n.clientWidth } : null; })()`);
  check(!!tn && tn.sw <= tn.cw + 1, 'phone: the room name in the header is not cut off', tn);
  await press('.room-head .room-title-link');
  const sheet = await waitFor(`(() => { const b = document.querySelector('.jump-backdrop'), j = document.querySelector('.jump'); if (!b || b.hidden) return null;
    const r = j.getBoundingClientRect();
    return { top: Math.round(r.top), bottom: Math.round(r.bottom), height: Math.round(r.height), focused: document.activeElement === document.querySelector('#jump-input'),
      rows: [...document.querySelectorAll('#jump-list .jump-row')].map(x => Math.round(x.getBoundingClientRect().height)),
      groups: [...document.querySelectorAll('#jump-list .jump-section-name')].map(h => h.textContent) }; })()`, 3000);
  check(!!sheet && sheet.bottom === H && sheet.top > 0 && sheet.height > H * 0.7, 'phone: the room\'s title opens the picker as a tall sheet from the bottom', sheet);
  check(!!sheet && !sheet.focused, 'phone: the picker opens without focusing the field (no keyboard)', sheet);
  check(!!sheet && sheet.rows.length > 0 && sheet.rows.every(h => h >= 44) && sheet.groups[0] === 'Waiting', 'phone: 44px rows, what waits first', sheet);
  await shot('phone-picker');
  // Tapping the field brings the keyboard; Cancel closes it.
  await press('#jump-input');
  check(!!(await waitFor(`document.activeElement === document.querySelector('#jump-input')`, 2000)), 'phone: tapping the field focuses it', null);
  await press('.jump-head .btn');
  check(!!(await waitFor(`document.querySelector('.jump-backdrop').hidden`, 2000)), 'phone: Cancel closes the picker', null);

  const url = `${BASE}/r/${encodeURIComponent(BUSY.slug)}`;
  await send('Page.navigate', { url });
  for (let i = 0; i < 50 && (await ev('document.readyState')) !== 'complete'; i++) await sleep(100);
  await sleep(500); await settle();

  console.log('phone room page, no keyboard');
  let g = await ev(geometry);
  check(g.input && g.composer, 'the room page has a composer', g);
  if (!g.input) throw new Error('no composer on ' + url + ' (signed out?)');
  check(g.innerWidth === W && g.innerHeight === H, `the window is ${W}x${H}`, [g.innerWidth, g.innerHeight]);
  check(g.scrollTop === 0 && g.scrollHeight <= H, 'the page itself does not scroll (0061)', g);
  check(g.scrollWidth <= W, 'nothing sticks out sideways', g.scrollWidth);
  check(g.shell && g.shell.height === H, 'the shell fills the window', g.shell);
  check(g.composer.bottom <= H && g.input.top >= 0, 'the composer is on screen', g.composer);
  check(g.last && g.last.bottom <= g.composer.top + 1, 'the newest message sits above the composer', { last: g.last, composer: g.composer, text: g.lastText });
  writeFileSync(join(SHOTS, 'phone-room.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));

  const visible = H - KEYBOARD;
  const ways = [
    ['keyboard opens (the layout keeps its height)', {}],
    ['keyboard opens (Safari also shrinks innerHeight)', { shrink: true }],
    ['keyboard opens (Safari pans the visible area instead of scrolling)', { pan: true }],
    ['keyboard opens (shrinks innerHeight and pans)', { shrink: true, pan: true }],
  ];
  for (const [title, o] of ways) {
    console.log(title);
    await ev(`(() => { const t = document.querySelector('form.composer textarea'); t.focus(); return true; })()`);
    // iOS Safari scrolls the page to bring the focused field into view
    // before the keyboard has finished opening; then the viewport resizes.
    await ev(`(() => { const se = document.scrollingElement || document.documentElement; se.scrollTop = 300; window.dispatchEvent(new Event('scroll')); window.__vvScroll(); return true; })()`);
    await ev(`window.__kb(${KEYBOARD}, ${JSON.stringify(o)})`); await settle();
    g = await ev(geometry);
    // What is on screen: the visible area's box, in layout coordinates.
    const top = o.pan ? KEYBOARD : 0, bottom = top + visible;
    check(g.focused === 'TEXTAREA', 'the composer has focus', g.focused);
    check(g.input.top >= top && g.input.bottom <= bottom + 1, 'the text being typed is on screen, not under the keyboard', { input: g.input, screen: [top, bottom] });
    check(g.composer.bottom <= bottom + 1, `the whole composer sits above the keyboard`, { composer: g.composer, screen: [top, bottom] });
    check(g.composer.bottom >= bottom - 80, 'the composer sits right above the keyboard, not floating higher', { composer: g.composer, screen: [top, bottom] });
    check(g.scrollTop === 0, 'the page itself is not scrolled', g.scrollTop);
    check(g.header && g.header.top >= top - 1, 'the room header is on screen', { header: g.header, screen: [top, bottom] });
    check(g.last && g.last.bottom <= g.composer.top + 1 && g.last.bottom > top, 'the newest message is still in view above the composer', { last: g.last, composer: g.composer });
    if (!o.shrink && !o.pan) writeFileSync(join(SHOTS, 'phone-keyboard.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));
    if (o.shrink && o.pan) break; // the last way stays open for the typing check
    await ev(`(() => { document.activeElement.blur(); window.__kb(0); return true; })()`); await settle();
  }

  console.log('typing a long message with the keyboard open');
  await send('Input.insertText', { text: Array.from({ length: 30 }, (_, i) => 'line ' + (i + 1)).join('\n') });
  await settle();
  g = await ev(geometry);
  check(g.composer.bottom <= KEYBOARD + visible + 1 && g.composer.top >= KEYBOARD, 'the grown composer still fits above the keyboard', g.composer);
  check(g.input.height <= Math.round(visible * 0.4) + 4, 'the text field grows to at most 40% of the visible height', g.input);
  await ev(`(() => { const t = document.querySelector('form.composer textarea'); t.value = ''; t.dispatchEvent(new Event('input', { bubbles: true })); return true; })()`);

  console.log('keyboard closes');
  await ev(`(() => { document.activeElement.blur(); window.__kb(0); return true; })()`); await settle();
  g = await ev(geometry);
  check(g.shell && g.shell.height === H, 'the shell fills the window again', g.shell);
  check(g.composer.bottom <= H && g.composer.bottom >= H - 120, 'the composer is back at the bottom', g.composer);
  check(g.scrollTop === 0, 'the page does not scroll', g.scrollTop);

  console.log('pinch zoom');
  await ev('window.__kb(0, { scale: 2 })'); await settle();
  g = await ev(geometry);
  check(g.shell && g.shell.height === H, 'zooming in does not shrink the shell', g.shell);
  await ev('window.__kb(0)'); await settle();

  // ---- phone: live working row + Stop (0101) ---------------------------------
  console.log('phone: live working row fits and Stop works with touch');
  await go(`/r/${QUIET.slug}`);
  await ev(`fetch('/api/v1/rooms/${QUIET.slug}/messages', { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ body: '@${costly} phone run check' }) }).then(r => r.status)`);
  let phoneRun = null;
  for (let i = 0; i < 8 && !phoneRun; i++) {
    const c = await runner('POST', '/api/v1/runner/claim', { wait: 0 });
    const run = c.body && c.body.run;
    if (!run) { await sleep(300); continue; }
    if (run.agent && run.agent.handle === costly) { phoneRun = run; break; }
    await runner('POST', `/api/v1/runner/runs/${run.id}/finish`, { status: 'failed', error: 'other run' });
  }
  if (phoneRun) {
    // The owner's Watch link (0182) sits beside Stop and must fit too.
    await runner('POST', `/api/v1/runner/runs/${phoneRun.id}/heartbeat`, { watch_url: 'https://uibox.tail0182.ts.net:8443/#/t/kolo-phone/observer' });
    await runner('POST', `/api/v1/runner/runs/${phoneRun.id}/steps`, {
      steps: [{ text: 'Reading web/static/css/agora.css', tool: 'read' }],
    });
    const pRow = await waitFor(`(() => {
      const row = document.querySelector('[data-status-entry][data-run-id="${phoneRun.id}"]');
      const stop = row && row.querySelector('[data-status-stop="${phoneRun.id}"]');
      const watch = row && row.querySelector('[data-status-watch]');
      if (!row || !stop || !watch) return null;
      const rb = row.getBoundingClientRect(), sb = stop.getBoundingClientRect(), wb = watch.getBoundingClientRect();
      return { ok: rb.right <= innerWidth + 1 && sb.right <= innerWidth + 1 && sb.height >= 28 && wb.left >= 0 && wb.right <= innerWidth + 1 && wb.height >= 28 && wb.right <= sb.left,
        scrollWidth: document.documentElement.scrollWidth };
    })()`, 8000);
    check(!!pRow && pRow.ok && pRow.scrollWidth <= W, 'phone: live working row, Watch and Stop fit on screen without horizontal overflow', pRow);
    await shot('phone-run-working');
    await press(`[data-status-stop="${phoneRun.id}"]`);
    const pStopped = await waitFor(`(() => {
      const row = document.querySelector('[data-status-entry][data-run-id="${phoneRun.id}"]');
      return row && row.getAttribute('data-status-state') === 'stopped';
    })()`, 8000);
    check(!!pStopped, 'phone: tapping Stop cancels the run', pStopped);
  } else {
    check(false, 'phone: fake runner claimed run', null);
  }

  // ---- phone: full-access warnings (0107) ------------------------------------
  console.log('phone: full-access warnings fit, and Only I can wake it works by touch');
  const riskFit = () => ev(`(() => {
    const ws = [...document.querySelectorAll('[data-risk-warning]')].filter(e => e.getBoundingClientRect().width > 0);
    const off = [];
    for (const w of ws) for (const el of [w, ...w.querySelectorAll('button')]) {
      const b = el.getBoundingClientRect();
      if (b.left < -0.5 || b.right > innerWidth + 0.5) off.push(el.textContent.trim().slice(0, 30));
    }
    return { n: ws.length, off, scrollWidth: document.documentElement.scrollWidth };
  })()`);
  await go(`/agents/${risky}`);
  let rf = await riskFit();
  check(rf.n === 2 && rf.off.length === 0 && rf.scrollWidth <= W, 'phone: the agent page\'s warnings and their buttons fit the screen', rf);
  await shot('phone-agent-warnings');
  await go('/agents?view=grid');
  rf = await riskFit();
  check(rf.n === 2 && rf.off.length === 0 && rf.scrollWidth <= W, 'phone: the agent card\'s warnings fit the screen', rf);
  await shot('phone-agents-grid-warnings');
  await go(`/agents/${risky}`);
  await press('[data-risk-warning="others_can_wake"] [data-risk-fix="owner_only"]');
  check(await waitFor(`location.search.includes('done=risk-fixed') && !document.querySelector('[data-risk-warning="others_can_wake"]') && !!document.querySelector('[data-risk-warning="small_model"]')`, 10000),
    'phone: Only I can wake it fixes the first warning, the model warning stays', await ev('location.href'));
  const pol = await ev(`fetch('/api/v1/agents/${risky}').then(r => r.json()).then(j => j.agent.mention_policy)`);
  check(pol === 'owner_only', 'phone: the agent now responds only to its owner', pol);
  await press('[data-risk-warning="small_model"] [data-risk-dismiss]');
  check(await waitFor(`location.search.includes('done=risk-dismissed') && !document.querySelector('[data-risk-warning]')`, 10000), 'phone: Dismiss hides the model warning', null);
  // ---- the starter room's Getting started card on a phone (0106) ------------
  // The seeded account signed up through Welcome, so it has a starter room;
  // its runner reported in, so the card is at step 2 with the button.
  console.log('phone: the starter room\'s Getting started card fits the screen');
  await go('/r/getting-started');
  const card = await waitFor(`(() => {
    const c = document.querySelector('[data-onboarding]');
    const input = document.querySelector('#composer-input');
    if (!c || !input) return null;
    const b = c.getBoundingClientRect(), ib = input.getBoundingClientRect();
    const btn = c.querySelector('form[action="/agents/new/setup"] button');
    const bb = btn && btn.getBoundingClientRect();
    return { left: b.left, right: b.right, height: Math.round(b.height), scrollWidth: document.documentElement.scrollWidth,
      button: !!bb && bb.right <= innerWidth + 1 && bb.height >= 28, done: c.querySelector('.onboard-head .hint').textContent,
      composer: ib.bottom <= innerHeight + 1 && ib.top > b.bottom };
  })()`, 4000);
  check(!!card && card.left >= 0 && card.right <= W + 1 && card.scrollWidth <= W && card.height <= H * 0.5 && card.button && card.composer && card.done === '1 of 3 done',
    'phone: the Getting started card fits, with the setup agent button and the composer below it', card);
  await shot('phone-starter-room');

  // ---- the artifact viewer on a phone (0092) --------------------------------
  console.log('phone: the artifact fills the screen below its bar, signed in and signed out');
  await go(artPath);
  vg = await ev(viewerRects);
  check(vg.w === W && fills(vg, 0) && !vg.side, 'phone: the frame fills the screen below the bar (the sidebar is the menu)', vg);
  check(vg.bar && vg.bar.top === 0 && vg.bar.height <= 64, 'phone: the bar is slim, at the top', vg.bar);
  const offBar = await ev(`(() => { const a = [...document.querySelectorAll('[data-viewer-bar] > .icon-btn, .viewer-actions > a, .viewer-actions > details > summary')].filter(e => e.getBoundingClientRect().width > 0);
    return a.filter(e => { const b = e.getBoundingClientRect(); return b.left < -0.5 || b.right > innerWidth + 0.5; }).map(e => (e.getAttribute('aria-label') || e.className) + ' ' + Math.round(e.getBoundingClientRect().left) + '-' + Math.round(e.getBoundingClientRect().right)); })()`);
  check(Array.isArray(offBar) && offBar.length === 0, 'phone: every bar control is on screen', offBar);
  await shot('phone-artifact');
  await press('details[data-share] > summary');
  check(await waitFor(`(() => { const p = document.querySelector('details[data-share][open] .pop-panel'); if (!p) return false; const b = p.getBoundingClientRect(); return b.left >= 0 && b.right <= innerWidth && b.width > innerWidth - 40 && Math.abs(b.bottom - innerHeight) < 1 && b.top > 48; })()`, 3000),
    'phone: Share is a sheet from the bottom that fits the screen', null);
  const smallTargets = await ev(`[...document.querySelectorAll('.share-panel a, .share-panel button, .share-panel summary, .share-panel label.share-option, .share-panel label.check')].filter(e => { const b = e.getBoundingClientRect(); return b.width > 0 && b.height < 43.5; }).map(e => e.className + ' ' + e.textContent.trim() + ' ' + e.getBoundingClientRect().height)`);
  check(Array.isArray(smallTargets) && smallTargets.length === 0, 'phone: everything to press in the sheet is at least 44px tall', smallTargets);
  await shot('phone-artifact-share');
  await press('[data-share-close]');
  check(await waitFor(`!document.querySelector('details[data-share][open]')`, 2000), 'phone: the sheet closes with its button', null);
  check(await ev(`fetch('/api/v1/artifacts/${artId}', { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ public: true }) }).then(r => r.status)`) === 200, 'phone: made public again through the API', null);
  try {
    await send('Network.clearBrowserCookies');
    await go(artPath);
    vg = await ev(viewerRects);
    check(fills(vg, 0) && vg.frame.width === W && !(await ev(`!!document.querySelector('#sidebar')`)), 'phone, signed out: the frame fills the screen below the bar', vg);
    check(await ev(`!!document.querySelector('a[data-sign-in]') && !!document.querySelector('[data-artifact-unverified]')`), 'phone, signed out: Sign in and the unverified note', null);
    await shot('phone-artifact-public');
  } finally {
    for (const c of seed.cookies) await send('Network.setCookie', { name: c.name, value: c.value, url: BASE });
  }

  // ---- Teams and Floors rows on a phone (0194, 0195) -------------------------
  // A row without an avatar had its text squeezed to one character wide
  // beside the full-width side column.
  console.log('phone: team rows and the Floors page\'s team offer show their text on readable lines');
  const tm = await ev(`fetch('/api/v1/teams', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: 'Phone rows team', room: ${JSON.stringify(SHARE.slug)} }) }).then(r => r.status)`);
  check(tm === 201 || tm === 200, 'phone: made a team linked to a room', tm);
  const rowFit = (sel) => ev(`(() => {
    const rows = [...document.querySelectorAll(${JSON.stringify(sel)})].filter(e => e.getClientRects().length > 0);
    return { n: rows.length, widths: rows.map(e => Math.round(e.getBoundingClientRect().width)),
      tall: rows.map(e => Math.round(e.getBoundingClientRect().height)), scrollWidth: document.documentElement.scrollWidth };
  })()`);
  await go('/teams');
  let tr = await rowFit('.rows > li > .row-main');
  check(tr.n > 0 && tr.widths.every(w => w > W * 0.6) && tr.tall.every(h => h < 120) && tr.scrollWidth <= W, 'phone: each team row\'s text is most of the screen wide', tr);
  await shot('phone-teams');
  await go('/floors');
  tr = await rowFit('form[action="/floors"] .row-main');
  check(tr.n > 0 && tr.widths.every(w => w > W * 0.6) && tr.tall.every(h => h < 120) && tr.scrollWidth <= W, 'phone: the Floors page\'s Make a floor rows are readable', tr);
  tr = await rowFit('.floor-card .rows > li > .row-main');
  check(tr.widths.every(w => w > W * 0.4) && tr.scrollWidth <= W, 'phone: room rows on the Floors page keep their names readable', tr);
  await shot('phone-floors');
} catch (e) {
  failures++;
  console.log('  FAIL ' + (e && e.message || e));
}
if (pageErrors) console.log(`page errors: ${pageErrors} uncaught (${join(SHOTS, 'console.log')})`);
console.log(failures ? `FAILURES: ${failures}` : 'chromium: all checks passed');
console.log(`screenshots: ${SHOTS}`);
done(failures ? 1 : 0);
