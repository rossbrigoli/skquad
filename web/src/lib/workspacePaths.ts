// S-332: pure path helpers for the Workspace explorer. Client paths are
// workspace-relative with "/" separators; "" means the workspace root.
// The server re-canonicalizes everything (path.Clean under /workspace);
// these helpers only build display/UX strings client-side.
//
// Slash trimming uses plain string loops (no regex): the previous
// /^\/+|\/+$/g patterns tripped SonarQube's alternation-precedence rule and
// the ReDoS security hotspots; loops are provably linear-time.

function trimLeadingSlashes(p: string): string {
  let end = 0;
  while (end < p.length && p[end] === "/") {
    end += 1;
  }
  return p.slice(end);
}

function trimTrailingSlashes(p: string): string {
  let end = p.length;
  while (end > 0 && p[end - 1] === "/") {
    end -= 1;
  }
  return p.slice(0, end);
}

export function trimWorkspaceSlashes(p: string): string {
  return trimLeadingSlashes(trimTrailingSlashes(p));
}

export function joinWorkspacePath(cwd: string, name: string): string {
  const base = trimWorkspaceSlashes(cwd);
  const leaf = trimLeadingSlashes(name);
  if (base === "") {
    return leaf;
  }
  return `${base}/${leaf}`;
}

export function workspaceDirName(p: string): string {
  const clean = trimTrailingSlashes(p);
  const idx = clean.lastIndexOf("/");
  return idx === -1 ? "" : clean.slice(0, idx);
}

export function workspaceBaseName(p: string): string {
  const clean = trimTrailingSlashes(p);
  const idx = clean.lastIndexOf("/");
  return idx === -1 ? clean : clean.slice(idx + 1);
}

export function workspaceCrumbs(cwd: string): string[] {
  return cwd.split("/").filter((seg) => seg !== "");
}

export function formatWorkspaceSize(size: number): string {
  if (size < 1024) {
    return `${size} B`;
  }
  const units = ["KB", "MB", "GB", "TB"];
  let value = size;
  let unit = "B";
  for (const u of units) {
    value = value / 1024;
    unit = u;
    if (value < 1024) {
      break;
    }
  }
  return `${value >= 10 ? Math.round(value) : value.toFixed(1)} ${unit}`;
}

export function formatWorkspaceMtime(mtime: string): string {
  if (mtime === "") {
    return "";
  }
  const d = new Date(mtime);
  if (Number.isNaN(d.getTime())) {
    return mtime;
  }
  return d.toLocaleString();
}
