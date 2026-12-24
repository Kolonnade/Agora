// An Agora that sends no email (0207), end to end in headless Chromium with
// virtual passkeys: `agora setup-link` makes the admin, an invite brings in
// the next person, and a recovery link lets them back in on a new device.
//
// Run through scripts/ui-test.sh, which starts the server:
//   node scripts/ui/nomail.mjs <chrome> <base URL> <agora binary> <env file> <screenshot dir>
import { execFileSync, spawn } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [CHROME, BASE, AGORA, ENV, SHOTS] = process.argv.slice(2);
if (!SHOTS) { console.error('usage: nomail.mjs <chrome> <base URL> <agora> <env file> <screenshot dir>'); process.exit(2); }
mkdirSync(SHOTS, { recursive: true });
const port = 9300 + Math.floor(Math.random() * 600);
const profile = mkdtempSync(join(tmpdir(), 'agora-nomail-'));
const chrome = spawn(CHROME, ['--headless', '--use-mock-keychain', '--password-store=basic', '--disable-gpu', `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`, '--window-size=390,844', 'about:blank'], { stdio: 'ignore' });
const sleep = ms => new Promise(r => setTimeout(r, ms));
const done = code => { try { chrome.kill(); } catch {} setTimeout(() => { try { rmSync(profile, { recursive: true, force: true }); } catch {} process.exit(code); }, 300); };

let ws, seq = 0, failures = 0, auth = null;
const pending = new Map(), errors = [];
const check = (ok, what, got) => { if (!ok) failures++; console.log((ok ? '  ok   ' : '  FAIL ') + what + (!ok && got !== undefined ? '  → ' + JSON.stringify(got) : '')); };
const send = (method, params = {}) => new Promise((res, rej) => { const i = ++seq; pending.set(i, { res, rej }); ws.send(JSON.stringify({ id: i, method, params })); });
const ev = async expr => { const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true }); return r.result?.result?.value; };
const waitFor = async (expr, ms = 10000) => { const end = Date.now() + ms; while (Date.now() < end) { try { const v = await ev(expr); if (v) return v; } catch {} await sleep(100); } return null; };
const shot = async name => writeFileSync(join(SHOTS, name + '.png'), Buffer.from((await send('Page.captureScreenshot', { format: 'png' })).result.data, 'base64'));
const where = () => ev(`location.pathname + ' · ' + document.body.innerText.slice(0, 300)`);
const go = async url => { await send('Page.navigate', { url }); await sleep(200); await waitFor(`document.readyState === 'complete'`); };
const visible = sel => `(() => { const e = document.querySelector(${JSON.stringify(sel)}); return !!e && e.getBoundingClientRect().height > 0; })()`;
const press = async sel => {
  if (!await waitFor(visible(sel))) throw new Error(`nothing visible to press: ${sel} at ${await where()}`);
  const at = await ev(`(() => { const e = document.querySelector(${JSON.stringify(sel)}); e.scrollIntoView({ block: 'center' }); const b = e.getBoundingClientRect(); return { x: b.left + b.width / 2, y: b.top + b.height / 2 }; })()`);
  for (const type of ['mousePressed', 'mouseReleased']) await send('Input.dispatchMouseEvent', { type, x: at.x, y: at.y, button: 'left', clickCount: 1 });
};
const type = async (sel, text) => { await press(sel); await send('Input.insertText', { text }); };
// person starts a new device: no cookies, and its own empty set of passkeys.
const person = async () => {
  await go('about:blank');
  await send('Network.clearBrowserCookies');
  if (auth) await send('WebAuthn.removeVirtualAuthenticator', { authenticatorId: auth });
  auth = (await send('WebAuthn.addVirtualAuthenticator', { options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true } })).result.authenticatorId;
};
const link = (...args) => execFileSync(AGORA, ['setup-link', '-env', ENV, ...args], { encoding: 'utf8' }).match(/https?:\/\/\S+\/setup\/\S+/)[0];
const api = (method, path, body) => ev(`fetch(${JSON.stringify(path)}, { method: ${JSON.stringify(method)}, headers: { 'Content-Type': 'application/json' }, body: ${body ? JSON.stringify(JSON.stringify(body)) : 'undefined'} }).then(r => r.json())`);
const passkeys = async () => (await send('WebAuthn.getCredentials', { authenticatorId: auth })).result.credentials.length;

// welcome fills in the page a new person sees once; a name is required.
const welcome = async () => {
  await type('form[action="/welcome"] input[name=name]', 'Test Person');
  await press('form[action="/welcome"] button[type=submit]');
  check(await waitFor(`location.pathname !== '/welcome'`), 'the welcome page takes a name', await where());
};

