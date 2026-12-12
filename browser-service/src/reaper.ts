/**
 * Orphan reaper (S-375 step 2).
 *
 * Chromium runs without its sandbox, so native code in a renderer can start
 * processes of its own (fork + setsid) that outlive the browser instance.
 * They are re-parented to PID 1 (tini) and would otherwise stay in the pod,
 * next to the browsers that serve later sessions. Under tini every
 * legitimate long-lived process is Node itself or a descendant of Node
 * (Playwright spawns Chromium as Node's child), except Chromium's crashpad
 * handlers, which double-fork to PID 1 and are harmless to kill (crash
 * reporting is off; tested). So: kill every child of PID 1 except Node.
 *
 * kubectl exec processes have no parent inside the pod's PID namespace
 * (PPid 0), so the drill and operator execs are left alone.
 *
 * Only enabled when Node runs under an init as PID 1 (process.ppid === 1).
 * When Node is PID 1 itself (older images, local runs) it cannot tell its
 * own Chromium from orphans, so it does nothing.
 */

import fs from 'node:fs';

export interface ReapResult {
  killed: number;
  /** comm names of killed processes other than crashpad handlers. */
  unexpected: string[];
}

export interface ProcFs {
  list(): string[];
  read(path: string): string;
  kill(pid: number): void;
}

const realProc: ProcFs = {
  list: () => fs.readdirSync('/proc').filter((x) => /^\d+$/.test(x)),
  read: (p) => fs.readFileSync(p, 'utf8'),
  kill: (pid) => process.kill(pid, 'SIGKILL'),
};

export function reaperEnabled(pid = process.pid, ppid = process.ppid): boolean {
  return pid !== 1 && ppid === 1;
}

/**
 * Kill every child of PID 1 except `self`. Repeats a few passes so an
 * orphan that forks while being scanned is caught too.
 */
export function reapOrphans(self = process.pid, procfs: ProcFs = realProc): ReapResult {
  const result: ReapResult = { killed: 0, unexpected: [] };
  const done = new Set<number>();
  for (let pass = 0; pass < 5; pass++) {
    let found = 0;
    for (const p of procfs.list()) {
      const pid = Number(p);
      if (pid === 1 || pid === self || done.has(pid)) continue;
      let status: string;
      try {
        status = procfs.read(`/proc/${p}/status`);
      } catch {
        continue; // exited
      }
      const ppid = Number(/^PPid:\s+(\d+)/m.exec(status)?.[1] ?? -1);
      if (ppid !== 1) continue;
      // Already dead, waiting for tini to collect it.
      if (/^State:\s+Z/m.test(status)) continue;
      const comm = (/^Name:\s+(.*)$/m.exec(status)?.[1] ?? '?').trim();
      try {
        procfs.kill(pid);
      } catch {
        continue; // exited, or not ours
      }
      done.add(pid);
      found += 1;
      result.killed += 1;
      if (!comm.startsWith('chrome_crashpad')) result.unexpected.push(comm);
    }
    if (found === 0) break;
  }
  return result;
}

/** reapOrphans() with logging; a no-op when not under an init. */
export function reapAndLog(): void {
  if (!reaperEnabled()) return;
  let r: ReapResult;
  try {
    r = reapOrphans();
  } catch {
    return;
  }
  if (r.unexpected.length > 0) {
    // Something other than Chromium's crashpad handler outlived its parent:
    // a likely sign of native code from a compromised renderer.
    // eslint-disable-next-line no-console
    console.warn(
      JSON.stringify({
        level: 'warn',
        msg: 'orphan_processes_killed',
        killed: r.killed,
        unexpected: r.unexpected.slice(0, 20).map((c) => c.slice(0, 32)),
      }),
    );
  }
}
