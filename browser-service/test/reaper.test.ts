import test from 'node:test';
import assert from 'node:assert/strict';
import { ProcFs, killInstanceTree, reapOrphans, reaperEnabled } from '../src/reaper';

interface FakeP {
  ppid: number;
  name: string;
  state?: string; // default S
  threads?: number; // default 1
  cmdline?: string[];
  exe?: string; // /proc/<pid>/exe target (S-383 crashpad exemption)
  stopped?: boolean;
}

/**
 * A fake /proc. SIGSTOP freezes a process; SIGKILL removes it and, like the
 * kernel, re-parents its children to PID 1. `onList` runs before every scan
 * (to fork from unfrozen processes); `onStop` runs just before a SIGSTOP lands.
 */
function fakeProc(
  procs: Record<number, FakeP>,
  hooks: { onList?: () => void; onStop?: (pid: number) => void } = {},
) {
  const killed: number[] = [];
  const stoppedOrder: number[] = [];
  const fs: ProcFs = {
    list: () => {
      hooks.onList?.();
      return Object.keys(procs);
    },
    read: (p) => {
      const m = /\/proc\/(\d+)\/(\w+)/.exec(p)!;
      const e = procs[Number(m[1])];
      if (!e) throw new Error('ENOENT');
      if (m[2] === 'cmdline') return (e.cmdline ?? [e.name]).join('\0') + '\0';
      const state = e.stopped ? 'T (stopped)' : `${e.state ?? 'S'} (x)`;
      return `Name:\t${e.name}\nState:\t${state}\nPPid:\t${e.ppid}\nThreads:\t${e.threads ?? 1}\n`;
    },
    readlink: (p) => {
      const m = /\/proc\/(\d+)\/exe/.exec(p)!;
      const e = procs[Number(m[1])];
      if (!e || !e.exe) throw new Error('ENOENT');
      return e.exe;
    },
    signal: (pid, sig) => {
      const e = procs[pid];
      if (!e) throw new Error('ESRCH');
      if (sig === 'SIGSTOP') {
        hooks.onStop?.(pid);
        e.stopped = true;
        stoppedOrder.push(pid);
        return;
      }
      killed.push(pid);
      delete procs[pid];
      for (const c of Object.values(procs)) if (c.ppid === pid) c.ppid = 1;
    },
  };
  return { fs, killed, stoppedOrder };
}

const sorted = (a: number[]) => [...a].sort((x, y) => x - y);

test('S-375: reaper kills every orphan and spares Node, its descendants and exec trees', () => {
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' }, // self
    13: { ppid: 2, name: 'chrome' }, // live instance: Node's child
    20: { ppid: 13, name: 'chrome' },
    21: { ppid: 20, name: 'chrome' },
    300: { ppid: 1, name: 'sleep' }, // orphan left by a renderer
    301: { ppid: 300, name: 'sh' }, // and its child
    302: { ppid: 301, name: 'nc' }, // and grandchild
    310: { ppid: 1, name: 'chrome_crashpad' }, // a name is no excuse
    311: { ppid: 1, name: 'chrome_crashpad', exe: '/opt/chrome/chrome_crashpad_handler' }, // the real handler: exempt
    400: { ppid: 0, name: 'sh' }, // kubectl exec: no parent in the pod
    401: { ppid: 400, name: 'cat' }, // child of the exec
  };
  const { fs, killed } = fakeProc(procs);
  const r = reapOrphans(2, fs, '/opt/chrome/chrome_crashpad_handler');
  assert.deepEqual(sorted(killed), [300, 301, 302, 310]);
  assert.equal(r.killed, 4);
  assert.equal(r.comms.length, 4);
  assert.ok(r.comms.includes('chrome_crashpad'), 'every orphan is reported');
  for (const pid of [1, 2, 13, 20, 21, 311, 400, 401]) assert.ok(procs[pid], `pid ${pid} survives`);
});

test('S-383: crashpad exemption is by exe path, not name; strict when unresolvable', () => {
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    311: { ppid: 1, name: 'chrome_crashpad', exe: '/opt/chrome/chrome_crashpad_handler' },
  };
  // No exemption configured (handler path unresolvable): even the real
  // handler binary run as a stray process is killed — strict by default.
  const { fs, killed } = fakeProc(procs);
  reapOrphans(2, fs, null);
  assert.deepEqual(sorted(killed), [311]);
});

