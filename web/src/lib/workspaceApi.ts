// S-332: Workspace explorer API client. Thin wrappers over the
// control-plane's /agents/{id}/workspace routes (workspace_files.go).
// Paths are workspace-relative ("notes/plan.md", "" = root).

import { ApiError, apiBaseUrl, apiGet, apiGetBlob, apiPost } from "./api";

export interface WorkspaceEntry {
  readonly name: string;
  readonly type: "dir" | "file" | "symlink";
  readonly size: number;
  readonly mtime: string;
}

export interface WorkspaceListing {
  readonly path: string;
  readonly entries: readonly WorkspaceEntry[];
}

function wsBase(agentId: string): string {
  return `/agents/${agentId}/workspace`;
}

// WS-LEASE: the control-plane answers 202 {status:"waking"} when the
// agent was asleep; it has stamped the browse lease and the operator is
// scaling the pod up. Callers should poll-retry.
export class AgentWakingError extends Error {
  constructor() {
    super("Agent is waking up — just a moment.");
  }
}

export async function listWorkspace(agentId: string, token: string, path = ""): Promise<WorkspaceListing> {
  const res = await apiGet<WorkspaceListing | { status?: string }>(
    `${wsBase(agentId)}?path=${encodeURIComponent(path)}`,
    token,
  );
  if (res && typeof res === "object" && (res as { status?: string }).status === "waking") {
    throw new AgentWakingError();
  }
  return res as WorkspaceListing;
}

export function downloadWorkspaceFile(agentId: string, token: string, path: string): Promise<Blob> {
  return apiGetBlob(`${wsBase(agentId)}/content?path=${encodeURIComponent(path)}`, token);
}

// uploadWorkspaceFile PUTs raw bytes (the endpoint streams the body
// straight into the pod via exec stdin).
export async function uploadWorkspaceFile(
  agentId: string,
  token: string,
  path: string,
  data: Blob,
): Promise<void> {
  const headers: Record<string, string> = {};
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  const response = await fetch(
    `${apiBaseUrl()}${wsBase(agentId)}/content?path=${encodeURIComponent(path)}`,
    { method: "PUT", headers, credentials: "same-origin", body: data },
  );
  if (!response.ok) {
    let message = response.statusText;
    try {
      const parsed = (await response.json()) as { error?: { message?: string } };
      message = parsed?.error?.message ?? message;
    } catch {
      // keep statusText
    }
    throw new ApiError(response.status, message);
  }
}

export function mkdirWorkspace(agentId: string, token: string, path: string): Promise<unknown> {
  return apiPost(`${wsBase(agentId)}/mkdir`, token, { path });
}

export function moveWorkspace(agentId: string, token: string, from: string, to: string): Promise<unknown> {
  return apiPost(`${wsBase(agentId)}/move`, token, { from, to });
}

export function copyWorkspace(agentId: string, token: string, from: string, to: string): Promise<unknown> {
  return apiPost(`${wsBase(agentId)}/copy`, token, { from, to });
}

export async function deleteWorkspace(agentId: string, token: string, path: string): Promise<void> {
  const headers: Record<string, string> = {};
  if (token.trim() !== "") {
    headers.Authorization = `Bearer ${token.trim()}`;
  }
  const response = await fetch(
    `${apiBaseUrl()}${wsBase(agentId)}?path=${encodeURIComponent(path)}`,
    { method: "DELETE", headers, credentials: "same-origin" },
  );
  if (!response.ok && response.status !== 204) {
    let message = response.statusText;
    try {
      const parsed = (await response.json()) as { error?: { message?: string } };
      message = parsed?.error?.message ?? message;
    } catch {
      // keep statusText
    }
    throw new ApiError(response.status, message);
  }
}

// saveWorkspaceBlob triggers a browser download for fetched bytes.
export function saveWorkspaceBlob(filename: string, blob: Blob): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}
