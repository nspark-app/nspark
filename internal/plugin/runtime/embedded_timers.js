(function (scope, hidden, limit) {
  "use strict";
  const { setTimeout, setInterval, clearTimeout, requestAnimationFrame, cancelAnimationFrame } = scope;
  const now = scope.performance.now.bind(scope.performance);
  const timers = new Map();
  const frames = new Map();
  let nextID = 0;

  // 保持对外的句柄不变。恢复时只等待隐藏前剩余的时间，不补跑隐藏期间的间隔。
  function arm(timer) {
    const callback = timer.callback;
    if (timer.frame) {
      timer.handle = requestAnimationFrame(time => {
        frames.delete(timer.id);
        callback(time);
      });
      return;
    }
    timer.due = now() + timer.remaining;
    const tick = () => {
      if (timer.repeat) timer.due += timer.delay;
      else timers.delete(timer.id);
      callback(...timer.args);
    };
    if (timer.repeat && timer.remaining === timer.delay) {
      timer.handle = setInterval(tick, timer.delay);
    } else {
      timer.handle = setTimeout(() => {
        if (timer.repeat) timer.handle = setInterval(tick, timer.delay);
        tick();
      }, timer.remaining);
    }
  }

  function schedule(frame, repeat, callback, delay, args) {
    const pending = frame ? frames : timers;
    delay = Math.max(0, Number(delay) || 0);
    // 隐藏时没有原生句柄，仍按沙箱对两类回调各自的上限计数。
    if (limit > 0 && pending.size >= limit) throw new RangeError("NSpark: timer limit exceeded");
    const timer = { id: ++nextID, frame, repeat, callback, delay, remaining: delay, args };
    if (!hidden) arm(timer);
    pending.set(timer.id, timer);
    return timer.id;
  }

  function clear(pending, id) {
    const timer = pending.get(Number(id));
    if (!timer) return;
    pending.delete(timer.id);
    if (!hidden) (timer.frame ? cancelAnimationFrame : clearTimeout)(timer.handle);
  }

  scope.setTimeout = (callback, delay, ...args) => schedule(false, false, callback, delay, args);
  scope.setInterval = (callback, delay, ...args) => schedule(false, true, callback, delay, args);
  scope.clearTimeout = scope.clearInterval = id => clear(timers, id);
  scope.requestAnimationFrame = callback => schedule(true, false, callback, 0, []);
  scope.cancelAnimationFrame = id => clear(frames, id);

  require("nsgo").host.on("nspark.embedded.hidden", value => {
    if (hidden === value) return;
    hidden = value;
    const at = now();
    for (const timer of timers.values()) {
      if (hidden) {
        clearTimeout(timer.handle);
        timer.remaining = Math.max(0, timer.due - at);
      } else arm(timer);
    }
    for (const frame of frames.values()) {
      if (hidden) cancelAnimationFrame(frame.handle);
      else arm(frame);
    }
  });
})
