import test from 'node:test';
import assert from 'node:assert/strict';
import { BrowserPool, BrowserBusyError } from '../src/pool';
import { FakeBrowserInstance } from '../src/browser';

function makePool(size: number, timeoutMs = 250, warm = 0, failFirst = 0) {
  const made: FakeBrowserInstance[] = [];
  let failures = failFirst;
  const pool = new BrowserPool(
    size,
    {
      create: async (id) => {
        if (failures > 0) {
          failures -= 1;
          throw new Error('launch failed');
        }
        const i = new FakeBrowserInstance(id);
        made.push(i);
        await i.launch();
        return i;
      },
    },
    timeoutMs,
    warm,
  );
  return { pool, made };
}

/** Let retire()/prewarm() promise chains settle. */
async function settle(): Promise<void> {
  for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r));
}

test('pool: hands out instances exclusively (two acquires never same instance)', async () => {
  const { pool } = makePool(3);
  const a = await pool.acquire();
  const b = await pool.acquire();
  const c = await pool.acquire();
  assert.notEqual(a, b);
  assert.notEqual(b, c);
  assert.notEqual(a, c);
  assert.equal(pool.stats.borrowed, 3);
  await pool.drain();
});

test('S-375: a retired instance is closed and never handed out again', async () => {
  const { pool, made } = makePool(1);
  const a = (await pool.acquire()) as FakeBrowserInstance;
  pool.retire(a);
  await settle();
  assert.equal(a.closed, true, 'retired instance is closed');
  const b = await pool.acquire();
  assert.notEqual(a, b, 'next session gets a fresh instance');
  assert.equal(made.length, 2);
  assert.equal(pool.stats.live, 1);
  await pool.drain();
});

test('pool: busy timeout → BrowserBusyError', async () => {
  const { pool } = makePool(1, 120);
  const a = await pool.acquire();
  await assert.rejects(pool.acquire(), BrowserBusyError);
  pool.retire(a);
  await pool.drain();
});

test('S-375: queued waiter gets a fresh instance once the holder retires', async () => {
  const { pool, made } = makePool(1, 5_000);
  const a = await pool.acquire();
  const p = pool.acquire();
  setTimeout(() => pool.retire(a), 30);
  const b = await p;
  assert.notEqual(a, b, 'waiter must not receive the used instance');
  assert.equal((a as FakeBrowserInstance).closed, true);
  assert.equal(made.length, 2);
  pool.retire(b);
  await pool.drain();
});

test('S-375: crashed instances free their slot (no capacity leak)', async () => {
  const { pool } = makePool(1, 200);
  for (let i = 0; i < 5; i++) {
    const inst = (await pool.acquire()) as FakeBrowserInstance;
    inst.crash();
    pool.retire(inst);
    await settle();
  }
  const ok = await pool.acquire();
  assert.equal(ok.isAlive(), true);
  assert.equal(pool.stats.live, 1);
  await pool.drain();
});

test('S-375: a warm instance is launched ahead and handed out unused', async () => {
  const { pool, made } = makePool(3, 250, 1);
  pool.prewarm();
  await settle();
  assert.equal(pool.stats.idle, 1);
  assert.equal(made.length, 1);
  const a = await pool.acquire();
  assert.equal(a, made[0], 'the warm instance is used first');
  await settle();
  assert.equal(pool.stats.idle, 1, 'a replacement is warmed');
  assert.equal(made.length, 2);
  pool.retire(a);
  await settle();
  assert.equal(pool.stats.idle, 1, 'still exactly one warm instance');
  await pool.drain();
  assert.equal(made.every((m) => m.closed), true, 'drain closes warm and used instances');
});

