// ADR-0031 (S-477): the reply an agent is writing, shown as it streams in.
// It is a preview: the stored reply replaces it once the chat has it.

import { MarkdownMessage } from "./MarkdownMessage";
import { liveMarkdown, type LiveTool, type LiveTurnView } from "../lib/chatStream";

function toolMark(tool: LiveTool): { mark: string; label: string; className: string } {
  if (tool.state === "started") return { mark: "…", label: "running", className: "is-running" };
  if (tool.ok === false) return { mark: "✗", label: "failed", className: "is-failed" };
  return { mark: "✓", label: "done", className: "is-done" };
}

function LiveTools({ tools }: { readonly tools: readonly LiveTool[] }) {
  if (tools.length === 0) return null;
  return (
    <ul className="chat-live-tools mono" aria-label="Tools">
      {tools.map((tool, i) => {
        const { mark, label, className } = toolMark(tool);
        return (
          // Tool lines only grow or change in place, so the index is stable.
          <li key={`${i}-${tool.step}-${tool.call ?? tool.name}`} className={`chat-live-tool ${className}`}>
            <span className="chat-live-tool-mark" aria-label={label} title={label}>
              {mark}
            </span>
            <span className="chat-live-tool-name">{tool.name}</span>
          </li>
        );
      })}
    </ul>
  );
}

export function LiveReply({ view, agentName }: { readonly view: LiveTurnView; readonly agentName: string }) {
  const text = liveMarkdown(view.text);
  const thinkingOnly = view.streaming && !text && view.tools.every((t) => t.state === "finished");
  return (
    <div className="chat-row theirs chat-live-row" data-testid="chat-live-reply">
      <div className="chat-bubble chat-live-bubble" aria-busy={view.streaming}>
        <div className="chat-head">
          <span className="chat-name">{agentName}</span>
          {view.streaming ? <span className="chat-status mono">replying</span> : null}
        </div>
        {view.reasoning ? (
          <details className="chat-thinking">
            <summary className="chat-thinking-summary mono">{thinkingOnly ? "Thinking…" : "Thinking"}</summary>
            <div className="chat-thinking-text">{view.reasoning}</div>
          </details>
        ) : null}
        <LiveTools tools={view.tools} />
        {text ? <MarkdownMessage text={text} /> : null}
        {view.streaming ? <span className="chat-live-caret" aria-hidden="true" /> : null}
      </div>
    </div>
  );
}
