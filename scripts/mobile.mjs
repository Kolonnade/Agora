// Phone layout check (0072): drives headless Chromium over the DevTools
// protocol as an iPhone-sized touch screen and checks that the room page
// fits the window, and that the composer stays above an on-screen keyboard.
//
// Chromium has no on-screen keyboard, so the test stands in for one the way
// iOS Safari behaves: the window keeps its full height, visualViewport
// shrinks to the part above the keyboard, and Safari scrolls the page to
// bring the focused field into view. A fake visualViewport is installed
// before the page's scripts run.
//
// Run through scripts/mobile.py, which seeds an account and a room:
//   node scripts/mobile.mjs <chrome> <agora base URL> <cookies.json> <room slug>
// Node 22 or later (built-in WebSocket and fetch). No other dependencies.
import { spawn } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [CHROME, BASE, COOKIES, ROOM] = process.argv.slice(2);
if (!ROOM) { console.error('usage: mobile.mjs <chrome> <base URL> <cookies.json> <room slug>'); process.exit(2); }

const W = 390, H = 844, KEYBOARD = 336; // iPhone 15-sized window and keyboard
const port = 9300 + Math.floor(Math.random() * 600);
const profile = mkdtempSync(join(tmpdir(), 'agora-mobile-'));
const chrome = spawn(CHROME, ['--headless', '--disable-gpu', `--remote-debugging-port=${port}`,
  `--user-data-dir=${profile}`, `--window-size=${W},${H}`, 'about:blank'], { stdio: 'ignore' });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const done = code => { try { chrome.kill(); } catch {} setTimeout(() => { try { rmSync(profile, { recursive: true, force: true }); } catch {} process.exit(code); }, 300); };

let ws, seq = 0;
const pending = new Map();
let failures = 0;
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
  ws.onmessage = m => { const j = JSON.parse(m.data); const p = j.id && pending.get(j.id); if (p) { pending.delete(j.id); p.res(j); } };
  await send('Page.enable'); await send('Runtime.enable'); await send('Network.enable');
  await send('Emulation.setDeviceMetricsOverride', { width: W, height: H, deviceScaleFactor: 3, mobile: true });
  await send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
  await send('Network.setUserAgentOverride', { userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1' });
  await send('Page.addScriptToEvaluateOnNewDocument', { source: fakeViewport });
  for (const c of JSON.parse(readFileSync(COOKIES, 'utf8'))) await send('Network.setCookie', { name: c.name, value: c.value, url: BASE });

  const url = `${BASE}/r/${encodeURIComponent(ROOM)}`;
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
  writeFileSync(join(tmpdir(), 'agora-mobile-1.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));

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
    if (!o.shrink && !o.pan) writeFileSync(join(tmpdir(), 'agora-mobile-2.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));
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
} catch (e) {
  failures++;
  console.log('  FAIL ' + (e && e.message || e));
}
console.log(failures ? `FAILURES: ${failures}` : 'phone layout: all checks passed');
console.log(`screenshots: ${join(tmpdir(), 'agora-mobile-1.png')}, ${join(tmpdir(), 'agora-mobile-2.png')}`);
done(failures ? 1 : 0);