test('S-375: warming never exceeds size', async () => {
  const { pool, made } = makePool(2, 250, 1);
  const a = await pool.acquire();
  const b = await pool.acquire();
  await settle();
  assert.equal(pool.stats.live, 2);
  assert.equal(made.length, 2, 'no warm launch while the pool is full');
  await assert.rejects(pool.acquire(), BrowserBusyError);
  pool.retire(a);
  pool.retire(b);
  await settle();
  assert.equal(pool.stats.idle, 1);
  assert.ok(pool.stats.live <= 2);
  await pool.drain();
});

test('S-375: a failed launch frees its slot', async () => {
  const { pool } = makePool(1, 250, 0, 1);
  await assert.rejects(pool.acquire(), /launch failed/);
  await settle();
  assert.equal(pool.stats.live, 0);
  const a = await pool.acquire();
  assert.equal(a.isAlive(), true);
  await pool.drain();
});

test('pool: drain rejects queued waiters', async () => {
  const { pool } = makePool(1, 5_000);
  await pool.acquire();
  const p = pool.acquire();
  await pool.drain();
  await assert.rejects(p, BrowserBusyError);
});

test('pool: retire ignores instances it did not hand out, and is idempotent', async () => {
  const { pool } = makePool(1);
  const stranger = new FakeBrowserInstance('x');
  await stranger.launch();
  pool.retire(stranger);
  assert.equal(stranger.closed, false);
  const a = await pool.acquire();
  pool.retire(a);
  pool.retire(a);
  await settle();
  assert.equal(pool.stats.live, 0);
  await pool.drain();
});

test('S-375: a waiter that times out during its launch does not strand the instance', async () => {
  const made: FakeBrowserInstance[] = [];
  let delay = 0;
  const pool = new BrowserPool(
    1,
    {
      create: async (id) => {
        await new Promise((r) => setTimeout(r, delay));
        const i = new FakeBrowserInstance(id);
        made.push(i);
        await i.launch();
        return i;
      },
    },
    50,
    0,
  );
  const a = await pool.acquire();
  delay = 150; // the replacement launch outlasts the 50 ms wait
  const p = pool.acquire();
  setTimeout(() => pool.retire(a), 10);
  await assert.rejects(p, BrowserBusyError);
  await new Promise((r) => setTimeout(r, 250));
  assert.equal(pool.stats.borrowed, 0, 'no instance borrowed without an owner');
  assert.equal(pool.stats.idle, 0, 'warm 0: the late instance is closed, not kept');
  assert.equal(pool.stats.live, 0);
  delay = 0;
  const b = await pool.acquire();
  assert.ok(b.isAlive());
  await pool.drain();
});

test('S-375: a late launch with no waiter left is closed, not kept beyond warm', async () => {
  const made: FakeBrowserInstance[] = [];
  let delay = 0;
  const pool = new BrowserPool(
    2,
    {
      create: async (id) => {
        await new Promise((r) => setTimeout(r, delay));
        const i = new FakeBrowserInstance(id);
        made.push(i);
        await i.launch();
        return i;
      },
    },
    50,
    0, // warm 0: nothing may sit idle
  );
  const a = await pool.acquire();
  const b = await pool.acquire();
  delay = 150;
  const p = pool.acquire();
  setTimeout(() => pool.retire(a), 10);
  await assert.rejects(p, BrowserBusyError);
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(pool.stats.idle, 0, 'warm 0: the late instance is not kept');
  assert.equal(made[2].closed, true, 'it was closed');
  assert.equal(pool.stats.live, 1, 'only b remains');
  pool.retire(b);
  await pool.drain();
});

test('S-375: an instance whose close() hangs frees its slot after closeTimeoutMs', async () => {
  const { pool, made } = makePool(1, 1000);
  pool.closeTimeoutMs = 30;
  const a = await pool.acquire();
  (made[0] as any).close = () => new Promise(() => undefined);
  const waiting = pool.acquire();
  pool.retire(a);
  const b = await waiting;
  assert.notEqual(b, a, 'the waiter got a fresh instance');
  assert.equal(pool.stats.live, 1);
  pool.retire(b);
  await settle();
  await pool.drain();
});