test('S-375: reaper freezes everything before killing, so a dying parent cannot hide a child', () => {
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    500: { ppid: 1, name: 'evil' },
    501: { ppid: 500, name: 'evil' }, // still parented to 500 while 500 dies
  };
  const { fs, killed, stoppedOrder } = fakeProc(procs);
  reapOrphans(2, fs);
  assert.deepEqual(sorted(stoppedOrder), [500, 501], 'both frozen');
  assert.deepEqual(sorted(killed), [500, 501], 'both killed in one call');
});

test('S-375: reaper catches a child forked between the scan and the freeze', () => {
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    600: { ppid: 1, name: 'evil' },
  };
  let forked = false;
  const { fs, killed } = fakeProc(procs, {
    onStop: (pid) => {
      if (pid === 600 && !forked) {
        forked = true;
        procs[601] = { ppid: 1, name: 'evil' }; // CLONE_PARENT: a sibling under PID 1
        procs[602] = { ppid: 600, name: 'evil' };
      }
    },
  });
  const r = reapOrphans(2, fs);
  assert.deepEqual(sorted(killed), [600, 601, 602]);
  assert.equal(r.killed, 3);
});

test('S-375: reaper outlasts a process that forks on every scan', () => {
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    700: { ppid: 1, name: 'bomb' },
  };
  let next = 701;
  const { fs } = fakeProc(procs, {
    onList: () => {
      for (const [pid, p] of Object.entries(procs)) {
        if (p.name === 'bomb' && !p.stopped && next < 760) procs[next++] = { ppid: Number(pid), name: 'bomb' };
      }
    },
  });
  reapOrphans(2, fs);
  assert.deepEqual(
    Object.values(procs).filter((p) => p.name === 'bomb'),
    [],
    'no bomb process left',
  );
});

test('S-375: reaper kills a zombie leader with live threads and skips real zombies', () => {
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    800: { ppid: 1, name: 'leader', state: 'Z', threads: 2 }, // main thread exited, others run
    801: { ppid: 1, name: 'gone', state: 'Z', threads: 1 }, // waiting for tini
  };
  const { fs, killed } = fakeProc(procs);
  const r = reapOrphans(2, fs);
  assert.deepEqual(killed, [800]);
  assert.equal(r.killed, 1, 'a dead zombie is neither signalled nor counted');
});

test('S-375: killInstanceTree kills one instance and its descendants only', () => {
  const tag = '--skquad-instance=inst-AAA';
  const procs: Record<number, FakeP> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    13: { ppid: 2, name: 'chrome', cmdline: ['/usr/local/bin/chromium', '--no-sandbox', tag], stopped: true },
    20: { ppid: 13, name: 'chrome' },
    21: { ppid: 13, name: 'chrome' },
    22: { ppid: 21, name: 'chrome' },
    14: { ppid: 2, name: 'chrome', cmdline: ['/usr/local/bin/chromium', '--skquad-instance=inst-BBB'] },
    30: { ppid: 14, name: 'chrome' },
    // Not Node's child, so a look-alike tag does not make it a root.
    40: { ppid: 22, name: 'chrome', cmdline: ['x', '--skquad-instance=inst-BBB'] },
    50: { ppid: 1, name: 'orphan', cmdline: ['x', tag] },
  };
  const { fs, killed } = fakeProc(procs);
  const n = killInstanceTree(tag, 2, fs);
  assert.deepEqual(sorted(killed), [13, 20, 21, 22, 40]);
  assert.equal(n, 5);
  for (const pid of [1, 2, 14, 30, 50]) assert.ok(procs[pid], `pid ${pid} survives`);
});

test('S-375: reaper only runs under an init', () => {
  assert.equal(reaperEnabled(2, 1), true, 'Node under tini');
  assert.equal(reaperEnabled(1, 0), false, 'Node is PID 1 itself');
  assert.equal(reaperEnabled(4242, 4000), false, 'local run under a shell');
});

test('S-375: reaper finds orphans at any depth (no ancestry cap)', () => {
  const procs: Record<number, FakeP> = { 1: { ppid: 0, name: 'tini' }, 2: { ppid: 1, name: 'node' } };
  for (let i = 0; i < 5000; i++) procs[1000 + i] = { ppid: i === 0 ? 1 : 1000 + i - 1, name: 'deep' };
  const { fs } = fakeProc(procs);
  const r = reapOrphans(2, fs);
  assert.equal(r.killed, 5000);
  assert.equal(Object.values(procs).filter((p) => p.name === 'deep').length, 0);
});
