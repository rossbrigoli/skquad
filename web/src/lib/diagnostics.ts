// S-426: Settings > Diagnostics. Dead letters (messages between agents
// that ran out of delivery attempts or expired) are summarised by cause.
// The control plane stores the raw terminal reason, often a provider
// error dump ("LLM call failed: litellm.RateLimitError: ..."); the page
// groups them into a few causes a person can act on, and keeps the raw
// text one click away.

import { orText } from "./format";
import type { InboxMessageRow } from "./inbox";

export type DeadLetterCauseKey =
  | "credits"
  | "auth"
  | "model-missing"
  | "bad-request"
  | "empty-reply"
  | "consult-timeout"
  | "expired"
  | "other";

export type DeadLetterCause = {
  readonly key: DeadLetterCauseKey;
  readonly label: string;
  /** What to check first. */
  readonly hint: string;
};

const CAUSES: Record<DeadLetterCauseKey, DeadLetterCause> = {
  credits: {
    key: "credits",
    label: "Provider out of credits or rate-limited",
    hint: "Check the provider account's balance and rate limits.",
  },
  auth: {
    key: "auth",
    label: "Provider rejected the API key",
    hint: "Update the key in Settings > AI Models and recheck the provider.",
  },
  "model-missing": {
    key: "model-missing",
    label: "Model not found at the provider",
    hint: "The model name may be retired or misspelt; edit the model or pick another.",
  },
  "bad-request": {
    key: "bad-request",
    label: "Provider rejected the request",
    hint: "Often a tool name or parameter the provider does not accept.",
  },
  "empty-reply": {
    key: "empty-reply",
    label: "Model returned an empty reply",
    hint: "Usually transient; replaying often works.",
  },
  "consult-timeout": {
    key: "consult-timeout",
    label: "Consult timed out",
    hint: "The consulted agent did not answer in time.",
  },
  expired: {
    key: "expired",
    label: "Expired before delivery",
    hint: "The receiving agent did not pick the message up in time.",
  },
  other: {
    key: "other",
    label: "Other failure",
    hint: "See the full reason for details.",
  },
};

// Order matters: a rate-limit dump can also mention "BadRequest" further
// on, so the more specific causes are tested first.
const RULES: readonly [DeadLetterCauseKey, RegExp][] = [
  ["consult-timeout", /consult[_ ]timeout/i],
  ["credits", /RateLimitError|insufficient_quota|credit_balance|no credits|credits remaining|rate limit/i],
  ["auth", /AuthenticationError|Incorrect API key|invalid[_ ]api[_ ]key|\b401\b|unauthori[sz]ed/i],
  ["model-missing", /NotFoundError|not_found_error|model[^.]{0,40}not (?:be )?found|does not exist/i],
  ["empty-reply", /empty reply|empty response/i],
  ["bad-request", /BadRequestError|invalid_request|does not match pattern|\b400\b/i],
  ["expired", /expired|\bttl\b|timed? ?out/i],
];

export function deadLetterCause(message: Pick<InboxMessageRow, "terminal_reason" | "payload">): DeadLetterCause {
  if (message.payload?.consult_timeout === true) return CAUSES["consult-timeout"];
  const reason = message.terminal_reason ?? "";
  for (const [key, pattern] of RULES) {
    if (pattern.test(reason)) return CAUSES[key];
  }
  return CAUSES.other;
}

export function causeByKey(key: DeadLetterCauseKey): DeadLetterCause {
  return CAUSES[key];
}

// diedAt is when a message died: the time it was marked dead (delivered_at
// carries it for dead rows), else when it was created.
export function diedAt(message: Pick<InboxMessageRow, "delivered_at" | "created_at">): string {
  return orText(message.delivered_at, message.created_at);
}

export type CauseCount = DeadLetterCause & { readonly count: number };

export type DeadLetterSummary = {
  readonly total: number;
  readonly lastDay: number;
  readonly agents: number;
  /** Most frequent first; ties by label. */
  readonly causes: readonly CauseCount[];
};

export function summarizeDeadLetters(items: readonly InboxMessageRow[], now: Date): DeadLetterSummary {
  const dayAgo = now.getTime() - 24 * 3600 * 1000;
  const agents = new Set<string>();
  const counts = new Map<DeadLetterCauseKey, number>();
  let lastDay = 0;
  for (const m of items) {
    if (m.to_agent_id) agents.add(m.to_agent_id);
    const t = Date.parse(diedAt(m));
    if (!Number.isNaN(t) && t >= dayAgo) lastDay += 1;
    const key = deadLetterCause(m).key;
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  const causes = [...counts].map(([key, count]) => ({ ...CAUSES[key], count }));
  causes.sort((a, b) => b.count - a.count || a.label.localeCompare(b.label));
  return { total: items.length, lastDay, agents: agents.size, causes };
}

// Time windows for the Diagnostics filter; "" is any time.
export type DiagnosticsWindow = "" | "24h" | "7d" | "30d";

export const DIAGNOSTICS_WINDOWS: readonly { id: DiagnosticsWindow; label: string }[] = [
  { id: "", label: "Any time" },
  { id: "24h", label: "Last 24 hours" },
  { id: "7d", label: "Last 7 days" },
  { id: "30d", label: "Last 30 days" },
];

const WINDOW_HOURS: Record<Exclude<DiagnosticsWindow, "">, number> = { "24h": 24, "7d": 24 * 7, "30d": 24 * 30 };

// windowSince is the RFC3339 lower bound for a window ("" for any time),
// rounded down to the minute so the request path is stable between polls.
export function windowSince(window: DiagnosticsWindow, now: Date): string {
  if (!window) return "";
  const t = now.getTime() - WINDOW_HOURS[window] * 3600 * 1000;
  return new Date(Math.floor(t / 60000) * 60000).toISOString().replace(".000Z", "Z");
}

// matchesDeadLetterText: the search box matches the cause, the raw reason
// and the message type.
export function matchesDeadLetterText(message: InboxMessageRow, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return [deadLetterCause(message).label, message.terminal_reason ?? "", message.type].some((f) =>
    f.toLowerCase().includes(q),
  );
}
