"use client";

// S-332: Workspace explorer — a file browser over the agent pod's
// /workspace volume. S-443: one pane on the UI v3 design system. A path
// bar with the folder actions, then the current folder as a framed table
// (name / size / modified) whose rows carry their own actions. The
// folder tree pane is gone: the path bar and the up row navigate.
// Squad owners can: navigate, create folders and files, upload (button
// or drag-drop), download, rename/move, copy/paste, and delete. All
// operations hit the control-plane's workspace endpoints (see
// control-plane workspace_files.go).

import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { Loading } from "./Loading";
import { ConfirmDialog } from "./ConfirmDialog";
import { Modal } from "./Modal";
import { EmptyState } from "./EmptyState";
import {
  IconArrowUp,
  IconClipboard,
  IconCopy,
  IconDownload,
  IconFile,
  IconFilePlus,
  IconFolder,
  IconFolderPlus,
  IconHome,
  IconPencil,
  IconRefresh,
  IconTrash,
  IconUpload,
} from "./icons";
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

export function WorkspaceExplorer({
  agentId,
  token,
  ownerOnly = false,
}: {
  readonly agentId: string;
  readonly token: string;
  // S-455: the workspace file API is squad-owner only. For a viewer who
  // is not the owner (a platform admin on someone else's squad) the
  // explorer lists nothing and shows a plain notice instead of a 403
  // and write buttons that would fail.
  readonly ownerOnly?: boolean;
}) {
  const [cwd, setCwd] = useState("");
  // A pending folder listing is distinct from a known empty folder.
  const [entries, setEntries] = useState<readonly WorkspaceEntry[] | null>(null);
  const [clipboard, setClipboard] = useState<Clipboard | null>(null);
  const [modal, setModal] = useState<ModalState>(null);
  const [confirmEntry, setConfirmEntry] = useState<WorkspaceEntry | null>(null);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  const [waking, setWaking] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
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
          setEntries(sortWorkspaceEntries(listing.entries ?? []));
          setError("");
          setWaking(false);
          return;
        } catch (err) {
          if (err instanceof AgentWakingError) {
            if (attempt >= 30) {
              setWaking(false);
              setEntries([]);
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
    if (ownerOnly) return;
    // eslint-disable-next-line react-hooks/set-state-in-effect -- async listing refresh on navigation (same pattern as AdminBudgetPanel)
    fire(load(cwd));
  }, [cwd, load, ownerOnly]);

  const refresh = async () => {
    setRefreshing(true);
    try {
      await load(cwd);
    } finally {
      setRefreshing(false);
    }
  };

  const go = (dir: string) => {
    setNote("");
    if (dir !== cwd) setEntries(null);
    setCwd(dir);
  };

  const noteOk = (msg: string) => {
    setNote(msg);
    setError("");
  };

  const openEntry = async (entry: WorkspaceEntry) => {
    if (entry.type === "dir") {
      go(joinWorkspacePath(cwd, entry.name));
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
      await load(cwd);
    } catch (err) {
      setError(errMsg(err, `Could not delete ${entry.name}.`));
    } finally {
      setBusy(false);
    }
  };

  if (ownerOnly) {
    return (
      <section className="ws-explorer">
        <WsNotices note="" error="" clipboard={null} onClearClipboard={() => setClipboard(null)} ownerOnly />
      </section>
    );
  }

  const crumbs = workspaceCrumbs(cwd);
  const parent = crumbs.slice(0, -1).join("/");

  return (
    <section className="ws-explorer">
      <div className="ws-bar">
        <WsPathBar cwd={cwd} crumbs={crumbs} onGo={go} />
        <div className="ws-actions">
          {busy && !modal && !confirmEntry && !waking && <Loading compact label="Working…" />}
          {clipboard ? (
            <button type="button" className="btn" disabled={busy} onClick={() => fire(paste())}>
              <IconClipboard />
              Paste
            </button>
          ) : null}
          <button type="button" className="btn btn-ghost ws-icon-btn" disabled={busy || refreshing} onClick={() => fire(refresh())} aria-label="Refresh" title="Refresh">
            {refreshing && !waking && entries !== null ? <Loading compact label="Refreshing…" /> : <IconRefresh />}
          </button>
          <button type="button" className="btn" disabled={busy} onClick={() => setModal({ kind: "newFolder" })}>
            <IconFolderPlus />
            New folder
          </button>
          <button type="button" className="btn" disabled={busy} onClick={() => setModal({ kind: "newFile" })}>
            <IconFilePlus />
            New file
          </button>
          <button type="button" className="btn btn-primary" disabled={busy} onClick={() => uploadRef.current?.click()}>
            <IconUpload />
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
        </div>
      </div>

      <WsNotices
        note={note}
        error={error}
        clipboard={clipboard}
        onClearClipboard={() => setClipboard(null)}
      />

      <section
        className={`table-frame ws-frame${dragging ? " dragging" : ""}`}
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
        <WsBody loading={waking || entries === null} waking={waking} empty={entries?.length === 0 && cwd === ""}>
          <WsTable cwd={cwd} crumbs={crumbs} parent={parent} entries={entries ?? []} onGo={go}>
            {(entry) => (
              <WsRow
                key={entry.name}
                entry={entry}
                busy={busy}
                onOpen={() => fire(openEntry(entry))}
                onDownload={() => fire(downloadEntry(entry.name))}
                onRename={() => setModal({ kind: "rename", original: entry.name })}
                onCopy={() => {
                  setClipboard({ mode: "copy", path: joinWorkspacePath(cwd, entry.name), name: entry.name });
                  setNote("");
                }}
                onDelete={() => setConfirmEntry(entry)}
              />
            )}
          </WsTable>
        </WsBody>
        {dragging ? (
          <div className="ws-drop" aria-hidden="true">
            <IconUpload size={22} />
            Drop to upload into {cwd === "" ? "workspace" : crumbs[crumbs.length - 1]}
          </div>
        ) : null}
      </section>
      <p className="ws-hint">Open a folder or download a file by clicking its name. Drop files anywhere on the list to upload them here.</p>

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
          body={deleteConfirmBody(confirmEntry)}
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

// sortWorkspaceEntries lists folders first, then files, each by name.
function sortWorkspaceEntries(entries: readonly WorkspaceEntry[]): WorkspaceEntry[] {
  return [...entries].sort((a, b) => {
    if (a.type !== b.type) return a.type === "dir" ? -1 : 1;
    return a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });
  });
}

