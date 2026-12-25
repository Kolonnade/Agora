// Transcribes pieces of speech one at a time, in order. It has no browser
// dependencies, and never logs or stores audio or text.

const temporary = ["busy", "unavailable", "network"];

export class TranscriptionQueue {
  // transcribe(segment, {signal}) gives a promise of the text. An error may have
  // a code from Earshot's contract, or "network" if there was no answer, and
  // retryAfter in seconds. onText(text, segment) follows in order;
  // the text is empty if there was no speech. onError(error, segment) means that
  // the queue waits for retry() or skip(). onFull(full) says when limit seconds
  // of audio wait: add() then refuses more.
  constructor({transcribe, onText = () => {}, onError = () => {}, onFull = () => {}, attempts = 4, wait = 0.5, limit = 300,
    setTimer = (fn, ms) => setTimeout(fn, ms), clearTimer = (id) => clearTimeout(id)}) {
    Object.assign(this, {transcribe, onText, onError, onFull, attempts, wait, limit, setTimer, clearTimer});
    this.items = [];
    this.failed = null; // the error that the first item waits with
    this.full = false;
    this.running = null; // {abort} of the request under way
    this.timer = null;
  }

  // The pieces without a text so far.
  get pending() { return this.items.length; }

  // Returns false if there is no room.
  add(segment) {
    const waiting = this.items.reduce((n, s) => n + seconds(s), 0);
    if (this.items.length && waiting + seconds(segment) > this.limit) {
      this.#setFull(true);
      return false;
    }
    this.items.push(segment);
    this.#next();
    return true;
  }

  // Tries a piece that failed for good again, or goes on without it.
  retry() {
    if (!this.failed) return;
    this.failed = null;
    this.#next();
  }

  skip() {
    if (!this.failed) return;
    this.failed = null;
    this.#done("");
  }

  // Forgets everything. A late answer is ignored.
  cancel() {
    this.running?.abort();
    this.clearTimer(this.timer);
    Object.assign(this, {items: [], failed: null, running: null, timer: null});
    this.#setFull(false);
  }

  // Forgets the pieces for which unwanted(segment) is true.
  drop(unwanted) {
    const [first] = this.items;
    this.items = this.items.filter((segment) => !unwanted(segment));
    if (first !== this.items[0]) { // it was being tried, or had failed
      this.running?.abort();
      this.clearTimer(this.timer);
      this.failed = this.running = this.timer = null;
    }
    if (!this.items.length) this.#setFull(false);
    this.#next();
  }

  #setFull(full) {
    if (this.full === full) return;
    this.full = full;
    this.onFull(full);
  }

  #next() {
    if (this.running || this.timer !== null || this.failed || !this.items.length) return;
    this.#try(1);
  }

  async #try(attempt) {
    this.timer = null;
    const segment = this.items[0];
    const mine = this.running = new AbortController();
    let text = "", error = null;
    try {
      text = (await this.transcribe(segment, {signal: mine.signal})).trim();
    } catch (e) {
      error = e ?? new Error("the transcription failed");
    }
    if (this.running !== mine) return; // cancelled
    this.running = null;
    if (!error || error.code === "no_speech") return this.#done(text);
    if (temporary.includes(error.code) && attempt < this.attempts) {
      const after = Math.max(this.wait * 2 ** (attempt - 1), error.retryAfter || 0);
      this.timer = this.setTimer(() => this.#try(attempt + 1), after * 1000);
      return;
    }
    this.failed = error;
    this.onError(error, segment);
  }

  #done(text) {
    const segment = this.items.shift();
    this.#setFull(false);
    this.onText(text, segment);
    this.#next();
  }
}

const seconds = (segment) => segment.end - segment.start;
