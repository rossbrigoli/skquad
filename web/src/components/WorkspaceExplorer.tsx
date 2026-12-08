"use client";

// S-332: Workspace explorer — a Windows-Explorer-style browser over the
// agent pod's /workspace volume. Left pane is a lazy directory tree,
// right pane lists the current folder (name / size / modified) with a
// toolbar and breadcrumbs. Squad owners can: navigate, create folders
// and files, upload (button or drag-drop), download, rename/move,
// copy/paste, and delete. All operations hit the control-plane's
// workspace endpoints (see control-plane workspace_files.go).

import { useCallback, useEffect, useRef, useState } from "react";
import { ConfirmDialog } from "./ConfirmDialog";
import { Modal } from "./Modal";
import { EmptyState } from "./EmptyState";
import {
  AgentWakingError,
  copyWorkspace,
  deleteWorkspace,
  downloadWorkspaceFile,
  listWorkspace,
  mkdirWorkspace,
  moveWorkspace,
  saveWorkspaceBlob,
  uploadWorkspaceFile,
  type WorkspaceEntry,
} from "../lib/workspaceApi";
import {
  formatWorkspaceMtime,
  formatWorkspaceSize,
  joinWorkspacePath,
  trimWorkspaceSlashes,
  workspaceCrumbs,
  workspaceDirName,
} from "../lib/workspacePaths";

interface Clipboard {
  readonly mode: "copy";
  readonly path: string;
  readonly name: string;
}

type ModalState =
  | { kind: "newFolder" }
  | { kind: "newFile" }
  | { kind: "rename"; original: string }
  | null;

function errMsg(err: unknown, fallback: string): string {
  if (err instanceof Error && err.message !== "") {
    return err.message;
  }
  return fallback;
}

// fire() replaces the `void` operator for intentionally-floating promises
// (SonarQube S3735). All awaited helpers already catch internally, so the
// noop catch only satisfies the floating-promise contract.
function fire(p: Promise<unknown>): void {
  p.catch(() => undefined);
}