// WsPathBar: the breadcrumb path, from the workspace root to cwd.
function WsPathBar({
  cwd,
  crumbs,
  onGo,
}: {
  readonly cwd: string;
  readonly crumbs: readonly string[];
  readonly onGo: (dir: string) => void;
}) {
  return (
    <nav className="ws-path" aria-label="Workspace path">
      <button
        type="button"
        className="ws-crumb ws-crumb-root"
        onClick={() => onGo("")}
        aria-current={cwd === "" ? "page" : undefined}
      >
        <IconHome />
        <span>workspace</span>
      </button>
      {crumbs.map((seg, i) => (
        <span key={`${seg}-${i}`} className="ws-crumb-step">
          <span className="ws-crumb-sep" aria-hidden="true">/</span>
          <button
            type="button"
            className="ws-crumb"
            aria-current={i === crumbs.length - 1 ? "page" : undefined}
            onClick={() => onGo(crumbs.slice(0, i + 1).join("/"))}
          >
            {seg}
          </button>
        </span>
      ))}
    </nav>
  );
}

// WsNotices: the owner-only notice (S-455), the success note, the error,
// and the copied-entry notice with its Clear button. Waking shows in the
// frame (WsLoader).
function WsNotices({
  note,
  error,
  clipboard,
  onClearClipboard,
  ownerOnly = false,
}: {
  readonly note: string;
  readonly error: string;
  readonly clipboard: Clipboard | null;
  readonly onClearClipboard: () => void;
  readonly ownerOnly?: boolean;
}) {
  return (
    <>
      {ownerOnly ? (
        <div className="notice workspace-owner-only">Only the squad owner can open this agent&apos;s workspace files.</div>
      ) : null}
      {note ? <div className="notice success">{note}</div> : null}
      {error ? <div className="notice error">{error}</div> : null}
      {clipboard ? (
        <div className="notice ws-clipboard">
          <span>
            <strong>{clipboard.name}</strong> is copied. Open the folder you want and choose Paste.
          </span>
          <button type="button" className="btn btn-sm btn-ghost" onClick={onClearClipboard}>
            Clear
          </button>
        </div>
      ) : null}
    </>
  );
}

