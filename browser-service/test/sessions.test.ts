import test from 'node:test';
import assert from 'node:assert/strict';
import { BrowserPool } from '../src/pool';
import { AgentMismatchError, SessionStore, samePolicy } from '../src/sessions';
import { BrowserPolicy, normalizePolicy } from '../src/enforce';
import { FakeBrowserInstance } from '../src/browser';

function makeStore(size = 4) {
  const made: FakeBrowserInstance[] = [];
  const pool = new BrowserPool(
    size,
    {
      create: async (id) => {
        const f = new FakeBrowserInstance(id);
        made.push(f);
        await f.launch();
        return f;
      },
    },
    250,
  );
  return { pool, store: new SessionStore(pool), made };
}

const AGENT = '0b3f5f3e-7a51-4c55-9a0e-2f7b1d6c9a10';

function makePinned(size = 1) {
  const made: FakeBrowserInstance[] = [];
  const pool = new BrowserPool(
    size,
    {
      create: async (id) => {
        const f = new FakeBrowserInstance(id);
        made.push(f);
        await f.launch();
        return f;
      },
    },
    250,
  );
  return { pool, store: new SessionStore(pool, { pinnedAgentId: ` ${AGENT} ` }), made };
}

const PINNED = { agent_id: AGENT, task_id: 'task-1', resource_id: 'res-1' };

const BINDING = { agent_id: 'agent-1', task_id: 'task-1', resource_id: 'res-1' };

test('session create: id/token format, hard cap, binding', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { max_session_minutes: 30 });
  assert.match(s.id, /^bs_[0-9a-f]{32}$/);
  assert.match(s.token, /^[0-9a-f]{48}$/);
  assert.equal(s.agentId, 'agent-1');
  assert.equal(s.taskId, 'task-1');
  assert.equal(s.resourceId, 'res-1');
  assert.equal(s.expiresAt - s.createdAt, 30 * 60_000);
  assert.equal(s.pagesUsed, 0);
  assert.equal(s.closed, false);
  // one instance + one context per session (§4 isolation)
  assert.equal((s.instance as any).contexts.length, 1);
  await store.closeSession(s);
  await pool.drain();
});

test('session: route handler registered with **/* pattern', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, null);
  const ctx = s.context as any;
  assert.equal(ctx.routeHandlers.length, 1, 'exactly one route handler wired');
  await store.closeSession(s);
  await pool.drain();
});

test('session route: document nav increments pagesUsed; subresource does not', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { deny_hosts: [] });
  const ctx = s.context as any;
  const r1 = await ctx.fireRoute({ url: 'http://93.184.216.34/', resourceType: 'document' });
  assert.equal(r1, 'continued');
  assert.equal(s.pagesUsed, 1);
  const r2 = await ctx.fireRoute({ url: 'http://93.184.216.34/app.js', resourceType: 'script' });
  assert.equal(r2, 'continued');
  assert.equal(s.pagesUsed, 1, 'subresources must not count toward max_pages');
  await store.closeSession(s);
  await pool.drain();
});

test('session close: destroys context, retires instance, token invalidated', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, null);
  const inst = s.instance as FakeBrowserInstance;
  await store.closeSession(s);
  await new Promise((r) => setImmediate(r));
  assert.equal(s.closed, true);
  assert.equal((s.context as any).closed, true, 'context destroyed');
  assert.equal(pool.stats.borrowed, 0, 'instance no longer borrowed');
  assert.equal(inst.closed, true, 'S-375: the instance is closed, never pooled for reuse');
  assert.equal(store.getByToken(s.token), undefined);
  await pool.drain();
});

test('S-375: consecutive sessions never share a Chromium instance', async () => {
  const { store, pool } = makeStore(1);
  const s1 = await store.create(BINDING, null);
  await store.closeSession(s1);
  const s2 = await store.create({ ...BINDING, agent_id: 'agent-other' }, null);
  assert.notEqual(s1.instance, s2.instance);
  await store.closeSession(s2);
  await pool.drain();
});

test('S-375: a crashed session frees its pool slot', async () => {
  const { store, pool } = makeStore(1);
  for (let i = 0; i < 3; i++) {
    const s = await store.create(BINDING, { idle_timeout_s: 3600, max_session_minutes: 999 });
    (s.instance as FakeBrowserInstance).crash();
    assert.equal(store.sweep(), 1);
    for (let j = 0; j < 5; j++) await new Promise((r) => setImmediate(r));
  }
  const ok = await store.create(BINDING, null);
  assert.equal(ok.instance.isAlive(), true);
  await store.closeSession(ok);
  await pool.drain();
});

test('sweep: idle timeout reaps', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { idle_timeout_s: 1 });
  s.lastActivityAt = Date.now() - 2_000;
  const reaped = store.sweep();
  assert.equal(reaped, 1);
  assert.equal(store.getByToken(s.token), undefined);
  await pool.drain();
});