const main = async () => {
  let targets;
  for (let i = 0; i < 50 && !targets; i++) { try { targets = await (await fetch(`http://127.0.0.1:${port}/json`)).json(); } catch { await sleep(100); } }
  ws = new WebSocket(targets.find(t => t.type === 'page').webSocketDebuggerUrl);
  await new Promise(r => { ws.onopen = r; });
  ws.onmessage = m => {
    const d = JSON.parse(m.data);
    if (d.id) { pending.get(d.id)?.res(d); pending.delete(d.id); }
    if (d.method === 'Runtime.exceptionThrown') errors.push(d.params.exceptionDetails.exception?.description || d.params.exceptionDetails.text);
  };
  for (const d of ['Page', 'Runtime', 'Network', 'WebAuthn']) await send(d + '.enable');

  console.log('the first account');
  await person();
  await go(BASE + '/');
  check(await waitFor(`document.body.innerText.includes('agora setup-link')`), 'the landing page names the command', await where());
  check(!await ev(`!!document.querySelector('a[href*="prompt=create"]')`), 'and offers no Create account button');
  const setup = link();
  await go(setup);
  await shot('setup');
  await type('#setup-email', 'owner@example.test');
  await press('form button[type=submit]');
  check(await waitFor(visible('#approvedPasskey')), 'the link leads to creating a passkey, with no code', await where());
  check(!await ev(visible('#passkey')), 'and nothing else is on that page');
  await shot('create-passkey');
  await press('#approvedPasskey');
  check(await waitFor(`location.pathname === '/welcome'`), 'the passkey signs in to Agora', await where());
  check(await passkeys() === 1, 'one passkey was made');
  await welcome();
  const me = await api('GET', '/api/v1/me');
  check(me?.is_admin === true || me?.member?.is_admin === true, 'the first account is the admin', me);

  console.log('signing in again');
  await send('Network.clearBrowserCookies');
  await go(BASE + '/auth/login');
  check(!await ev(`!!document.querySelector('#showEmail')`), 'no emailed code is offered', await where());
  await shot('sign-in');
  await press('#usePasskey');
  check(await waitFor(`location.origin === ${JSON.stringify(BASE)} && !location.pathname.startsWith('/id')`), 'the passkey works', await where());
  const inv = await api('POST', '/api/v1/signup-invites', {});
  check(!!inv?.url, 'the admin makes an invite', inv);

  console.log('an invited person');
  await person();
  await go(inv.url);
  check(await waitFor(`document.body.innerText.includes('Nothing is sent to it')`), 'the invite page says no mail is sent', await where());
  await type('#join-email', 'bo@example.test');
  await press('form button[type=submit]');
  await press('#approvedPassword');
  await waitFor(visible('#setPasswordStep'));
  await press('#backToChoice');
  check(await waitFor(visible('#approvedPasskey')), 'back from the password step', await where());
  await press('#approvedPasskey');
  check(await waitFor(`location.pathname === '/welcome'`), 'they are in', await where());
  await welcome();

  console.log('a lost device');
  await person();
  await go(link('-recover', '@bo'));
  await shot('recover');
  await press('form button[type=submit]');
  check(await waitFor(`document.body.innerText.includes('Get back into')`) && await waitFor(visible('#approvedPasskey')), 'the recovery link leads to a new passkey', await where());
  await press('#approvedPasskey');
  check(await waitFor(`location.origin === ${JSON.stringify(BASE)} && !location.pathname.startsWith('/id')`), 'and signs in', await where());
  const back = await api('GET', '/api/v1/me');
  check((back?.handle ?? back?.member?.handle) === 'bo', 'as the same member', back);

  // Signing out leaves nothing in the browser (0251). The browser's push
  // subscription is stood in for.
  console.log('signing out');
  await go(BASE + '/settings/profile');
  check(await waitFor(`location.pathname === '/settings/profile' && document.readyState === 'complete' && !!window.agoraPush && !!document.querySelector('form[action="/auth/logout"] button')`), 'the sign-out button is there', await where());
  await ev(`(() => {
    localStorage.setItem('agora.draft.me.room.', JSON.stringify({ text: 'unsent', at: Date.now() }));
    const note = s => localStorage.setItem('ui.did', (localStorage.getItem('ui.did') || '') + s + ' ');
    window.agoraPush = { support: () => ({ ok: true }), closeShown: () => {}, unsubscribe: async () => { note('unsubscribed'); return 'https://push.example/x'; } };
    const f = window.fetch;
    window.fetch = (u, o) => { if (o && o.method === 'DELETE') note(String(u)); return f(u, o); };
    const send = XMLHttpRequest.prototype.open;
    XMLHttpRequest.prototype.open = function (m, u) { if (m === 'DELETE') note(String(u)); return send.apply(this, arguments); };
    return true;
  })()`);
  await ev(`document.querySelector('form[action="/auth/logout"] button').click()`);
  check(await waitFor(`!document.querySelector('form[action="/auth/logout"]')`), 'signing out works', await where());
  const gone = await api('GET', '/api/v1/me');
  check(!!gone?.error, 'and ends the session', gone);
  check(await ev(`!Object.keys(localStorage).some(k => k.startsWith('agora.draft.'))`), 'no draft stays behind');
  const did = await ev(`localStorage.getItem('ui.did')`);
  check(/^unsubscribed .*push\/subscriptions\?endpoint=https%3A%2F%2Fpush\.example%2Fx/.test(did || ''), 'notifications are off, here and on the server', did);

  check(errors.length === 0, 'no page errors', errors);
  console.log(failures ? `nomail: ${failures} FAILED` : 'nomail: all checks passed');
  done(failures ? 1 : 0);
};
main().catch(async e => { console.error('  FAIL', e.message); try { await shot('failure'); } catch {} done(1); });
