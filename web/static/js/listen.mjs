// Hands-free voice messages (0271): the words of someone who talks without
// pressing anything again. Earshot's modules find the pauses in the browser,
// and each piece of speech becomes text while the person goes on.
//
// agora.js calls window.agoraListen when it is there, and otherwise records a
// clip as it always has. This is a module because Earshot's are; it loads with
// the page, since a browser opens the microphone only right after a tap.
import { startCapture, supported } from '../earshot/capture.mjs';
import { TurnController } from '../earshot/controller.mjs';
import { encodeWAV } from '../earshot/wav.mjs';

const nobody = 20000; // ms of silence before the microphone turns itself off
const longest = 5 * 60 * 1000;

// listen turns the microphone on. Call it directly from a click.
//
//   url        where a piece of speech becomes text; asked for each piece
//   automatic  whether a pause ends it, and wait: how many ms more that takes
//   onStart()  the microphone is on
//   onStop()   it is off, and the last words are still being written
//   onWords(text, language)   more words
//   onEnd({ why, complete })  it is over, once. why: "pause", "asked", "cut"
//              (hidden page, silence, time), "microphone", "silent" when no
//              sound ever came, or an error's code. complete: every word
//              arrived.
//
// Returns { finish(), cancel() }.
function listen({ url, automatic, wait, onStart, onStop, onWords, onEnd }) {
  const gone = new AbortController();
  let mic = null, turn = null, blocks = 0, had = 0, language = '';
  let state = 'asking', why = 'pause';
  let limit = 0, quiet = 0;

  const end = (reason, complete) => {
    if (state === 'over') { return; }
    state = 'over';
    clearTimeout(limit);
    clearTimeout(quiet);
    document.removeEventListener('visibilitychange', hidden);
    gone.abort();
    if (mic) { mic.stop(); }
    if (turn) { turn.cancel(); }
    if (reason) { onEnd({ why: reason, complete }); }
  };
  // finish turns the microphone off. The last words are still written.
  const finish = (reason) => {
    if (state === 'asking') { end(reason, false); return; }
    if (state !== 'on') { return; }
    why = reason;
    state = 'writing';
    clearTimeout(limit);
    clearTimeout(quiet);
    mic.stop();
    onStop();
    turn.finish();
    if (!turn.open) { end(had ? why : 'no_speech', true); }
  };
  const hidden = () => { if (document.visibilityState !== 'visible') { finish('cut'); } };
  const listenFor = () => { clearTimeout(quiet); if (automatic) { quiet = setTimeout(finish, nobody, 'cut'); } };

  const write = async ({ samples }, { signal }) => {
    const fail = (code, retryAfter = 0) => Object.assign(new Error(code), { code, retryAfter });
    let res;
    try {
      res = await fetch(url(), { method: 'POST', credentials: 'same-origin', signal,
        headers: { 'Content-Type': 'audio/wav' }, body: encodeWAV([samples], mic.sampleRate) });
    } catch { throw fail('network'); }
    const said = await res.json().catch(() => null);
    if (res.ok && typeof said?.text === 'string') { language = said.language || language; return said.text; }
    const code = said?.error?.code;
    // Earshot's queue tries "busy" and "unavailable" again by itself.
    throw fail(code === 'voice_unavailable' || !code && res.status >= 502 ? 'unavailable' : code || 'refused',
      Number(res.headers.get('Retry-After')) || 0);
  };

  startCapture({
    signal: gone.signal,
    onBlock: (b) => { blocks++; if (state === 'on') { turn.push(b); } },
    onLost: () => { if (blocks) { finish('microphone'); } else { end('silent', false); } },
  }).then((m) => {
    mic = m;
    if (state === 'over') { m.stop(); return; }
    turn = new TurnController({
      sampleRate: m.sampleRate, automatic, wait: wait / 1000, transcribe: write,
      onSpeechStart: () => clearTimeout(quiet),
      onPartial: (text) => { const more = text.slice(had).trim(); had = text.length; if (more) { onWords(more, language); } },
      onTurn: (_, { incomplete }) => end(why, !incomplete),
      onEmpty: () => { if (state === 'on') { listenFor(); } else { end('no_speech', true); } },
      onError: (e) => end(e.code || 'unavailable', false),
    });
    state = 'on';
    limit = setTimeout(finish, longest, 'cut');
    listenFor();
    onStart();
    hidden();
  }, (e) => {
    if (state !== 'over') { end(e && e.name || 'unavailable', false); }
  });
  document.addEventListener('visibilitychange', hidden);

  return { finish: () => finish('asked'), cancel: () => end('', false) };
}

if (supported() && [].toSorted) { window.agoraListen = listen; }