// WsTable: the listing table, with an Up row below the root and an
// empty-folder row; children renders each entry's row.
function WsTable({
  cwd,
  crumbs,
  parent,
  entries,
  onGo,
  children,
}: {
  readonly cwd: string;
  readonly crumbs: readonly string[];
  readonly parent: string;
  readonly entries: readonly WorkspaceEntry[];
  readonly onGo: (dir: string) => void;
  readonly children: (entry: WorkspaceEntry) => ReactNode;
}) {
  return (
    <table className="data-table ws-list">
      <thead>
        <tr>
          <th>Name</th>
          <th className="num">Size</th>
          <th>Modified</th>
          <th className="ws-col-actions">
            <span className="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {cwd === "" ? null : (
          <tr className="ws-up" onDoubleClick={() => onGo(parent)}>
            <td colSpan={4}>
              <button type="button" className="ws-name" onClick={() => onGo(parent)}>
                <span className="ws-kind">
                  <IconArrowUp />
                </span>
                <span>Up to {parent === "" ? "workspace" : crumbs[crumbs.length - 2]}</span>
              </button>
            </td>
          </tr>
        )}
        {entries.map(children)}
        {entries.length === 0 ? (
          <tr className="ws-empty-row">
            <td colSpan={4}>This folder is empty. Drop files here to upload them.</td>
          </tr>
        ) : null}
      </tbody>
    </table>
  );
}

function deleteConfirmBody(entry: WorkspaceEntry): string {
  return entry.type === "dir"
    ? "The folder and everything inside it will be deleted from the agent workspace."
    : "The file will be deleted from the agent workspace.";
}

function WsRow({
  entry,
  busy,
  onOpen,
  onDownload,
  onRename,
  onCopy,
  onDelete,
}: {
  readonly entry: WorkspaceEntry;
  readonly busy: boolean;
  readonly onOpen: () => void;
  readonly onDownload: () => void;
  readonly onRename: () => void;
  readonly onCopy: () => void;
  readonly onDelete: () => void;
}) {
  const isDir = entry.type === "dir";
  return (
    <tr onDoubleClick={onOpen}>
      <td className="ws-name-cell">
        <button
          type="button"
          className="ws-name"
          onClick={onOpen}
          title={isDir ? `Open ${entry.name}` : `Download ${entry.name}`}
        >
          <span className={`ws-kind${isDir ? " is-dir" : ""}`}>{isDir ? <IconFolder /> : <IconFile />}</span>
          <span className="ws-name-text">{entry.name}</span>
        </button>
      </td>
      <td className="num ws-meta">{isDir ? "—" : formatWorkspaceSize(entry.size)}</td>
      <td className="ws-meta">{formatWorkspaceMtime(entry.mtime)}</td>
      <td className="ws-col-actions">
        <div className="ws-row-actions">
          {/* Folders have no download: a spacer keeps the columns aligned. */}
          {isDir ? <span className="ws-icon-spacer" aria-hidden="true" /> : (
            <button type="button" className="btn btn-ghost ws-icon-btn" disabled={busy} onClick={onDownload} aria-label={`Download ${entry.name}`} title="Download">
              <IconDownload />
            </button>
          )}
          <button type="button" className="btn btn-ghost ws-icon-btn" disabled={busy} onClick={onRename} aria-label={`Rename or move ${entry.name}`} title="Rename or move">
            <IconPencil />
          </button>
          <button type="button" className="btn btn-ghost ws-icon-btn" disabled={busy} onClick={onCopy} aria-label={`Copy ${entry.name}`} title="Copy">
            <IconCopy />
          </button>
          <button type="button" className="btn btn-ghost ws-icon-btn ws-danger" disabled={busy} onClick={onDelete} aria-label={`Delete ${entry.name}`} title="Delete">
            <IconTrash />
          </button>
        </div>
      </td>
    </tr>
  );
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
  const submitLabel = busy ? <Loading>Working…</Loading> : modalSubmitLabel(modal);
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

// The listing area: the loader while the agent wakes or the folder loads,
// the empty state for an empty workspace root, else the table (children).
export function WsBody({
  loading,
  waking,
  empty,
  children,
}: Readonly<{ loading: boolean; waking: boolean; empty: boolean; children: ReactNode }>) {
  if (loading) return <WsLoader waking={waking} />;
  if (empty) return <EmptyState title="Empty folder" hint="Drop files here, or use New folder and Upload above." />;
  return <>{children}</>;
}

// S-473: show elapsed time while waiting for the agent to wake.
export function WsLoader({ waking }: { readonly waking: boolean }) {
  const [seconds, setSeconds] = useState(0);
  useEffect(() => {
    const timer = window.setInterval(() => setSeconds((s) => s + 1), 1000);
    return () => window.clearInterval(timer);
  }, []);
  return (
    <div className="ws-loader">
      <Loading>
        <span className="ws-loader-text">
          <strong>{waking ? "Waking the agent up…" : "Loading files…"}</strong>
          {waking ? (
            <span className="ws-loader-hint">
              The agent was stopped to save resources. Its files usually appear within a minute.
              {seconds > 0 ? <span aria-hidden="true"> {`${seconds}s`}</span> : null}
            </span>
          ) : null}
        </span>
      </Loading>
    </div>
  );
}
