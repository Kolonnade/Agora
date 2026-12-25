// Splits live audio into pieces of speech, by loudness alone. Time is counted in
// samples, never by a clock. It has no browser dependencies.

const defaults = {
  frame: 0.02, // seconds of sound that are judged together
  start: 3, // times the noise floor that begin speech
  end: 2, // times the noise floor below which sound is quiet again
  minStart: 0.008, minEnd: 0.005, // the same, in a room without noise
  pause: 0.6, // seconds of quiet that end a segment
  before: 0.3, // seconds kept from before the speech
  shortest: 0.25, // seconds of speech; less is a click
  longest: 30, // seconds; longer speech is cut
  look: 5, // the last seconds in which the quietest frame is the cut
  history: 5, // seconds in which the quietest tenth is the room's noise
  sudden: 0.06, // seconds; shorter sounds, such as a key, do not end a pause
  drop: 0.15, // part of the loudest speech below which sound is quiet again
};

export class Segmenter {
  // onSpeechStart(at) follows as soon as a sound counts as speech, and
  // onSegment({samples, start, end, more}) when a pause or a cut ends a piece;
  // more says that it was cut and the speech goes on.
  // onNoise() says that a sound which had begun was too short. Times are seconds
  // since the first sample.
  constructor(sampleRate, {onSpeechStart = () => {}, onSegment = () => {}, onNoise = () => {}, ...options} = {}) {
    Object.assign(this, defaults, options, {sampleRate, onSpeechStart, onSegment, onNoise});
    this.size = Math.max(1, Math.round(sampleRate * this.frame));
    this.floor = 0.003;
    this.levels = new Array(Math.round(this.history / this.frame)).fill(this.floor); // the latest
    this.time = 0; // samples in whole frames so far
    this.partial = new Float32Array(this.size); // a frame that is not full yet
    this.reset();
  }

  // Forgets the sound so far, but not the time and the room's noise.
  reset() {
    this.used = 0;
    this.frames = []; // {samples, level}, from before the speech until now
    this.loud = false;
    this.run = 0; // seconds of loud sound without a quiet frame
    this.peak = 0; // the loudest speech in this segment
    this.speech = 0; // seconds of loud sound in this segment
    this.quiet = 0; // seconds since then
    this.started = false; // onSpeechStart was called for this segment
  }

  get speaking() { return this.started; }

  // Whether there is a sound that is speech, or may turn out to be.
  get sounding() { return this.started || this.speech > 0; }

  push(block) {
    for (let at = 0; at < block.length;) {
      const n = Math.min(this.size - this.used, block.length - at);
      this.partial.set(block.subarray(at, at + n), this.used);
      this.used += n;
      at += n;
      if (this.used < this.size) return;
      this.used = 0;
      this.#frame(this.partial.slice());
    }
  }

  // Ends an open segment now, without waiting for quiet.
  flush() {
    if (this.used) {
      const rest = this.partial.slice(0, this.used);
      this.used = 0;
      this.#add(rest, rms(rest));
    }
    if (this.started) this.#cut(this.frames.length);
    this.#clear();
  }

  #add(samples, level) {
    this.frames.push({samples, level});
    this.time += samples.length;
  }

  #frame(samples) {
    const level = rms(samples), seconds = this.size / this.sampleRate;
    // Speech has gaps, and even in long speech some frames are as quiet as the
    // room. A fan or music has none, so it raises the floor after some seconds.
    this.levels.push(level);
    this.levels.shift();
    this.floor = this.levels.toSorted((a, b) => a - b)[Math.floor(this.levels.length / 10)];
    this.loud = level > (this.loud || this.started ?
      Math.max(this.minEnd, this.floor * this.end, this.started ? this.peak * this.drop : 0) :
      Math.max(this.minStart, this.floor * this.start));
    this.run = this.loud ? this.run + seconds : 0;
    this.#add(samples, level);
    if (this.loud) {
      if (!this.speech) this.quiet = 0; // the quiet from before does not count
      this.speech += seconds;
      this.peak = Math.max(this.peak, level);
      if (!this.started && this.speech >= this.shortest - 1e-9) {
        this.started = true;
        this.onSpeechStart((this.time - this.#length()) / this.sampleRate);
      }
    }
    if (this.run >= this.sudden - 1e-9) {
      this.quiet = 0;
    } else {
      this.quiet += seconds;
    }
    if (this.started) {
      if (this.quiet >= this.pause - 1e-9) {
        this.#cut(this.frames.length);
        this.#clear();
      } else if (this.#length() >= this.longest * this.sampleRate) {
        this.#cut(this.#quietest(), true);
      }
      return;
    }
    if (this.speech && this.quiet > this.before) { // a click
      this.speech = this.peak = 0;
      this.onNoise();
    }
    const keep = Math.round(this.before / this.frame);
    if (!this.speech && this.frames.length > keep) this.frames.splice(0, this.frames.length - keep);
  }

  #length() { return this.frames.reduce((n, f) => n + f.samples.length, 0); }

  // The number of frames up to the quietest of the last seconds. The search
  // leaves something on both sides.
  #quietest() {
    const from = Math.max(1, this.frames.length - Math.round(this.look / this.frame));
    let best = from;
    for (let i = from; i < this.frames.length - 1; i++) if (this.frames[i].level < this.frames[best].level) best = i;
    return best + 1;
  }

  // Hands out the first frames. The rest stays, so nothing is lost or repeated.
  #cut(count, more = false) {
    const frames = this.frames.splice(0, count);
    const rest = this.#length();
    const samples = new Float32Array(frames.reduce((n, f) => n + f.samples.length, 0));
    let at = 0;
    for (const f of frames) { samples.set(f.samples, at); at += f.samples.length; }
    const end = this.time - rest;
    this.onSegment({samples, start: (end - samples.length) / this.sampleRate, end: end / this.sampleRate, more});
  }

  // Waits for the next segment. The last quiet frames may be the time before it.
  #clear() {
    this.frames = [];
    this.speech = this.quiet = this.run = this.peak = 0;
    this.started = this.loud = false;
  }
}

function rms(samples) {
  let sum = 0;
  for (const s of samples) sum += s * s;
  return samples.length ? Math.sqrt(sum / samples.length) : 0;
}
