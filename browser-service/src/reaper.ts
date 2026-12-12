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
 *   - a descendant of Node (Playwright spawns each Chromium as Node's child);
 *   - the Chromium crashpad handler: it double-forks to PID 1, so it is NOT
 *     under Node, but it is exempted by exact exe-path match (see
 *     crashpadExePath). The handler cannot be removed from the image (a
 *     missing or replaced binary makes Chromium abort at launch, S-383) and
 *     cannot be flag-disabled (--disable-crashpad-for-testing aborts every
 *     network request; --disable-crash-reporter is ignored by this build).
 *     It dies with its browser via --monitor-self, so it never outlives an
 *     instance. Exemption is by /proc/<pid>/exe, not by name: a process
 *     merely named chrome_crashpad is still an orphan and still killed.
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
 * BEST EFFORT, NOT A BOUNDARY. A process of the same uid in the same PID
 * namespace can outrun a /proc-based reaper, and adversarial review showed
 * it (S-375 step 2, third pass):
 *   - processes that PTRACE_SEIZE each other turn SIGSTOP into a stop the
 *     peer handles, and fork away before the SIGKILL;
 *   - a fork-then-exit "pid hopper" is never seen alive by a snapshot;
 *   - any renderer can SIGSTOP Node itself (the liveness probe then restarts
 *     the container);
 *   - if Node dies between the SIGSTOP and the SIGKILL, the frozen targets
 *     survive as stopped orphans until the container restarts.
 * This removes ordinary leftovers and anything that is not built to evade
 * it. The real fix is a kernel boundary per agent or session (separate
 * pods, or Chromium's own sandbox): see docs/security-threat-model.md §5.
 * Also: /proc gives no handle on a process, so a pid reused between the
 * scan and the signal could be hit.
 */

import fs from 'node:fs';
import path from 'node:path';

export interface ReapResult {
  killed: number;
  /** comm names of the killed processes (all unexpected). */
  comms: string[];
}

export interface ProcFs {
  list(): string[];
  read(path: string): string;
  readlink(path: string): string;
  signal(pid: number, sig: 'SIGSTOP' | 'SIGKILL'): void;
}

const realProc: ProcFs = {
  list: () => fs.readdirSync('/proc').filter((x) => /^\d+$/.test(x)),
  read: (p) => fs.readFileSync(p, 'utf8'),
  readlink: (p) => fs.readlinkSync(p),
  signal: (pid, sig) => process.kill(pid, sig),
};

/**
 * S-383: the crashpad handler that belongs to the bundled Chromium, resolved
 * to the same real path /proc/<pid>/exe reports. Null when it cannot be
 * resolved — then nothing is exempt and the reaper stays strict.
 */
export function crashpadExePath(env: NodeJS.ProcessEnv = process.env): string | null {
  const exe = env.BROWSER_EXECUTABLE || 'chromium';
  try {
    return path.join(path.dirname(fs.realpathSync(exe)), 'chrome_crashpad_handler');
  } catch {
    return null;
  }
}

export interface ProcInfo {
  pid: number;
  ppid: number;
  state: string;
  threads: number;
  comm: string;
}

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

/** Every pid in the subtrees under `roots` (roots included), skipping `skip`'s subtree. */
export function subtree(snap: Map<number, ProcInfo>, roots: number[], skip = -1): Set<number> {
  const children = new Map<number, number[]>();
  for (const p of snap.values()) {
    const list = children.get(p.ppid);
    if (list) list.push(p.pid);
    else children.set(p.ppid, [p.pid]);
  }
  const out = new Set<number>();
  const queue = roots.filter((r) => r !== skip);
  while (queue.length > 0) {
    const pid = queue.pop()!;
    if (out.has(pid)) continue;
    out.add(pid);
    for (const c of children.get(pid) ?? []) if (c !== skip) queue.push(c);
  }
  return out;
}

/**
 * Orphans: every process under PID 1 outside Node's subtree, found top-down
 * (no depth limit). kubectl exec trees hang off PPid 0, not PID 1, so they
 * are not reached. A process whose parent vanished between the listing and
 * the read is not reached either; the next pass sees it under PID 1.
 */
export function orphansOf(snap: Map<number, ProcInfo>, self: number): Set<number> {
  const out = subtree(snap, [1], self);
  out.delete(1);
  return out;
}

/**
 * Freeze every process `select` picks, rescanning until no new one appears,
 * then kill them all. Returns the processes killed.
 */
export function freezeAndKill(
  procfs: ProcFs,
  select: (snap: Map<number, ProcInfo>) => Set<number>,
): ProcInfo[] {
  const stopped = new Map<number, ProcInfo>();
  for (let pass = 0; pass < 64; pass++) {
    const snap = snapshot(procfs);
    const targets = select(snap);
    let fresh = 0;
    for (const p of snap.values()) {
      if (stopped.has(p.pid) || isDeadZombie(p) || !targets.has(p.pid)) continue;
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
export function reapOrphans(
  self = process.pid,
  procfs: ProcFs = realProc,
  exemptExe: string | null = crashpadExePath(),
): ReapResult {
  const killed = freezeAndKill(procfs, (snap) => {
    const out = orphansOf(snap, self);
    if (exemptExe) {
      for (const pid of [...out]) {
        try {
          if (procfs.readlink(`/proc/${pid}/exe`) === exemptExe) out.delete(pid);
        } catch {
          /* exited, or exe unreadable: stays an orphan */
        }
      }
    }
    return out;
  });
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
  return freezeAndKill(procfs, (snap) => {
    for (const p of snap.values()) {
      if (roots.has(p.pid) || p.ppid !== self) continue;
      try {
        if (procfs.read(`/proc/${p.pid}/cmdline`).split('\0').includes(tag)) roots.add(p.pid);
      } catch {
        /* exited */
      }
    }
    return subtree(snap, [...roots].filter((r) => snap.has(r)));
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
