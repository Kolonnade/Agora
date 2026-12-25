// Put in front of web/static/js/listen.mjs for the iPhone Safari test only
// (scripts/ui-test.sh, 0271): the VM has no microphone, so on an iPhone
// getUserMedia gives a made-up voice, tones that come and go like syllables.
// Everything after it is the real thing: Safari's audio, Earshot's modules.
if (/iPhone/.test(navigator.userAgent) && navigator.mediaDevices) {
  // On the prototype: Safari can drop navigator.mediaDevices, and what was set
  // on it, between two uses.
  MediaDevices.prototype.getUserMedia = async () => {
    const ctx = new AudioContext(), rate = ctx.sampleRate;
    const sound = ctx.createBuffer(1, rate * 12, rate), d = sound.getChannelData(0);
    let phase = 0;
    for (let i = 0; i < d.length; i++) {
      const t = i / rate - 0.8;
      let v = (Math.random() - 0.5) * 0.002;
      if (t > 0 && t < 1.6) {
        const loud = Math.sqrt(Math.max(0, Math.sin(2 * Math.PI * 3 * t)));
        phase += 2 * Math.PI * (140 + 30 * Math.sin(2 * Math.PI * 1.3 * t)) / rate;
        for (let h = 1; h < 9; h++) v += loud * Math.sin(phase * h) * 0.1 / h;
      }
      d[i] = v;
    }
    const src = ctx.createBufferSource(), out = ctx.createMediaStreamDestination();
    src.buffer = sound;
    src.connect(out);
    await ctx.resume();
    src.start();
    return out.stream;
  };
}
