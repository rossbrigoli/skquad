// S-163: subagent transparency — the right-hand panel that shows the
// captured subagent thread, opened from a sub-agent chip or a task row in
// the chat.
// S-416 (AgentSubagent board): a header with the run's name, turns and
// tool calls and its state chip; a Task box; then a timeline, one step per
// sub-agent turn, each with a tag per tool it called. A tag opens to the
// call's arguments and result. No emoji.
"use client";

import { useState, type ReactNode } from "react";
import type { SubagentInfo, TimelineItem, TimelineTool } from "../lib/chat";
import { prettyToolArgs, subagentTask, subagentTimeline, truncateText, uniqueContentKeys, stripStatusMarker } from "../lib/chat";
import { plural } from "../lib/format";

// TASK_CLAMP: longer task texts start folded to their first lines.
const TASK_CLAMP = 280;

export function SubagentThreadPanel({
  info,
  onClose,
  title,
  state,
  task,
  emptyText,
}: {
  readonly info: SubagentInfo;
  readonly onClose: () => void;
  readonly title?: string;
  // The run's state chip ("Live", "Done"); none for a plain sub-agent call.
  readonly state?: { readonly label: string; readonly chipClass: string };
  // The task in words (a board task's description); defaults to the
  // brief the sub-agent was given.
  readonly task?: string;
  readonly emptyText?: ReactNode;
}) {
  const taskText = (task ?? "").trim() || subagentTask(info.thread);
  const items = subagentTimeline(info.thread);
  const keys = uniqueContentKeys(items, (item) => `${item.kind}|${item.text}|${item.kind === "step" ? item.tools.map((t) => t.name).join(",") : ""}`);
  return (
    <aside className="subagent-panel" aria-label="Sub-agent thread">
      <header className="subagent-panel-head">
        <svg className="subagent-panel-icon" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" aria-hidden="true">
          <path d="M6 3v12M18 9a3 3 0 1 0 0-6 3 3 0 0 0 0 6M6 21a3 3 0 1 0 0-6 3 3 0 0 0 0 6M18 9a9 9 0 0 1-9 9" />
        </svg>
        <div className="subagent-panel-id">
          <span className="subagent-panel-title" title={title}>
            {title ?? "Sub-agent thread"}
          </span>
          <span className="subagent-panel-meta mono">
            {plural(info.turns, "turn")} · {plural(info.steps.length, "tool call")}
          </span>
        </div>
        {state ? (
          <span className={`chip ${state.chipClass}`}>{state.label}</span>
        ) : null}
        <button type="button" className="icon-btn subagent-panel-close" onClick={onClose} aria-label="Close sub-agent thread">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
            <path d="M6 6l12 12M18 6 6 18" />
          </svg>
        </button>
      </header>
      <div className="subagent-panel-body">
        {taskText ? <TaskBox text={taskText} /> : null}
        {items.length === 0 ? (
          <p className="subagent-empty">{emptyText ?? "No thread captured for this sub-agent run."}</p>
        ) : (
          <ol className="subagent-timeline">
            {items.map((item, idx) => (
              <TimelineRow key={keys[idx]} item={item} />
            ))}
          </ol>
        )}
      </div>
    </aside>
  );
}

function TaskBox({ text }: { readonly text: string }) {
  const long = text.length > TASK_CLAMP;
  const [open, setOpen] = useState(false);
  return (
    <section className="subagent-task" aria-label="Task">
      <span className="subagent-task-label">Task</span>
      <p className={long && !open ? "subagent-task-text is-clamped" : "subagent-task-text"}>{text}</p>
      {long ? (
        <button type="button" className="subagent-task-toggle" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
          {open ? "Show less" : "Show all"}
        </button>
      ) : null}
    </section>
  );
}

function TimelineRow({ item }: { readonly item: TimelineItem }) {
  const [shown, setShown] = useState<number | null>(null);
  if (item.kind === "notice") {
    return <li className="subagent-notice">{item.text}</li>;
  }
  const tool = shown === null ? null : item.tools[shown];
  return (
    <li className="subagent-step">
      {item.text ? <p className="subagent-step-text">{stripStatusMarker(item.text)}</p> : null}
      {item.tools.length > 0 ? (
        <div className="subagent-step-tools">
          {item.tools.map((t, idx) => (
            <button
              key={`${t.name}-${idx}`}
              type="button"
              className={toolTagClass(t, shown === idx)}
              aria-expanded={shown === idx}
              onClick={() => setShown(shown === idx ? null : idx)}
            >
              {t.name}
              {t.ok === false ? " · failed" : ""}
            </button>
          ))}
        </div>
      ) : null}
      {tool ? <ToolDetail tool={tool} /> : null}
    </li>
  );
}

function toolTagClass(tool: TimelineTool, open: boolean): string {
  const parts = ["subagent-tool mono"];
  if (tool.ok === false) parts.push("is-failed");
  if (open) parts.push("is-open");
  return parts.join(" ");
}

function ToolDetail({ tool }: { readonly tool: TimelineTool }) {
  return (
    <div className="subagent-tool-detail">
      {tool.args === undefined ? null : <pre className="mono">{prettyToolArgs(tool.args)}</pre>}
      {tool.result === undefined ? (
        <p className="subagent-empty">No result yet.</p>
      ) : (
        <pre className="mono result">{truncateText(tool.result, 4000) || "(empty result)"}</pre>
      )}
    </div>
  );
}
