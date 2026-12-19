"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { Suspense, useState, useRef, type DragEvent } from "react";
import { EmptyState } from "../../../../components/EmptyState";
import { Loading } from "../../../../components/Loading";
import { Modal, ModalForm } from "../../../../components/Modal";
import { StatusChip } from "../../../../components/StatusChip";
import { useApi } from "../../../../lib/useApi";
import { useCreationPanel } from "../../../../lib/useCreationPanel";
import { useAuth } from "../../../../lib/auth";
import { assigneeOption } from "../../../../lib/agentLlm";
import { apiPatch, apiPost, apiUploadImage, type Agent, type BoardPayload, type Squad, type Task, type TaskStatus } from "../../../../lib/api";
import { validateImageFile } from "../../../../lib/uploads";
import { formatRelativeTime, leaseState } from "../../../../lib/format";
import { formatTaskRef } from "../../../../lib/taskRef";
import { taskStatus } from "../../../../lib/status";
import {
  boardColumnsFromOperatingModel,
  moveColumn,
  visibleColumns,
  type BoardColumnConfig,
} from "../../../../lib/boardColumns";
import { Select } from "../../../../components/Select";

// S-304: the ids of a column's tasks in effective order — the
// control-plane `position` field (lowest first = highest pickup
// priority). Exported for tests.
export function orderedIdsFor(status: TaskStatus, tasks: Task[]): string[] {
  return tasks
    .filter((t) => t.status === status)
    .slice()
    .sort((a, b) => (a.position ?? 0) - (b.position ?? 0))
    .map((t) => t.id);
}

export function orderedTasksFor(status: TaskStatus, tasks: Task[], columnOrder: Record<string, string[]>): Task[] {
  const byId = new Map(tasks.filter((t) => t.status === status).map((t) => [t.id, t]));
  const order = columnOrder[status];
  if (!order || order.length === 0) {
    return tasks
      .filter((t) => t.status === status)
      .slice()
      .sort((a, b) => (a.position ?? 0) - (b.position ?? 0));
  }
  const out: Task[] = [];
  for (const id of order) {
    const t = byId.get(id);
    if (t) {
      out.push(t);
      byId.delete(id);
    }
  }
  // Anything the optimistic order doesn't know about lands at the end.
  for (const t of byId.values()) out.push(t);
  return out;
}

export default function SquadBoardPage() {
  return (
    <Suspense fallback={<Loading block>Loading board…</Loading>}>
      <BoardContent />
    </Suspense>
  );
}

