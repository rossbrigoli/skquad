import test from 'node:test';
import assert from 'node:assert/strict';
import { ProcFs, reapOrphans, reaperEnabled } from '../src/reaper';

/** A fake /proc: pid -> { ppid, name }. kill() removes the process. */
function fakeProc(procs: Record<number, { ppid: number; name: string }>, onKill?: (pid: number) => void) {
  const killed: number[] = [];
  const fs: ProcFs = {
    list: () => Object.keys(procs),
    read: (p) => {
      const pid = Number(/\/proc\/(\d+)\//.exec(p)![1]);
      const e = procs[pid];
      if (!e) throw new Error('ENOENT');
      return `Name:\t${e.name}\nState:\tS (sleeping)\nPPid:\t${e.ppid}\n`;
    },
    kill: (pid) => {
      killed.push(pid);
      delete procs[pid];
      onKill?.(pid);
    },
  };
  return { fs, killed };
}

test('S-375: reaper kills children of PID 1 except Node', () => {
  const procs = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' }, // self
    13: { ppid: 2, name: 'chromium' }, // live instance: Node's child
    20: { ppid: 13, name: 'chrome' },
    15: { ppid: 1, name: 'chrome_crashpad' },
    300: { ppid: 1, name: 'sleep' }, // orphan left by a renderer
    400: { ppid: 0, name: 'sh' }, // kubectl exec: no parent in the pod
  };
  const { fs, killed } = fakeProc(procs);
  const r = reapOrphans(2, fs);
  assert.deepEqual(killed.sort((a, b) => a - b), [15, 300]);
  assert.equal(r.killed, 2);
  assert.deepEqual(r.unexpected, ['sleep'], 'crashpad is expected, anything else is reported');
  assert.ok(procs[13 as keyof typeof procs] && procs[400 as keyof typeof procs], 'live Chromium and exec processes survive');
});

test('S-375: reaper catches an orphan that forks while being reaped', () => {
  const procs: Record<number, { ppid: number; name: string }> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    500: { ppid: 1, name: 'evil' },
  };
  // Killing 500 "reveals" a child it had just forked, now re-parented to 1.
  const { fs, killed } = fakeProc(procs, (pid) => {
    if (pid === 500) procs[501] = { ppid: 1, name: 'evil' };
  });
  reapOrphans(2, fs);
  assert.deepEqual(killed, [500, 501]);
});

test('S-375: reaper only runs under an init', () => {
  assert.equal(reaperEnabled(2, 1), true, 'Node under tini');
  assert.equal(reaperEnabled(1, 0), false, 'Node is PID 1 itself');
  assert.equal(reaperEnabled(4242, 4000), false, 'local run under a shell');
});

test('S-375: reaper skips zombies and never counts a process twice', () => {
  const procs: Record<number, { ppid: number; name: string; zombie?: boolean }> = {
    1: { ppid: 0, name: 'tini' },
    2: { ppid: 1, name: 'node' },
    600: { ppid: 1, name: 'evil' },
    601: { ppid: 1, name: 'gone', zombie: true },
  };
  const killed: number[] = [];
  const fs: ProcFs = {
    list: () => Object.keys(procs),
    read: (p) => {
      const pid = Number(/\/proc\/(\d+)\//.exec(p)![1]);
      const e = procs[pid];
      return `Name:\t${e.name}\nState:\t${e.zombie ? 'Z (zombie)' : 'S (sleeping)'}\nPPid:\t${e.ppid}\n`;
    },
    // A killed process lingers as a zombie until its parent collects it.
    kill: (pid) => {
      killed.push(pid);
      procs[pid].zombie = true;
    },
  };
  const r = reapOrphans(2, fs);
  assert.deepEqual(killed, [600]);
  assert.equal(r.killed, 1);
});
