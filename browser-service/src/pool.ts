/**
 * Pool of BrowserInstance (TG-6 §4, S-375 step 2).
 *
 * Every instance serves exactly ONE session. It is handed out exclusively
 * and, when the session ends, it is retired (closed), never returned to the
 * pool: Chromium runs without its sandbox, so a browser a renderer may have
 * compromised in one agent's session must never serve another session. A
 * fresh replacement is launched for the next waiter. `warm` (default 0)
 * instances can be launched ahead so a new session doesn't pay the launch;
 * it stays 0 until Chromium's sandbox is on (S-375 step 3), because a warm
 * instance runs, unused, next to the session before it.
 *
 * This removes reuse of the instance itself. It does not on its own stop a
 * compromised renderer from reaching the next session's browser through
 * the shared uid; see reaper.ts and the execute-only Chromium binaries in
 * the Dockerfile.
 *
 * At most `size` instances exist at once, counting ones still launching
 * and ones being closed. When the pool is exhausted, callers queue; after
 * `acquireTimeoutMs` (default 30 s) they get a BrowserBusyError (mapped to
 * HTTP 503 / JSON-RPC -32003 by the server).
 */

import { BrowserInstance } from './browser';

export class BrowserBusyError extends Error {
  constructor(message = 'browser_busy') {
    super(message);
    this.name = 'BrowserBusyError';
  }
}

export interface InstanceFactory {
  create(id: string): Promise<BrowserInstance> | BrowserInstance;
}

interface Waiter {
  resolve: (i: BrowserInstance) => void;
  reject: (e: Error) => void;
  timer: NodeJS.Timeout;
  /** Resolved, rejected or timed out: must not receive an instance. */
  settled: boolean;
}

export class BrowserPool {
  /** Launched, never used. */
  private idle: BrowserInstance[] = [];
  private readonly borrowed = new Set<BrowserInstance>();
  private waiters: Waiter[] = [];
  /** Instances counted against `size`: idle + borrowed + launching + closing. */
  private live = 0;
  /** Warm-up launches in flight (not yet idle). */
  private warming = 0;
  /** Launches in flight on behalf of queued waiters. */
  private serving = 0;
  private seq = 0;
  private closed = false;
  private readonly launching = new Set<Promise<unknown>>();

  constructor(
    private readonly size: number,
    private readonly factory: InstanceFactory,
    private readonly acquireTimeoutMs: number = 30_000,
    private readonly warm: number = 0,
  ) {
    if (!Number.isFinite(size) || size < 1) throw new Error('pool size must be >= 1');
    if (!Number.isFinite(warm) || warm < 0) throw new Error('pool warm count must be >= 0');
  }

  get stats(): { size: number; idle: number; borrowed: number; queued: number; live: number } {
    return {
      size: this.size,
      idle: this.idle.length,
      borrowed: this.borrowed.size,
      queued: this.waiters.length,
      live: this.live,
    };
  }

  /** Called after each instance has closed (e.g. to reap its leftovers). */
  onInstanceClosed: (() => void) | null = null;

  /**
   * Backstop: an instance whose close() has not settled after this long is
   * counted as closed, so a stuck close never keeps a slot for good.
   * (PlaywrightBrowserInstance.close() kills its own tree after 5 s.)
   */
  closeTimeoutMs = 15_000;

  /** Launch the warm instance(s) now instead of on first use. */
  prewarm(): void {
    this.topUp();
  }

  /** Acquire a fresh instance exclusively. Throws BrowserBusyError after timeout. */
  async acquire(timeoutMs: number = this.acquireTimeoutMs): Promise<BrowserInstance> {
    if (this.closed) throw new BrowserBusyError('pool_closed');

    while (this.idle.length > 0) {
      const inst = this.idle.pop()!;
      if (inst.isAlive()) {
        this.borrowed.add(inst);
        this.topUp();
        return inst;
      }
      // Died while idle: close it (frees its files) and drop it.
      this.dispose(inst);
    }

    if (this.live < this.size) {
      const inst = await this.launch();
      // On `closed`, launch() has already closed the instance.
      if (this.closed) throw new BrowserBusyError('pool_closed');
      this.borrowed.add(inst);
      this.topUp();
      return inst;
    }

    return new Promise<BrowserInstance>((resolve, reject) => {
      const w: Waiter = { resolve, reject, timer: undefined as unknown as NodeJS.Timeout, settled: false };
      w.timer = setTimeout(() => {
        w.settled = true;
        this.waiters = this.waiters.filter((x) => x !== w);
        reject(new BrowserBusyError());
      }, timeoutMs);
      // NOTE: intentionally NOT unref'd — the timeout must fire to reject waiters.
      this.waiters.push(w);
    });
  }