function BoardContent() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const { token } = useAuth();
  const squads = useApi<Squad[]>("/squads");
  const board = useApi<BoardPayload>(`/squads/${squadId}/board`, 15000);
  const agents = useApi<Agent[]>(`/squads/${squadId}/agents`, 30000);
  const taskPanel = useCreationPanel("assign");
  const [addingTo, setAddingTo] = useState<TaskStatus>("todo");
  const [configuring, setConfiguring] = useState(false);
  const [dragOver, setDragOver] = useState<TaskStatus | null>(null);
  // S-304: intra-column drag reordering. The card currently being
  // dragged, and the column whose optimistic order we've mutated (so a
  // failed PUT can be rolled back by the next board refresh).
  const [draggingTaskId, setDraggingTaskId] = useState<string | null>(null);
  // Optimistic per-column task order, keyed by status. Empty = use the
  // server order. Cleared on every board refresh.
  const [columnOrder, setColumnOrder] = useState<Record<string, string[]>>({});

  const squad = (squads.data || []).find((s) => s.id === squadId);
  const tasks = board.data?.tasks || [];
  const agentItems = agents.data || [];
  const columns = visibleColumns(boardColumnsFromOperatingModel(squad?.operating_model));
  const agentName = (id?: string) =>
    agentItems.find((a) => a.id === id)?.name ?? (id ? id.slice(0, 8) : "unassigned");

  function addTask(status: TaskStatus) {
    setAddingTo(status);
    taskPanel.show();
  }

  async function moveTask(taskId: string, status: TaskStatus) {
    await apiPost(`/tasks/${taskId}/move`, token, { status });
    board.refresh();
  }

  // S-304: persist a column's new vertical order. The order IS the
  // pickup priority: the control plane claims the lowest-positioned
  // to-do task first (dependency-blocked tasks are still skipped). Optimistic — the
  // UI already shows the new order; a failed PUT surfaces a notice and
  // the next poll restores the server truth.
  const [orderError, setOrderError] = useState("");
  async function persistColumnOrder(status: TaskStatus, orderedIDs: string[]) {
    try {
      await apiPost(`/squads/${squadId}/board/columns/${status}/order`, token, { task_ids: orderedIDs });
    } catch (err) {
      setOrderError(err instanceof Error ? `${err.message} — column order reverted on next refresh` : "reorder failed");
    }
  }

  // reorderWithinColumn moves the dragged task to the slot currently
  // occupied by targetTaskId (before it), inside the same column.
  function reorderWithinColumn(status: TaskStatus, draggedId: string, targetTaskId: string | null) {
    const ids = orderedIdsFor(status, tasks);
    const from = ids.indexOf(draggedId);
    if (from === -1) return;
    ids.splice(from, 1);
    const to = targetTaskId === null ? ids.length : Math.min(ids.length, Math.max(0, ids.indexOf(targetTaskId)) + 1);
    ids.splice(to, 0, draggedId);
    setColumnOrder((prev) => ({ ...prev, [status]: ids }));
    void persistColumnOrder(status, ids);
  }

  function onDrop(event: DragEvent<HTMLDivElement>, status: TaskStatus) {
    event.preventDefault();
    setDragOver(null);
    const taskId = event.dataTransfer.getData("text/skquad-task");
    if (!taskId) return;
    const task = tasks.find((t) => t.id === taskId);
    if (!task) return;
    if (task.status === status) {
      // Column-level drop = below/above all cards → append to the end.
      // (Drops onto a specific card are handled by the card's own onDrop.)
      reorderWithinColumn(status, taskId, null);
      setDraggingTaskId(null);
      return;
    }
    void moveTask(taskId, status);
  }

  // S-304: dropping onto a card means "insert at this card's slot".
  // Extracted to the component level so the JSX callbacks stay within
  // the function-nesting limit (S2004).
  function onCardDrop(event: DragEvent<HTMLDivElement>, task: Task, status: TaskStatus) {
    if (!draggingTaskId || draggingTaskId === task.id) return;
    event.preventDefault();
    event.stopPropagation();
    setDragOver(null);
    const draggedId = event.dataTransfer.getData("text/skquad-task") || draggingTaskId;
    const dragged = tasks.find((t) => t.id === draggedId);
    if (!dragged) return;
    if (dragged.status === status) {
      reorderWithinColumn(status, draggedId, task.id);
    } else {
      void moveTask(draggedId, status);
    }
    setDraggingTaskId(null);
  }

  return (
    <>
      {/* S-416: the squad header (name, tabs) comes from AppShell; the
          board's own actions sit on the right above the columns. */}
      <div className="section-head board-toolbar">
        <h2 className="sr-only">Board</h2>
        <div style={{ display: "flex", gap: "var(--space-2)", marginLeft: "auto" }}>
          <button type="button" className="btn btn-sm" onClick={() => setConfiguring(true)} disabled={!squad}>
            Configure columns
          </button>
          <button type="button" className="btn btn-primary btn-sm" onClick={() => addTask("todo")}>
            + Add task
          </button>
        </div>
      </div>
      {board.error ? <div className="notice error">{board.error}</div> : null}
      {orderError ? <div className="notice error">{orderError}</div> : null}
      {board.loading && !board.data ? (
        <Loading block>Loading board…</Loading>
      ) : tasks.length === 0 ? (
        <EmptyState
          title="The board is empty"
          hint="Add a task and assign it to an agent — the squad wakes up from there."
          action={
            <button type="button" className="btn btn-primary" onClick={() => addTask("todo")}>
              + Add the first task
            </button>
          }
        />
      ) : (
        <div className="board" style={{ gridTemplateColumns: `repeat(${Math.max(columns.length, 1)}, minmax(240px, 1fr))` }}>
          {columns.map((col) => {
            const colTasks = orderedTasksFor(col.status, tasks, columnOrder);
            return (
              <div
                key={col.status}
                className={`board-column${dragOver === col.status ? " drag-over" : ""}`}
                // S-189: presentational drop zone. The div itself carries no
                // semantics; keyboard users move tasks with the ←/→ buttons
                // rendered on every card below.
                role="none"
                onDragOver={(e) => {
                  e.preventDefault();
                  setDragOver(col.status);
                }}
                onDragLeave={() => setDragOver(null)}
                onDrop={(e) => onDrop(e, col.status)}
              >
                <div className="board-col-head">
                  <span>
                    <span className="board-col-title">{col.label}</span>
                    <span className="board-col-count">{colTasks.length}</span>
                  </span>
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => addTask(col.status)}
                    title={`Add task to ${col.label}`}
                  >
                    +
                  </button>
                </div>
                <div className="board-col-body">
                  {colTasks.map((task) => {
                    const lease = leaseState(task);
                    // S-189: hoisted so the move-button handlers stay within
                    // the function-nesting limit (S2004).
                    const colIdx = columns.findIndex((c) => c.status === task.status);
                    return (
                      <div
                        key={task.id}
                        className="task-card"
                        // S-189: the card div is a mouse-drag surface only
                        // (role=none); keyboard access is the explicit
                        // move-button pair in the card footer.
                        role="none"
                        draggable
                        onDragStart={(e) => {
                          e.dataTransfer.setData("text/skquad-task", task.id);
                          e.dataTransfer.effectAllowed = "move";
                          setDraggingTaskId(task.id);
                        }}
                        onDragEnd={() => setDraggingTaskId(null)}
                        // S-304: dropping onto a card means "insert at
                        // this card's slot" — the card forwards the
                        // target id alongside the dragged id.
                        onDragOver={(e) => {
                          if (!draggingTaskId || draggingTaskId === task.id) return;
                          e.preventDefault();
                          e.stopPropagation();
                          setDragOver(col.status);
                        }}
                        onDrop={(e) => onCardDrop(e, task, col.status)}
                      >
                        <div className="task-title">
                          {formatTaskRef(task) ? (
                            <span className="task-ref" title={`Task reference ${formatTaskRef(task)}`}>
                              {formatTaskRef(task)}
                            </span>
                          ) : null}
                          <Link href={`/squads/${squadId}/tasks/${task.id}`} className="task-title-link" prefetch={false}>
                            {task.title}
                          </Link>
                        </div>
                        <div className="task-meta">
                          <span>{agentName(task.assignee_agent_id)}</span>
                          {lease === "running" ? <StatusChip status="running" /> : null}
                          {lease === "stalled" ? <StatusChip status="stalled" /> : null}
                          {task.status === "blocked" ? <StatusChip status="blocked" /> : null}
                          {/* S-278: dependency-blocked badge (agent pickup guard). */}
                          {task.blocked_by_count ? (
                            <span className="chip chip-blocked" title={`Blocked by ${task.blocked_by_count} unfinished dependency task(s)`}>
                              🔒 {task.blocked_by_count}
                            </span>
                          ) : null}
                          {task.status === "in-review" ? <StatusChip status={taskStatus(task)} /> : null}
                          <span>{formatRelativeTime(task.updated_at)}</span>
                        </div>
                        {/* S-189: keyboard alternative to drag-and-drop —
                            move this task one column left/right. */}
                        <div className="task-card-move">
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={colIdx <= 0}
                            aria-label={`Move ${task.title} to the previous column`}
                            onClick={() => {
                              if (colIdx > 0) void moveTask(task.id, columns[colIdx - 1].status);
                            }}
                          >
                            ←
                          </button>
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={colIdx >= columns.length - 1}
                            aria-label={`Move ${task.title} to the next column`}
                            onClick={() => {
                              if (colIdx >= 0 && colIdx < columns.length - 1) void moveTask(task.id, columns[colIdx + 1].status);
                            }}
                          >
                            →
                          </button>
                        </div>
                      </div>
                    );
                  })}
                  {colTasks.length === 0 ? (
                    <div style={{ padding: "var(--space-3)", color: "var(--ink-faint)", fontSize: "var(--text-sm)" }}>
                      Drop tasks here
                    </div>
                  ) : null}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {taskPanel.open && (!taskPanel.value || !agents.loading) ? (
        <TaskCreateModal
          columnLabel={columns.find((c) => c.status === addingTo)?.label ?? addingTo}
          agents={agentItems}
          initialAssignee={taskPanel.value ?? undefined}
          squadId={squadId}
          token={token}
          targetStatus={addingTo}
          onClose={taskPanel.close}
          onCreated={() => {
            taskPanel.close();
            board.refresh();
          }}
        />
      ) : null}

      {configuring && squad ? (
        <ColumnConfigModal
          squad={squad}
          token={token}
          onClose={() => setConfiguring(false)}
          onSaved={() => {
            setConfiguring(false);
            squads.refresh();
          }}
        />
      ) : null}
    </>
  );
}

// S-235: exported for component tests. The create dialog gained an
// "Attach image" control (reuses the S-194 upload flow: upload into
// the squad, then post to the new task's thread with the attachment
// reference — so it requires an assignee, since thread messages need a
// recipient) and the `wider` sizing (+50%, matching the New Squad /
// New Agent dialogs).
export function TaskCreateModal({
  columnLabel,
  agents,
  initialAssignee,
  squadId,
  token,
  targetStatus,
  onClose,
  onCreated,
}: {
  readonly columnLabel: string;
  readonly agents: Agent[];
  readonly initialAssignee?: string;
  readonly squadId: string;
  readonly token: string;
  readonly targetStatus: TaskStatus;
  readonly onClose: () => void;
  readonly onCreated: () => void;
}) {
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  // The new agent may arrive after a cached list. A manual choice, even
  // "unassigned", takes precedence over the shortcut on every refresh.
  const [selectedAssignee, setAssignee] = useState<string>();
  const requested = selectedAssignee ?? initialAssignee;
  const agentOptions = agents.filter((agent) => agent.squad_id === squadId).map(assigneeOption);
  const assignee = agentOptions.find((option) => option.value === requested && !option.disabled)?.value ?? "";
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  return (
    <Modal title={`New task → ${columnLabel}`} onClose={onClose} wider>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel="Create task"
        submitDisabled={title.trim() === ""}
        onCancel={onClose}
        onSubmit={async () => {
          setBusy(true);
          setError("");
          try {
            const created = await apiPost<Task>(`/squads/${squadId}/board/tasks`, token, {
              title: title.trim(),
              description: description.trim(),
              assignee_agent_id: assignee,
              // S-213: create lands directly in the target column (e.g.
              // Backlog) — no create-then-move race an agent
              // could win in between.
              status: targetStatus,
            });
            // S-235: an attached image rides a thread message on the
            // freshly created task (same flow as the task page's attach).
            if (file && created?.id) {
              const up = await apiUploadImage("/uploads", token, file, `?squad_id=${encodeURIComponent(squadId)}`);
              await apiPost(`/tasks/${created.id}/messages`, token, {
                message: `📎 Screenshot attached: ${up.filename}`,
                attachments: [up.id],
              });
            }
            onCreated();
          } catch (err) {
            setError(err instanceof Error ? err.message : "create failed");
            setBusy(false);
          }
        }}
      >
        <label className="field">
          <span>Title</span>
          <input value={title} onChange={(e) => setTitle(e.target.value)} autoFocus placeholder="What needs doing?" />
        </label>
        <label className="field">
          <span>Description</span>
          <textarea value={description} onChange={(e) => setDescription(e.target.value)} />
        </label>
        <label className="field">
          <span>Assignee</span>
          <Select
            value={assignee}
            onChange={setAssignee}
            options={[{ value: "", label: "— unassigned —" }, ...agentOptions]}
          />
          {agentOptions.length === 0 ? <span className="field-hint">No agents in this squad yet.</span> : null}
          {!assignee && agentOptions.some((option) => option.disabled) ? (
            <span className="field-hint">You can leave this task unassigned while you finish AI setup in Agents.</span>
          ) : null}
        </label>
        {/* S-235: attach an image at creation time. Thread messages need
            a recipient, so the control unlocks with an assignee. */}
        <div className="field">
          <span>Attachment</span>
          <input
            ref={fileInputRef}
            type="file"
            accept="image/png,image/jpeg,image/gif,image/webp"
            style={{ display: "none" }}
            onChange={(e) => {
              const picked = e.target.files?.[0] ?? null;
              e.target.value = "";
              if (!picked) return;
              const invalid = validateImageFile(picked);
              if (invalid) {
                setError(invalid);
                return;
              }
              setError("");
              setFile(picked);
            }}
          />
          <div style={{ display: "flex", alignItems: "center", gap: "var(--space-2)" }}>
            <button
              type="button"
              className="btn btn-sm"
              disabled={assignee === ""}
              onClick={() => fileInputRef.current?.click()}
              title={assignee === "" ? "Assign an agent first — attachments ride a thread message" : "Attach an image (png/jpg/gif/webp, ≤5 MB)"}
            >
              📎 Attach image
            </button>
            {file ? <span className="field-hint">{file.name}</span> : null}
          </div>
          {assignee === "" ? (
            <span className="field-hint">Assign an agent to attach an image (attachments are delivered with the task).</span>
          ) : null}
        </div>
      </ModalForm>
    </Modal>
  );
}

function ColumnConfigModal({
  squad,
  token,
  onClose,
  onSaved,
}: {
  readonly squad: Squad;
  readonly token: string;
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const [cols, setCols] = useState<BoardColumnConfig[]>(() => boardColumnsFromOperatingModel(squad.operating_model));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  // S2004: hoist the column patch out of the JSX so handlers stay shallow.
  const patchCol = (status: string, patch: Partial<BoardColumnConfig>) =>
    setCols((prev) => prev.map((c) => (c.status === status ? { ...c, ...patch } : c)));

  return (
    <Modal title="Configure board columns" onClose={onClose}>
      <p style={{ marginTop: 0, color: "var(--ink-muted)", fontSize: "var(--text-sm)" }}>
        Reorder, rename, or hide columns. The underlying task lifecycle (todo → in-progress → in-review → done, plus
        blocked) is fixed by the agent runtime — configuration changes presentation only.
      </p>
      {cols.map((col, i) => (
        <div key={col.status} className="field-row" style={{ alignItems: "center", marginBottom: "var(--space-2)" }}>
          <div style={{ display: "flex", alignItems: "center", gap: "var(--space-2)", fontSize: "var(--text-sm)" }}>
            <input
              type="checkbox"
              checked={col.visible}
              aria-label={`Show ${col.label} column`}
              onChange={(e) => patchCol(col.status, { visible: e.target.checked })}
            />
            <input
              value={col.label}
              aria-label={`Rename ${col.status} column`}
              onChange={(e) => patchCol(col.status, { label: e.target.value })}
              style={{
                border: "1px solid var(--line-strong)",
                borderRadius: "var(--radius-md)",
                padding: "var(--space-1) var(--space-2)",
                fontSize: "var(--text-sm)",
                width: "100%",
              }}
            />
          </div>
          <div style={{ display: "flex", gap: "var(--space-1)", justifyContent: "flex-end" }}>
            <button
              type="button"
              className="btn btn-sm"
              disabled={i === 0}
              onClick={() => setCols((prev) => moveColumn(prev, col.status, -1))}
            >
              ↑
            </button>
            <button
              type="button"
              className="btn btn-sm"
              disabled={i === cols.length - 1}
              onClick={() => setCols((prev) => moveColumn(prev, col.status, 1))}
            >
              ↓
            </button>
          </div>
        </div>
      ))}
      {error ? <div className="notice error">{error}</div> : null}
      <div className="modal-foot">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <button
          type="button"
          className="btn btn-primary"
          disabled={busy || cols.every((c) => !c.visible)}
          onClick={async () => {
            setBusy(true);
            setError("");
            try {
              const model = { ...boardOperatingModel(squad.operating_model), board: { columns: cols } };
              await apiPatch<Squad>(`/squads/${squad.id}`, token, { operating_model: model });
              onSaved();
            } catch (err) {
              setError(err instanceof Error ? err.message : "save failed");
              setBusy(false);
            }
          }}
        >
          {busy ? <Loading>Saving…</Loading> : "Save columns"}
        </button>
      </div>
    </Modal>
  );
}

function boardOperatingModel(raw: unknown): Record<string, unknown> {
  if (typeof raw === "string") {
    try {
      const parsed = JSON.parse(raw);
      return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : {};
    } catch {
      return {};
    }
  }
  if (raw && typeof raw === "object" && !Array.isArray(raw)) return raw as Record<string, unknown>;
  return {};
}