test('sweep: hard cap reaps even when active', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { max_session_minutes: 1, idle_timeout_s: 3600 });
  const reaped = store.sweep(Date.now() + 61_000);
  assert.equal(reaped, 1);
  assert.equal(store.getById(s.id), undefined);
  await pool.drain();
});

test('sweep: crashed instance reaps', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { idle_timeout_s: 3600, max_session_minutes: 999 });
  (s.instance as FakeBrowserInstance).crash();
  const reaped = store.sweep();
  assert.equal(reaped, 1);
  await pool.drain();
});

test('sweep: healthy session survives', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { idle_timeout_s: 3600, max_session_minutes: 999 });
  const reaped = store.sweep();
  assert.equal(reaped, 0);
  assert.notEqual(store.getById(s.id), undefined);
  await store.closeSession(s);
  await pool.drain();
});

test('deleteById: idempotent', async () => {
  const { store, pool } = makeStore(1);
  assert.equal(await store.deleteById('bs_nonexistent'), false);
  const s = await store.create(BINDING, null);
  assert.equal(await store.deleteById(s.id), true);
  assert.equal(await store.deleteById(s.id), false, 'second delete is a no-op');
  await pool.drain();
});

test('touch: resets idle clock', async () => {
  const { store, pool } = makeStore(1);
  const s = await store.create(BINDING, { idle_timeout_s: 1 });
  s.lastActivityAt = Date.now() - 900;
  store.touch(s);
  assert.ok(Date.now() - s.lastActivityAt < 100);
  assert.equal(store.sweep(), 0);
  await store.closeSession(s);
  await pool.drain();
});

test('S-375: a failure in route() after newContext() gives the slot back', async () => {
  const { store, pool } = makeStore(1);
  const s0 = await store.create(BINDING, null);
  const inst = s0.instance as FakeBrowserInstance;
  await store.closeSession(s0);
  for (let j = 0; j < 5; j++) await new Promise((r) => setImmediate(r));
  // Next instance: its context's route() throws, as Playwright does when
  // Chromium dies between newContext and route.
  const origNew = FakeBrowserInstance.prototype.newContext;
  let once = true;
  FakeBrowserInstance.prototype.newContext = async function (this: FakeBrowserInstance) {
    const ctx: any = await origNew.call(this);
    if (once) {
      once = false;
      ctx.route = async () => {
        throw new Error('Target page, context or browser has been closed');
      };
    }
    return ctx;
  };
  try {
    await assert.rejects(store.create(BINDING, null), /has been closed/);
  } finally {
    FakeBrowserInstance.prototype.newContext = origNew;
  }
  for (let j = 0; j < 5; j++) await new Promise((r) => setImmediate(r));
  assert.equal(pool.stats.borrowed, 0, 'no instance left borrowed');
  const ok = await store.create(BINDING, null);
  assert.notEqual(ok.instance, inst);
  await store.closeSession(ok);
  await pool.drain();
});

test('S-375: a context that never closes still retires its instance and frees the slot', async () => {
  const { store, pool, made } = makeStore(1);
  store.closeTimeoutMs = 30;
  const s = await store.create(BINDING, {});
  (s.context as any).close = () => new Promise(() => undefined); // hung browser
  await store.closeSession(s);
  for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r));
  assert.equal(made[0].closed, true, 'instance closed anyway');
  const s2 = await store.create(BINDING, {});
  assert.notEqual(s2.instance, s.instance);
  await store.closeSession(s2);
  await pool.drain();
});

test('S-375: a browser that never builds the context fails create and frees the slot', async () => {
  const { store, pool, made } = makeStore(1);
  store.setupTimeoutMs = 30;
  store.closeTimeoutMs = 30;
  let first = true;
  const orig = FakeBrowserInstance.prototype.newContext;
  FakeBrowserInstance.prototype.newContext = function (this: FakeBrowserInstance) {
    if (first) {
      first = false;
      return new Promise(() => undefined); // stopped browser
    }
    return orig.call(this);
  };
  try {
    await assert.rejects(store.create(BINDING, {}), /new_context_timeout/);
    for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r));
    assert.equal(made[0].closed, true, 'the stuck instance is closed');
    const s = await store.create(BINDING, {});
    assert.notEqual(s.instance, made[0]);
    await store.closeSession(s);
  } finally {
    FakeBrowserInstance.prototype.newContext = orig;
  }
  await pool.drain();
});

// ---------------- S-375 per-agent mode (BROWSER_AGENT_ID) ----------------

test('S-375: samePolicy ignores deny_hosts order and nothing else', () => {
  const a = normalizePolicy({ deny_hosts: ['a.example', 'b.example'], max_pages: 5 });
  assert.equal(samePolicy(a, normalizePolicy({ deny_hosts: ['b.example', 'a.example'], max_pages: 5 })), true);
  assert.equal(samePolicy(a, normalizePolicy({ deny_hosts: ['a.example'], max_pages: 5 })), false);
  assert.equal(samePolicy(a, normalizePolicy({ deny_hosts: ['a.example', 'b.example'], max_pages: 6 })), false);
  // samePolicy must not reorder the session's own list.
  assert.deepEqual(a.deny_hosts, ['a.example', 'b.example']);
});