  /**
   * End an instance's single use: close it and free its slot. Crashed and
   * healthy instances are treated alike, so a crash never leaks a slot.
   * Idempotent; ignores instances this pool did not hand out.
   */
  retire(inst: BrowserInstance): void {
    if (!this.borrowed.delete(inst)) return;
    this.dispose(inst);
  }

  /** Close every instance and reject pending waiters. */
  async drain(): Promise<void> {
    this.closed = true;
    const all = [...this.idle, ...this.borrowed];
    this.idle = [];
    this.borrowed.clear();
    const pending = this.waiters;
    this.waiters = [];
    for (const w of pending) {
      clearTimeout(w.timer);
      w.settled = true;
      w.reject(new BrowserBusyError('pool_draining'));
    }
    await Promise.all(all.map((i) => i.close().catch(() => undefined)));
    // Launches in flight close their instance once they see `closed`.
    await Promise.all([...this.launching]);
  }

  // ---------- internals ----------

  private launch(): Promise<BrowserInstance> {
    this.live += 1;
    const id = `inst_${this.seq++}`;
    const p = (async () => this.factory.create(id))();
    const tracked = p.then(
      (inst) => {
        if (this.closed) return inst.close().catch(() => undefined);
        return undefined;
      },
      () => {
        this.live -= 1;
        this.serveWaiters();
      },
    );
    this.launching.add(tracked);
    void tracked.finally(() => this.launching.delete(tracked));
    return p;
  }

  /** Close an instance, then give its slot to a waiter or keep one warm. */
  private dispose(inst: BrowserInstance): void {
    let done = false;
    const finish = (): void => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      this.live -= 1;
      try {
        this.onInstanceClosed?.();
      } catch {
        /* best effort */
      }
      this.serveWaiters();
      this.topUp();
    };
    const timer = setTimeout(() => {
      // eslint-disable-next-line no-console
      console.warn(JSON.stringify({ level: 'warn', msg: 'browser_close_stuck', instance: inst.id }));
      finish();
    }, this.closeTimeoutMs);
    timer.unref?.();
    void inst
      .close()
      .catch(() => undefined)
      .finally(finish);
  }

  /**
   * Give a freshly launched instance to the first queued waiter still
   * waiting, else keep it idle (it is unused, so it can serve any session).
   * A waiter can time out while "its" launch is in flight; matching on
   * completion instead of at launch time means no instance is ever left
   * borrowed with no owner.
   */
  private place(inst: BrowserInstance): void {
    if (this.closed) return; // launch() closes it
    while (this.waiters.length > 0) {
      const w = this.waiters.shift()!;
      if (w.settled) continue;
      w.settled = true;
      clearTimeout(w.timer);
      this.borrowed.add(inst);
      w.resolve(inst);
      return;
    }
    // No one left to take it (its waiter timed out): keep it only as one of
    // the `warm` instances, otherwise close it and free the slot.
    if (this.idle.length < Math.min(this.warm, this.size)) {
      this.idle.push(inst);
    } else {
      this.dispose(inst);
    }
  }

  /** Launch fresh instances for queued waiters while there is room. */
  private serveWaiters(): void {
    while (!this.closed && this.waiters.length > this.serving && this.live < this.size) {
      this.serving += 1;
      this.launch().then(
        (inst) => {
          this.serving -= 1;
          this.place(inst);
        },
        (err) => {
          this.serving -= 1;
          // Fail the first waiter fast rather than leave it to time out.
          const w = this.waiters.find((x) => !x.settled);
          if (w) {
            w.settled = true;
            clearTimeout(w.timer);
            this.waiters = this.waiters.filter((x) => x !== w);
            w.reject(err instanceof Error ? err : new Error(String(err)));
          }
        },
      );
    }
  }

  /** Keep up to `warm` launched-but-unused instances, within `size`. */
  private topUp(): void {
    if (this.closed) return;
    const target = Math.min(this.warm, this.size);
    while (
      this.idle.length + this.warming < target &&
      this.live < this.size &&
      this.waiters.length === 0
    ) {
      this.warming += 1;
      this.launch().then(
        (inst) => {
          this.warming -= 1;
          this.place(inst);
        },
        (err) => {
          this.warming -= 1;
          // eslint-disable-next-line no-console
          console.warn(
            JSON.stringify({ level: 'warn', msg: 'browser_prewarm_failed', error: String(err?.message ?? err) }),
          );
        },
      );
    }
  }
}
