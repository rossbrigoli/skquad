/**
 * Orphan reaper (S-375 step 2).
 *
 * Chromium runs without its sandbox, so native code in a renderer can start
 * processes of its own (fork + setsid) that outlive the browser instance.
 * They are re-parented to PID 1 (tini) and would otherwise stay in the pod,
 * next to the browsers that serve later sessions.
 *
 * Under tini, every legitimate process in the pod's PID namespace is one of:
 *   - PID 1 (tini) or Node itself;
 *   - a descendant of Node (Playwright spawns each Chromium as Node's child,
 *     and Chromium's crashpad handler, which would double-fork to PID 1, is
 *     disabled with --disable-crashpad-for-testing, see browser.ts);
 *   - a kubectl exec process or its descendant: those have no parent inside
 *     the namespace (PPid 0), so the drill's execs are left alone.
 * Anything else descends from PID 1 without passing through Node. It is an
 * orphan, it is killed, and it is always logged, because nothing legitimate
 * produces one.
 *
 * Killing is freeze-then-kill: every target is sent SIGSTOP, the tree is
 * scanned again until no new target appears (a target cannot fork once
 * stopped), then all of them get SIGKILL. A plain kill loop misses children
 * of a dying process (they are re-parented only once its exit completes)
 * and a process that keeps forking.
 *
 * Only enabled when Node runs under an init as PID 1 (process.ppid === 1).
 * When Node is PID 1 itself (older images, local runs) it cannot tell its
 * own Chromium from orphans, so it does nothing.
 *
 * Limitation: /proc gives no handle on a process, so a pid that exits and is
 * reused between the scan and the signal could be hit. With pid_max in the
 * millions and the scan taking milliseconds this needs a full pid wrap.
 */

import fs from 'node:fs';

export interface ReapResult {
  killed: number;
  /** comm names of the killed processes (all unexpected). */
  comms: string[];
}

export interface ProcFs {
  list(): string[];
  read(path: string): string;
  signal(pid: number, sig: 'SIGSTOP' | 'SIGKILL'): void;
}

export interface ProcInfo {
  pid: number;
  ppid: number;
  state: string;
  threads: number;
  comm: string;
}

const realProc: ProcFs = {
  list: () => fs.readdirSync('/proc').filter((x) => /^\d+$/.test(x)),
  read: (p) => fs.readFileSync(p, 'utf8'),
  signal: (pid, sig) => process.kill(pid, sig),
};

export function reaperEnabled(pid = process.pid, ppid = process.ppid): boolean {
  return pid !== 1 && ppid === 1;
}

export function snapshot(procfs: ProcFs): Map<number, ProcInfo> {
  const out = new Map<number, ProcInfo>();
  for (const p of procfs.list()) {
    let status: string;
    try {
      status = procfs.read(`/proc/${p}/status`);
    } catch {
      continue; // exited
    }
    out.set(Number(p), {
      pid: Number(p),
      ppid: Number(/^PPid:\s+(\d+)/m.exec(status)?.[1] ?? -1),
      state: /^State:\s+(\S)/m.exec(status)?.[1] ?? '?',
      threads: Number(/^Threads:\s+(\d+)/m.exec(status)?.[1] ?? 1),
      comm: (/^Name:\s+(.*)$/m.exec(status)?.[1] ?? '?').trim(),
    });
  }
  return out;
}

/**
 * A process that has fully exited and waits for its parent to collect it.
 * A thread-group leader whose main thread exited also shows State Z, but
 * its other threads still run: that one is NOT dead and must be killed.
 */
function isDeadZombie(p: ProcInfo): boolean {
  return p.state === 'Z' && p.threads <= 1;
}

/** The pids from `p` up to the root of its tree, `p` first. */
function ancestry(snap: Map<number, ProcInfo>, p: ProcInfo): number[] {
  const chain = [p.pid];
  let cur = p.ppid;
  for (let i = 0; i < 4096 && cur > 0; i++) {
    chain.push(cur);
    const next = snap.get(cur);
    if (!next) break;
    cur = next.ppid;
  }
  return chain;
}

