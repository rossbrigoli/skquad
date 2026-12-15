"use client";

import Link from "next/link";
import type { AuditEntry } from "../lib/api";
import { formatRelativeTime } from "../lib/format";
import { activityRows, describeAuditText, onParty, whoParty, type AuditView } from "../lib/auditView";

function entityHref(squadId: string, entry: AuditEntry): string | null {
  switch (entry.resource_type) {
    case "task":
      return `/squads/${squadId}/tasks/${entry.resource_id}`;
    case "agent":
      return `/squads/${squadId}/agents/${entry.resource_id}`;
    case "board":
      return `/squads/${squadId}/board`;
    default:
      return null;
  }
}

// S-474: a sentence after a name starts lower case ("Ross deleted a
// memory"); a leading name or acronym ("REST resource") keeps its case.
function afterName(sentence: string): string {
  if (/^[A-Z][a-z]/.test(sentence)) return sentence.charAt(0).toLowerCase() + sentence.slice(1);
  return sentence;
}

// ActivityFeed renders a compact, deep-linked audit trail in plain words:
// who did what, and what it was about, with names instead of ids (S-474,
// the same wording as the Audit trail). Empty input renders the supplied
// empty state so callers control the copy per surface.
export function ActivityFeed({
  squadId,
  entries,
  emptyTitle,
  emptyHint,
  max = 20,
  nameFor,
}: {
  readonly squadId: string;
  readonly entries: readonly AuditView[];
  readonly emptyTitle: string;
  readonly emptyHint: string;
  readonly max?: number;
  // Overrides the actor's name when it returns one (callers that know
  // names the entries lack).
  readonly nameFor?: (entry: AuditEntry) => string | undefined;
}) {
  const rows = activityRows(entries, max);
  if (rows.length === 0) {
    return (
      <div className="empty-state">
        <div className="empty-title">{emptyTitle}</div>
        <div className="empty-hint">{emptyHint}</div>
      </div>
    );
  }
  return (
    <div className="entity-list">
      {rows.map((entry) => {
        const who = nameFor?.(entry) ?? whoParty(entry).name;
        const on = onParty(entry);
        const href = entityHref(squadId, entry);
        const sentence = afterName(describeAuditText(entry));
        const onText = metaText(on, sentence);
        const body = (
          <div className="entity-main">
            <span className="entity-title">
              <strong>{who}</strong> {sentence}
            </span>
            {onText ? <span className="entity-meta">{onText}</span> : null}
          </div>
        );
        const side = (
          <span className="entity-meta" title={entry.timestamp ? new Date(entry.timestamp).toLocaleString() : undefined}>
            {formatRelativeTime(entry.timestamp)}
          </span>
        );
        return href ? (
          <Link key={entry.id} href={href} className="entity-row" prefetch={false}>
            {body}
            <div className="entity-side">{side}</div>
          </Link>
        ) : (
          <div key={entry.id} className="entity-row">
            {body}
            <div className="entity-side">{side}</div>
          </div>
        );
      })}
    </div>
  );
}

// The meta line names what the row was about, unless the sentence has
// already named it: then only its kind ("Task") is left.
function metaText(on: { name: string; sub?: string }, sentence: string): string {
  const named = on.name !== "" && sentence.includes(on.name);
  if (!on.sub || on.sub === on.name) return named ? "" : on.name;
  return named ? on.sub : `${on.name} · ${on.sub}`;
}
