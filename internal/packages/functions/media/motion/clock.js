// Runs in the page before anything else. The page sees a clock that moves only when Fuse asks for
// the next frame, so a video comes out the same on a slow and on a fast machine. Page scripts,
// requestAnimationFrame, timers, CSS animations and transitions all follow it.
(config => {
  const start = Date.UTC(2026, 0, 1);
  const RealDate = Date;
  const timers = new Map();
  const frames = new Map();
  const born = new WeakMap();
  let now = 0;
  let last = 0;
  let seed = 1;

  performance.now = () => now;
  window.Date = class extends RealDate {
    constructor(...args) {
      if (args.length) super(...args);
      else super(start + now);
    }
    static now() {
      return start + now;
    }
  };
  // The same numbers in every tab, because several tabs draw one video.
  Math.random = () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const addTimer = (run, wait, args, repeat) => {
    const every = Math.max(Number(wait) || 0, repeat ? 1 : 0);
    timers.set(++last, { at: now + every, every: repeat ? every : 0, run, args });
    return last;
  };
  window.setTimeout = (run, wait, ...args) => addTimer(run, wait, args, false);
  window.setInterval = (run, wait, ...args) => addTimer(run, wait, args, true);
  window.clearTimeout = window.clearInterval = id => void timers.delete(id);
  window.requestAnimationFrame = run => (frames.set(++last, run), last);
  window.cancelAnimationFrame = id => void frames.delete(id);

  const runTimers = until => {
    for (;;) {
      let next, id;
      for (const [key, t] of timers) if (t.at <= until && (!next || t.at < next.at)) [next, id] = [t, key];
      if (!next) return;
      now = Math.max(now, next.at);
      if (next.every) next.at += next.every;
      else timers.delete(id);
      if (typeof next.run === 'function') next.run(...next.args);
    }
  };
  const runAnimations = () => {
    for (const a of document.getAnimations()) {
      if (!born.has(a)) {
        if (a.playState === 'paused') continue; // the page stopped it
        born.set(a, now);
        a.pause();
      }
      a.currentTime = (now - born.get(a)) * a.playbackRate;
    }
  };

  const fuse = { ...config, time: 0, ready: null, onFrame: null };
  window.fuse = fuse;
  const loaded = new Promise(done => window.addEventListener('load', done, { once: true }));

  window.__fuse = {
    async load() {
      await loaded;
      await fuse.ready;
      await document.fonts.ready;
      await Promise.all([...document.images].map(i => i.decode().catch(() => {})));
      return Number(fuse.duration) || 0;
    },
    // Goes through every time of the list, in seconds, and stays at the last one.
    async seek(times) {
      for (const t of times) {
        runTimers(t * 1000);
        now = t * 1000;
        fuse.time = t;
        const due = [...frames.values()];
        frames.clear();
        for (const run of due) run(now);
        runAnimations();
      }
      if (fuse.onFrame) await fuse.onFrame(fuse.time);
    },
  };
})