/** An orphan: its ancestry reaches PID 1 without passing through `self`. */
export function isOrphan(snap: Map<number, ProcInfo>, p: ProcInfo, self: number): boolean {
  if (p.pid === 1 || p.pid === self) return false;
  const chain = ancestry(snap, p);
  if (chain.includes(self)) return false;
  return chain[chain.length - 1] === 1;
}

/**
 * Freeze every process `select` picks, rescanning until no new one appears,
 * then kill them all. Returns the processes killed.
 */
export function freezeAndKill(
  procfs: ProcFs,
  select: (snap: Map<number, ProcInfo>, p: ProcInfo) => boolean,
): ProcInfo[] {
  const stopped = new Map<number, ProcInfo>();
  for (let pass = 0; pass < 64; pass++) {
    const snap = snapshot(procfs);
    let fresh = 0;
    for (const p of snap.values()) {
      if (stopped.has(p.pid) || isDeadZombie(p) || !select(snap, p)) continue;
      try {
        procfs.signal(p.pid, 'SIGSTOP');
      } catch {
        continue; // exited, or not ours
      }
      stopped.set(p.pid, p);
      fresh += 1;
    }
    if (fresh === 0) break;
  }
  for (const pid of stopped.keys()) {
    try {
      procfs.signal(pid, 'SIGKILL');
    } catch {
      /* already gone */
    }
  }
  return [...stopped.values()];
}

/** Kill every orphan (see the header) in the pod's PID namespace. */
export function reapOrphans(self = process.pid, procfs: ProcFs = realProc): ReapResult {
  const killed = freezeAndKill(procfs, (snap, p) => isOrphan(snap, p, self));
  return { killed: killed.length, comms: killed.map((p) => p.comm) };
}

/**
 * Kill a browser instance's whole process tree: Node's child whose command
 * line carries the argument `tag`, and every descendant of it. Used when a
 * browser does not close in time (for example after a renderer stopped it
 * with SIGSTOP). Returns how many processes were killed.
 */
export function killInstanceTree(tag: string, self = process.pid, procfs: ProcFs = realProc): number {
  const roots = new Set<number>();
  const isRoot = (p: ProcInfo): boolean => {
    if (roots.has(p.pid)) return true;
    if (p.ppid !== self) return false;
    try {
      if (!procfs.read(`/proc/${p.pid}/cmdline`).split('\0').includes(tag)) return false;
    } catch {
      return false;
    }
    roots.add(p.pid);
    return true;
  };
  return freezeAndKill(procfs, (snap, p) => {
    if (isRoot(p)) return true;
    // A descendant: some ancestor between it and Node is a root.
    const chain = ancestry(snap, p);
    const at = chain.indexOf(self);
    return chain.slice(1, at === -1 ? chain.length : at).some((pid) => {
      const a = snap.get(pid);
      return a !== undefined && isRoot(a);
    });
  }).length;
}

let reaping = false;

/** reapOrphans() with logging; a no-op when not under an init. */
export function reapAndLog(): void {
  if (!reaperEnabled() || reaping) return;
  reaping = true;
  let r: ReapResult;
  try {
    r = reapOrphans();
  } catch {
    return;
  } finally {
    reaping = false;
  }
  if (r.killed > 0) {
    // Nothing legitimate leaves an orphan: a likely sign of native code
    // from a compromised renderer (or a process left behind by a kubectl
    // exec).
    // eslint-disable-next-line no-console
    console.warn(
      JSON.stringify({
        level: 'warn',
        msg: 'orphan_processes_killed',
        killed: r.killed,
        comms: r.comms.slice(0, 20).map((c) => c.slice(0, 32)),
      }),
    );
  }
}
