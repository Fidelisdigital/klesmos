// One-at-a-time guard for wallet unlock and tx submission: a second
// click while an action is in flight is ignored, never queued, so one
// user action can never sign or submit twice.
export function createBusyGuard() {
  let busy = false;
  return {
    get busy() { return busy; },
    tryAcquire() {
      if (busy) return false;
      busy = true;
      return true;
    },
    release() { busy = false; },
    async run(fn) {
      if (!this.tryAcquire()) return undefined;
      try { return await fn(); } finally { this.release(); }
    },
  };
}
