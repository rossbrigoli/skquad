"use client";

import { useId, useState } from "react";
import {
  EXEC_TIERS,
  EXEC_TIER_HELP,
  EXEC_TIER_LABEL,
  belowFloor,
  commandsFromText,
  commandsToText,
  execSettingsErrorText,
  execSettingsStatus,
  warningText,
  writeExecSettings,
  type ExecTier,
} from "../lib/execSettings";
import type { ExecSettingsState } from "../lib/useExecSettings";

// ADR-0028 (S-457): the agent's command access, on its Settings tab. The
// owner picks how the exec tool runs commands (Low / Medium / High) and
// which commands it may run without asking. The control plane validates
// and warns; warnings show under the form after it loads or saves.
//
// Edits are a draft over the last version read: Save sends the whole
// settings with that version (If-Match). If someone else saved first
// (412), the latest version is loaded and the draft kept, so the owner
// checks and saves again. Tiers below the platform's minimum are shown
// but cannot be picked. Hidden when the control plane has no
// /exec-settings (older image, 404).

type Draft = { tier: ExecTier; text: string };

export function ExecSettingsSection({
  agentId,
  token,
  settings,
  execGranted,
}: Readonly<{
  agentId: string;
  token: string;
  settings: ExecSettingsState;
  // From the built-in grants (fresher than the settings read), when known.
  execGranted?: boolean;
}>) {
  const [draft, setDraft] = useState<Draft | null>(null);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState("");
  const [note, setNote] = useState("");
  const helpId = useId();
  const listId = useId();
  const listHintId = useId();
  const { view, error, errorStatus, reload, accept } = settings;

  if (error && errorStatus === 404) return null;
  if (error) {
    return (
      <section data-testid="exec-settings-section">
        <div className="notice error" role="alert">
          {errorStatus === 403
            ? "Only the squad owner can see and change this agent's command access."
            : `Could not load this agent's command access: ${error}`}{" "}
          {errorStatus === 403 ? null : (
            <button type="button" className="btn btn-sm" onClick={() => void reload()}>
              Retry
            </button>
          )}
        </div>
      </section>
    );
  }
  if (!view) return null;

  const current: Draft = draft ?? { tier: view.tier, text: commandsToText(view.allowedCommands) };
  const commands = commandsFromText(current.text);
  const dirty =
    draft !== null &&
    (draft.tier !== view.tier || commandsToText(commands) !== commandsToText(view.allowedCommands));
  const granted = execGranted ?? view.execGranted;
  const raised = belowFloor(current.tier, view.minTier);

  function edit(next: Partial<Draft>) {
    setNote("");
    setSaveError("");
    setDraft({ ...current, ...next });
  }

  async function save() {
    if (!view || saving) return;
    setSaving(true);
    setSaveError("");
    setNote("");
    try {
      const saved = await writeExecSettings(agentId, token, view.etag, current.tier, commands);
      accept(saved);
      setDraft(null);
      setNote("Saved. The agent uses the new settings from its next wake.");
    } catch (err) {
      setSaveError(execSettingsErrorText(err));
      if (execSettingsStatus(err) === 412) await reload();
    } finally {
      setSaving(false);
    }
  }

  return (
    <section data-testid="exec-settings-section" aria-busy={saving}>
      <p className="field-hint">
        How this agent&apos;s exec tool runs commands in its workspace. Changes reach the agent at its next wake.
      </p>
      {granted ? null : (
        <div className="notice" data-testid="exec-not-granted">
          This agent does not have the exec tool (Built-in tools). These settings apply once it is granted.
        </div>
      )}
      <fieldset className="field">
        <legend>Risk tier</legend>
        <div className="segmented" role="radiogroup" aria-label="Risk tier" aria-describedby={helpId}>
          {EXEC_TIERS.map((t) => {
            const off = belowFloor(t, view.minTier);
            return (
              <button
                key={t}
                type="button"
                role="radio"
                aria-checked={current.tier === t}
                aria-disabled={off || saving ? true : undefined}
                className={current.tier === t ? "segmented-btn active" : "segmented-btn"}
                title={off ? `The platform requires at least ${EXEC_TIER_LABEL[view.minTier as ExecTier]}` : undefined}
                onClick={() => {
                  if (!off && !saving) edit({ tier: t });
                }}
              >
                {EXEC_TIER_LABEL[t]}
              </button>
            );
          })}
        </div>
        <span className="field-hint" id={helpId}>
          {EXEC_TIER_HELP[current.tier]}
        </span>
        {view.minTier ? (
          <span className="field-hint" data-testid="exec-min-tier">
            {`The platform requires at least ${EXEC_TIER_LABEL[view.minTier]}.`}
            {raised ? ` This agent runs at ${EXEC_TIER_LABEL[view.minTier]}.` : ""}
          </span>
        ) : null}
      </fieldset>
      <div className="field">
        <label className="field-label" htmlFor={listId}>
          Allowed commands
        </label>
        <textarea
          id={listId}
          aria-describedby={listHintId}
          className="mono"
          value={current.text}
          readOnly={saving}
          spellCheck={false}
          placeholder={"git status\ngo test *"}
          onChange={(e) => edit({ text: e.target.value })}
        />
        <span className="field-hint" id={listHintId}>
          One command per line, as plain words: a program name or absolute path, then its arguments. End a line with{" "}
          <span className="mono">*</span> to allow any further arguments (<span className="mono">go test *</span>).
          No quotes, pipes or variables. Not used at Low.
        </span>
      </div>
      {view.warnings.length > 0 && !dirty ? (
        <div className="notice warn exec-settings-warnings" data-testid="exec-warnings">
          <ul>
            {view.warnings.map((w) => (
              <li key={w}>{warningText(w)}</li>
            ))}
          </ul>
        </div>
      ) : null}
      {saveError ? (
        <div className="notice error" role="alert">
          {saveError}
        </div>
      ) : null}
      <output className={note ? "notice" : undefined} aria-live="polite" data-testid="exec-settings-note">
        {note}
      </output>
      <div className="exec-settings-actions">
        <button type="button" className="btn btn-primary" aria-disabled={!dirty || saving ? true : undefined} onClick={() => dirty && void save()}>
          {saving ? "Saving…" : "Save"}
        </button>
        {draft !== null ? (
          <button
            type="button"
            className="btn btn-ghost"
            disabled={saving}
            onClick={() => {
              setDraft(null);
              setSaveError("");
            }}
          >
            Discard changes
          </button>
        ) : null}
      </div>
    </section>
  );
}