export function WorkspaceExplorer({ agentId, token }: { readonly agentId: string; readonly token: string }) {
  const [cwd, setCwd] = useState("");
  const [entries, setEntries] = useState<readonly WorkspaceEntry[]>([]);
  const [selected, setSelected] = useState<WorkspaceEntry | null>(null);
  const [clipboard, setClipboard] = useState<Clipboard | null>(null);
  const [treeOpen, setTreeOpen] = useState<Record<string, boolean>>({});
  const [treeCache, setTreeCache] = useState<Record<string, readonly WorkspaceEntry[]>>({});
  const [modal, setModal] = useState<ModalState>(null);
  const [confirmEntry, setConfirmEntry] = useState<WorkspaceEntry | null>(null);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  const [waking, setWaking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [dragging, setDragging] = useState(false);
  const uploadRef = useRef<HTMLInputElement>(null);

  const load = useCallback(
    async (dir: string) => {
      // No synchronous setState before the first await: the cwd effect
      // calls this, and react-hooks/set-state-in-effect forbids that.
      // WS-LEASE: an asleep agent answers 202 waking; poll-retry while
      // the operator scales its pod up (~3s ticks, ~90s ceiling).
      for (let attempt = 0; ; attempt++) {
        try {
          const listing = await listWorkspace(agentId, token, dir);
          setEntries(listing.entries ?? []);
          setTreeCache((prev) => ({ ...prev, [dir]: listing.entries ?? [] }));
          setError("");
          setWaking(false);
          return;
        } catch (err) {
          if (err instanceof AgentWakingError) {
            if (attempt >= 30) {
              setWaking(false);
              setError("The agent did not finish waking. Try again in a moment.");
              return;
            }
            setWaking(true);
            setError("");
            await new Promise((resolve) => setTimeout(resolve, 3000));
            continue;
          }
          setEntries([]);
          setWaking(false);
          setError(errMsg(err, "Could not list the workspace."));
          return;
        }
      }
    },
    [agentId, token],
  );

  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect -- async listing refresh on navigation (same pattern as AdminBudgetPanel)
    fire(load(cwd));
  }, [cwd, load]);

  // Navigation always clears the selection (kept out of the effect).
  const go = (dir: string) => {
    setSelected(null);
    setCwd(dir);
  };

  const noteOk = (msg: string) => {
    setNote(msg);
    setError("");
  };

  const toggleTree = async (dir: string) => {
    const open = !treeOpen[dir];
    setTreeOpen((prev) => ({ ...prev, [dir]: open }));
    if (open && treeCache[dir] === undefined) {
      try {
        const listing = await listWorkspace(agentId, token, dir);
        setTreeCache((prev) => ({ ...prev, [dir]: listing.entries ?? [] }));
      } catch {
        setTreeCache((prev) => ({ ...prev, [dir]: [] }));
      }
    }
  };

  const openEntry = async (entry: WorkspaceEntry) => {
    if (entry.type === "dir") {
      go(joinWorkspacePath(cwd, entry.name));
      setTreeOpen((prev) => ({ ...prev, [joinWorkspacePath(cwd, entry.name)]: true }));
      return;
    }
    await downloadEntry(entry.name);
  };

  const downloadEntry = async (name: string) => {
    setError("");
    try {
      const blob = await downloadWorkspaceFile(agentId, token, joinWorkspacePath(cwd, name));
      saveWorkspaceBlob(name, blob);
      noteOk(`Downloaded ${name}.`);
    } catch (err) {
      setError(errMsg(err, `Could not download ${name}.`));
    }
  };

  const uploadFiles = async (files: File[]) => {
    if (files.length === 0) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      for (const file of files) {
        await uploadWorkspaceFile(agentId, token, joinWorkspacePath(cwd, file.name), file);
      }
      noteOk(`Uploaded ${files.length} file${files.length === 1 ? "" : "s"}.`);
      await load(cwd);
    } catch (err) {
      setError(errMsg(err, "Upload failed."));
    } finally {
      setBusy(false);
      if (uploadRef.current) {
        uploadRef.current.value = "";
      }
    }
  };

  const runModal = async (m: Exclude<ModalState, null>, name: string, folder: string) => {
    setBusy(true);
    setError("");
    try {
      if (m.kind === "newFolder") {
        await mkdirWorkspace(agentId, token, joinWorkspacePath(cwd, name));
        noteOk(`Created folder ${name}.`);
      } else if (m.kind === "newFile") {
        await uploadWorkspaceFile(agentId, token, joinWorkspacePath(cwd, name), new Blob([]));
        noteOk(`Created file ${name}.`);
      } else {
        const targetDir = folder === workspaceDirName(m.original) ? cwd : folder;
        await moveWorkspace(
          agentId,
          token,
          joinWorkspacePath(cwd, m.original),
          joinWorkspacePath(targetDir === "" ? "" : targetDir, name),
        );
        noteOk(`Moved/renamed ${m.original}.`);
      }
      setModal(null);
      await load(cwd);
    } catch (err) {
      setError(errMsg(err, "Operation failed."));
    } finally {
      setBusy(false);
    }
  };

  const paste = async () => {
    if (clipboard === null) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      await copyWorkspace(agentId, token, clipboard.path, joinWorkspacePath(cwd, clipboard.name));
      noteOk(`Pasted ${clipboard.name}.`);
      setClipboard(null);
      await load(cwd);
    } catch (err) {
      setError(errMsg(err, "Paste failed."));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (entry: WorkspaceEntry) => {
    setBusy(true);
    setError("");
    try {
      await deleteWorkspace(agentId, token, joinWorkspacePath(cwd, entry.name));
      noteOk(`Deleted ${entry.name}.`);
      setSelected(null);
      await load(cwd);
    } catch (err) {
      setError(errMsg(err, `Could not delete ${entry.name}.`));
    } finally {
      setBusy(false);
    }
  };

  const crumbs = workspaceCrumbs(cwd);

  return (
    <section className="panel ws-explorer">
      <div className="ws-layout">
        <nav className="ws-tree" aria-label="Workspace folder tree">
          <WsTreePane
            rootLabel={agentId.length > 10 ? `${agentId.slice(0, 8)}…` : agentId}
            cwd={cwd}
            treeOpen={treeOpen}
            treeCache={treeCache}
            onToggle={(dir) => fire(toggleTree(dir))}
            onOpen={(dir) => go(dir)}
          />
        </nav>
        <section
          className={`ws-main${dragging ? " dragging" : ""}`}
          aria-label="Workspace files — drop files here to upload"
          onDragOver={(e) => {
            e.preventDefault();
            setDragging(true);
          }}
          onDragLeave={() => setDragging(false)}
          onDrop={(e) => {
            e.preventDefault();
            setDragging(false);
            fire(uploadFiles(Array.from(e.dataTransfer.files)));
          }}
        >
          <div className="ws-toolbar">
            <div className="ws-crumbs" aria-label="Workspace path">
              <button type="button" className="ws-crumb" onClick={() => go("")}>
                workspace
              </button>
              {crumbs.map((seg, i) => (
                <span key={`${seg}-${i}`}>
                  <span aria-hidden="true"> / </span>
                  <button
                    type="button"
                    className="ws-crumb"
                    onClick={() => go(crumbs.slice(0, i + 1).join("/"))}
                  >
                    {seg}
                  </button>
                </span>
              ))}
            </div>
            <div className="ws-actions">
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setModal({ kind: "newFolder" })}>
                New folder
              </button>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setModal({ kind: "newFile" })}>
                New file
              </button>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => uploadRef.current?.click()}>
                Upload
              </button>
              <input
                ref={uploadRef}
                type="file"
                multiple
                style={{ display: "none" }}
                aria-label="Upload files"
                onChange={(e) => fire(uploadFiles(Array.from(e.target.files ?? [])))}
              />
              <button
                type="button"
                className="btn btn-sm"
                disabled={selected === null || selected.type !== "file" || busy}
                onClick={() => {
                  if (selected !== null) {
                    fire(downloadEntry(selected.name));
                  }
                }}
              >
                Download
              </button>
              <button
                type="button"
                className="btn btn-sm"
                disabled={selected === null || busy}
                onClick={() => selected !== null && setModal({ kind: "rename", original: selected.name })}
              >
                Rename / move
              </button>
              <button
                type="button"
                className="btn btn-sm"
                disabled={selected === null || busy}
                onClick={() =>
                  selected !== null &&
                  setClipboard({ mode: "copy", path: joinWorkspacePath(cwd, selected.name), name: selected.name })
                }
              >
                Copy
              </button>
              <button type="button" className="btn btn-sm" disabled={clipboard === null || busy} onClick={() => fire(paste())}>
                Paste
              </button>
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={selected === null || busy}
                onClick={() => selected !== null && setConfirmEntry(selected)}
              >
                Delete
              </button>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => fire(load(cwd))}>
                Refresh
              </button>
            </div>
          </div>

          {note ? <div className="notice success">{note}</div> : null}
          {waking ? <div className="notice">Agent is asleep — waking it up, this view refreshes automatically…</div> : null}
          {error ? <div className="notice error">{error}</div> : null}
          {clipboard ? <div className="notice">Clipboard: {clipboard.name} — Paste copies it here.</div> : null}

          {entries.length === 0 ? (
            <EmptyState title="Empty folder" hint="Drop files here, or use New folder / Upload above." />
          ) : (
            <table className="ws-list">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Size</th>
                  <th>Modified</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((entry) => (
                  <tr
                    key={entry.name}
                    className={selected?.name === entry.name ? "selected" : ""}
                    onClick={() => setSelected(entry)}
                    onDoubleClick={() => fire(openEntry(entry))}
                  >
                    <td>
                      <span aria-hidden="true">{entry.type === "dir" ? "📁 " : "📄 "}</span>
                      <span>{entry.name}</span>
                    </td>
                    <td>{entry.type === "dir" ? "—" : formatWorkspaceSize(entry.size)}</td>
                    <td>{formatWorkspaceMtime(entry.mtime)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <p className="ws-hint">Double-click a folder to open it; double-click a file to download it. Drop files anywhere in this pane to upload.</p>
        </section>
      </div>

      {modal !== null ? (
        <WsModalForm
          modal={modal}
          cwd={cwd}
          busy={busy}
          onCancel={() => setModal(null)}
          onSubmit={(name, folder) => void runModal(modal, name, folder)}
        />
      ) : null}

      {confirmEntry !== null ? (
        <ConfirmDialog
          title={`Delete ${confirmEntry.name}?`}
          body={
            confirmEntry.type === "dir"
              ? "The folder and everything inside it will be deleted from the agent workspace."
              : "The file will be deleted from the agent workspace."
          }
          confirmText={confirmEntry.name}
          onConfirm={async () => {
            await remove(confirmEntry);
            setConfirmEntry(null);
          }}
          onClose={() => setConfirmEntry(null)}
        />
      ) : null}
    </section>
  );
}

function WsTreePane({
  rootLabel,
  cwd,
  treeOpen,
  treeCache,
  onToggle,
  onOpen,
}: {
  readonly rootLabel: string;
  readonly cwd: string;
  readonly treeOpen: Record<string, boolean>;
  readonly treeCache: Record<string, readonly WorkspaceEntry[]>;
  readonly onToggle: (dir: string) => void;
  readonly onOpen: (dir: string) => void;
}) {
  const renderDir = (dir: string, label: string, depth: number): React.ReactNode => {
    const open = treeOpen[dir] ?? false;
    const children = treeCache[dir] ?? [];
    const dirs = children.filter((e) => e.type === "dir");
    return (
      <div key={`${dir}|${label}`}>
        <div
          className={`ws-tree-item${cwd === dir ? " active" : ""}`}
          style={{ paddingLeft: `${8 + depth * 14}px` }}
          role="treeitem"
          aria-expanded={open}
          aria-selected={cwd === dir}
          tabIndex={0}
          onClick={() => onOpen(dir)}
          onKeyDown={(e) => {
            // S6852/S1082: treeitems must be focusable and keyboard-operable.
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              onOpen(dir);
            }
          }}
        >
          <button
            type="button"
            className="ws-tree-toggle"
            aria-label={open ? `Collapse ${label}` : `Expand ${label}`}
            onClick={(e) => {
              e.stopPropagation();
              onToggle(dir);
            }}
          >
            {open ? "▾" : "▸"}
          </button>
          <span aria-hidden="true">📁 </span>
          <span className="ws-tree-label">{label}</span>
        </div>
        {open
          ? dirs.map((child) => renderDir(joinWorkspacePath(dir, child.name), child.name, depth + 1))
          : null}
      </div>
    );
  };
  return <div role="tree" aria-label="folders">{renderDir("", rootLabel, 0)}</div>;
}

function modalTitle(modal: Exclude<ModalState, null>): string {
  switch (modal.kind) {
    case "newFolder":
      return "New folder";
    case "newFile":
      return "New file";
    case "rename":
      return "Rename / move";
  }
}

function modalSubmitLabel(modal: Exclude<ModalState, null>): string {
  return modal.kind === "rename" ? "Apply" : "Create";
}

function WsModalForm({
  modal,
  cwd,
  busy,
  onCancel,
  onSubmit,
}: {
  readonly modal: Exclude<ModalState, null>;
  readonly cwd: string;
  readonly busy: boolean;
  readonly onCancel: () => void;
  readonly onSubmit: (name: string, folder: string) => void;
}) {
  const [name, setName] = useState(modal.kind === "rename" ? modal.original : "");
  const [folder, setFolder] = useState(cwd);
  const title = modalTitle(modal);
  const submitLabel = busy ? "Working…" : modalSubmitLabel(modal);
  return (
    <Modal title={title} onClose={onCancel}>
      <label className="field">
        <span>Name</span>
        <input value={name} autoFocus onChange={(e) => setName(e.target.value)} placeholder="e.g. report.md" />
      </label>
      {modal.kind === "rename" ? (
        <label className="field">
          <span>In folder (relative to workspace root; empty = root)</span>
          <input value={folder} onChange={(e) => setFolder(e.target.value)} placeholder="e.g. notes/2026" />
        </label>
      ) : null}
      <div className="modal-foot">
        <button type="button" className="btn" onClick={onCancel} disabled={busy}>
          Cancel
        </button>
        <button
          type="button"
          className="btn btn-primary"
          disabled={busy || name.trim() === "" || name.includes("/")}
          onClick={() => onSubmit(name.trim(), trimWorkspaceSlashes(folder))}
        >
          {submitLabel}
        </button>
      </div>
    </Modal>
  );
}
