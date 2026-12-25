// Captures raw microphone samples for live listening.

const silentChecks = 3; // seconds without a sample before the microphone counts as lost

// Resolves to {sampleRate, stop} once the microphone is open, and calls
// onBlock with mono samples until stop(). onLost is called if the microphone
// ends by itself; stop() is not needed then.
//
// Call it directly from a click, or the browser may keep the audio suspended.
// Aborting the signal stops it at any time, also while permission is pending.
export async function startCapture({onBlock, onLost = () => {}, signal,
  worklet = new URL("capture-worklet.js", import.meta.url)}) {
  signal?.throwIfAborted();
  if (!supported()) throw new DOMException("No live audio in this browser", "NotSupportedError");

  const context = new AudioContext();
  let stream, node, watch;
  let stopped = false;
  const stop = () => {
    if (stopped) return;
    stopped = true;
    clearInterval(watch);
    signal?.removeEventListener("abort", stop);
    if (node) node.port.onmessage = null;
    stream?.getTracks().forEach((track) => {
      track.onended = null;
      track.stop();
    });
    context.close().catch(() => {});
  };
  signal?.addEventListener("abort", stop);

  try {
    const resumed = context.resume(); // while the click still counts
    resumed.catch(() => {}); // closing rejects it; the await below reports the rest
    // Asking for the microphone comes first, so nothing delays the question.
    stream = await navigator.mediaDevices.getUserMedia({
      audio: {echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1},
    });
    if (stopped) stream.getTracks().forEach((track) => track.stop());
    signal?.throwIfAborted();
    await context.audioWorklet.addModule(worklet);
    signal?.throwIfAborted();
    await resumed;
    signal?.throwIfAborted();

    const lost = () => {
      stop();
      onLost();
    };
    // Not every browser says that a microphone is gone. Samples come all the
    // time, also in silence, so their absence says it too. Counting checks
    // leaves out the time that the computer slept.
    let checks = 0;
    node = new AudioWorkletNode(context, "capture",
      {numberOfOutputs: 0, channelCount: 1, channelCountMode: "explicit"});
    node.port.onmessage = ({data}) => {
      checks = 0;
      onBlock(data);
    };
    context.createMediaStreamSource(stream).connect(node);
    stream.getAudioTracks()[0].onended = lost;
    watch = setInterval(() => { if (++checks > silentChecks) lost(); }, 1000);
    return {sampleRate: context.sampleRate, stop};
  } catch (error) {
    stop();
    signal?.throwIfAborted(); // rather than an error that stopping caused
    throw error;
  }
}

export function supported() {
  return globalThis.isSecureContext === true &&
    typeof navigator.mediaDevices?.getUserMedia === "function" &&
    typeof globalThis.AudioWorkletNode === "function";
}

// Says what a person can do about an error from startCapture.
export function captureProblem(error) {
  switch (error?.name) {
    case "NotAllowedError":
      return "Microphone access was blocked. Allow it in your browser’s site settings.";
    case "NotFoundError":
      return "No microphone was found. Connect one and try again.";
    case "NotReadableError":
      return "The microphone could not be opened. Another app may be using it.";
    case "NotSupportedError":
      return globalThis.isSecureContext ? "This browser can’t listen live. You can still record or upload a clip." :
        "To use your microphone, open this page over HTTPS.";
    default:
      return "Couldn’t start listening. Check your microphone and try again.";
  }
}