test('S-375: unpinned open() is create(): never reuses', async () => {
  const { store, pool } = makeStore(2);
  const a = await store.open(BINDING, null);
  const b = await store.open(BINDING, null);
  assert.equal(a.reused, false);
  assert.equal(b.reused, false);
  assert.notEqual(a.session.id, b.session.id);
  assert.equal(store.pinnedAgentId, undefined);
  await store.closeSession(a.session);
  await store.closeSession(b.session);
  await pool.drain();
});

test('S-375: pinned store refuses another agent', async () => {
  const { store, pool, made } = makePinned();
  assert.equal(store.pinnedAgentId, AGENT);
  await assert.rejects(store.open({ ...PINNED, agent_id: 'other-agent' }, null), AgentMismatchError);
  assert.equal(made.length, 0, 'no browser launched for a refused create');
  await pool.drain();
});

test('S-375: pinned store reuses the live session for the same binding and policy', async () => {
  const { store, pool, made } = makePinned();
  const first = await store.open(PINNED, { deny_hosts: ['x.example', 'y.example'] });
  const again = await store.open(PINNED, { deny_hosts: ['y.example', 'x.example'] });
  assert.equal(first.reused, false);
  assert.equal(again.reused, true);
  assert.equal(again.session.id, first.session.id);
  assert.equal(again.session.token, first.session.token);
  assert.equal(made.length, 1, 'one browser for both creates');
  await store.closeSession(first.session);
  await pool.drain();
});

test('S-375: pinned store replaces the session for another task, resource or policy', async () => {
  const { store, pool, made } = makePinned();
  let cur = (await store.open(PINNED, null)).session;
  const steps: Array<[typeof PINNED, BrowserPolicy | null]> = [
    [{ ...PINNED, task_id: 'task-2' }, null],
    [{ ...PINNED, task_id: 'task-2', resource_id: 'res-2' }, null],
    [{ ...PINNED, task_id: 'task-2', resource_id: 'res-2' }, { deny_hosts: ['leak.example'] }],
  ];
  for (const [binding, policy] of steps) {
    const next = await store.open(binding, policy);
    assert.equal(next.reused, false);
    assert.notEqual(next.session.id, cur.id);
    assert.equal(cur.closed, true, 'the previous session is closed first');
    assert.equal(store.list().length, 1);
    cur = next.session;
  }
  assert.deepEqual(cur.policy.deny_hosts, ['leak.example'], 'the new policy applies, never the old one');
  assert.equal(made.length, 4, 'a fresh browser for each new session');
  await store.closeSession(cur);
  await pool.drain();
});

test('S-375: pinned store serializes concurrent creates into one session', async () => {
  const { store, pool, made } = makePinned();
  const [a, b, c] = await Promise.all([store.open(PINNED, null), store.open(PINNED, null), store.open(PINNED, null)]);
  assert.equal(a.session.id, b.session.id);
  assert.equal(b.session.id, c.session.id);
  assert.deepEqual([a.reused, b.reused, c.reused], [false, true, true]);
  assert.equal(made.length, 1);
  await store.closeSession(a.session);
  await pool.drain();
});

test('S-375: pinned store does not reuse an idle, expired or crashed session', async () => {
  const { store, pool } = makePinned();
  let s = (await store.open(PINNED, { idle_timeout_s: 30 })).session;
  s.lastActivityAt -= 31_000;
  let next = await store.open(PINNED, { idle_timeout_s: 30 });
  assert.equal(next.reused, false, 'idle past its timeout');
  assert.equal(s.closed, true);

  s = next.session;
  s.expiresAt = Date.now() - 1;
  next = await store.open(PINNED, { idle_timeout_s: 30 });
  assert.equal(next.reused, false, 'past its hard cap');

  s = next.session;
  (s.instance as FakeBrowserInstance).crash();
  next = await store.open(PINNED, { idle_timeout_s: 30 });
  assert.equal(next.reused, false, 'browser crashed');
  await store.closeSession(next.session);
  await pool.drain();
});

test('S-375: a failed pinned create does not block the next one', async () => {
  let fail = true;
  const pool = new BrowserPool(
    1,
    {
      create: async (id) => {
        if (fail) {
          fail = false;
          throw new Error('launch failed');
        }
        const f = new FakeBrowserInstance(id);
        await f.launch();
        return f;
      },
    },
    250,
  );
  const store = new SessionStore(pool, { pinnedAgentId: AGENT });
  await assert.rejects(store.open(PINNED, null));
  const ok = await store.open(PINNED, null);
  assert.equal(ok.reused, false);
  await store.closeSession(ok.session);
  await pool.drain();
});
