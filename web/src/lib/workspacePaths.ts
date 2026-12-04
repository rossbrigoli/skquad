// S-332: pure path helpers for the Workspace explorer. Client paths are
// workspace-relative with "/" separators; "" means the workspace root.
// The server re-canonicalizes everything (path.Clean under /workspace);
// these helpers only build display/UX strings client-side.

export function joinWorkspacePath(cwd: string, name: string): string {
  const base = cwd.replace(/^\/+|\/+$/g, "");
  const leaf = name.replace(/^\/+/, "");
  if (base === "") {
    return leaf;
  }
  return `${base}/${leaf}`;
}

export function workspaceDirName(p: string): string {
  const clean = p.replace(/\/+$/g, "");
  const idx = clean.lastIndexOf("/");
  return idx === -1 ? "" : clean.slice(0, idx);
}

export function workspaceBaseName(p: string): string {
  const clean = p.replace(/\/+$/g, "");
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
