"use client";

// S-199: per-user notification preferences. Everything is ON by default
// (no stored row). Muting a type stops the control plane from filing those
// alerts to the bell; deliveries are skipped silently, never errored.
//
// S-426: drawn like the other settings pages: titled sections (Tasks,
// Agents, Budgets) of cards with one row per alert, a switch on the right,
// and the shared save bar pinned to the bottom (Discard / Save).

import { useEffect, useState } from "react";
import type { NotificationType } from "../lib/api";
import { useAuth } from "../lib/auth";
import {
  ALL_NOTIFICATION_TYPES,
  NOTIFICATION_PREF_OPTIONS,
  buildMutedList,
  fetchNotificationPreferences,
  isTypeEnabled,
  saveNotificationPreferences,
  type NotificationPreferences,
} from "../lib/notificationPrefs";
import { Loading } from "./Loading";
import { SettingsSaveBar, SettingsSection } from "./SettingsLayout";
import { ToggleSwitch } from "./ToggleSwitch";

type Enabled = Record<NotificationType, boolean>;

const GROUPS: readonly { id: string; title: string; hint: string; types: readonly NotificationType[] }[] = [
  {
    id: "notify-tasks",
    title: "Tasks",
    hint: "When work on the board fails, stalls or needs you.",
    types: ["task_blocked", "task_failed", "task_stuck"],
  },
  {
    id: "notify-agents",
    title: "Agents",
    hint: "When an agent stops in the middle of its work.",
    types: ["agent_died"],
  },
  {
    id: "notify-budgets",
    title: "Budgets",
    hint: "When spending nears or reaches a monthly limit.",
    types: ["budget_warning", "budget_stopped"],
  },
];

const OPTION = new Map(NOTIFICATION_PREF_OPTIONS.map((o) => [o.type, o]));

function enabledFrom(prefs: NotificationPreferences | null): Enabled {
  const map = {} as Enabled;
  for (const t of ALL_NOTIFICATION_TYPES) map[t] = isTypeEnabled(prefs, t);
  return map;
}

function changeCount(saved: Enabled, current: Enabled): number {
  return ALL_NOTIFICATION_TYPES.filter((t) => saved[t] !== current[t]).length;
}

export function NotificationPreferencesPanel() {
  const { token } = useAuth();
  const [saved, setSaved] = useState<Enabled>(() => enabledFrom(null));
  const [enabled, setEnabled] = useState<Enabled>(() => enabledFrom(null));
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [savedNote, setSavedNote] = useState("");
  const [error, setError] = useState("");

  useEffect(() => {
    let cancelled = false;
    // eslint-disable-next-line react-hooks/set-state-in-effect -- fetch-on-mount loading flag; same pattern as PlatformSettingsTab
    setLoading(true);
    void (async () => {
      try {
        const loaded = enabledFrom(await fetchNotificationPreferences(token));
        if (!cancelled) {
          setSaved(loaded);
          setEnabled(loaded);
        }
      } catch (err) {
        if (!cancelled) setError(err instanceof Error ? `Load failed: ${err.message}` : "Load failed.");
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [token]);

  async function save() {
    setSaving(true);
    setError("");
    try {
      const next = enabledFrom(await saveNotificationPreferences(token, buildMutedList(enabled)));
      setSaved(next);
      setEnabled(next);
      setSavedNote("Notification settings saved");
    } catch (err) {
      setError(err instanceof Error ? `Save failed: ${err.message}` : "Save failed.");
    } finally {
      setSaving(false);
    }
  }

  const toggle = (type: NotificationType, next: boolean) => {
    setEnabled((e) => ({ ...e, [type]: next }));
    setSavedNote("");
  };

  const changes = changeCount(saved, enabled);
  const onCount = ALL_NOTIFICATION_TYPES.filter((t) => enabled[t]).length;

  return (
    <div className="settings-body notify-settings">
      <header className="notify-head">
        <h2>Notifications</h2>
        <p>
          Alerts on the bell at the top of every page. They are all on until you turn one off; your choices apply to you
          only. <span className="notify-count">{loading ? <Loading>Loading preferences…</Loading> : `${onCount} of ${ALL_NOTIFICATION_TYPES.length} on`}</span>
        </p>
      </header>
      {GROUPS.map((group) => (
        <SettingsSection key={group.id} id={group.id} title={group.title} hint={group.hint}>
          <div className="settings-card">
            {group.types.map((type) => {
              const opt = OPTION.get(type);
              if (!opt) return null;
              return (
                <div key={type} className="settings-row">
                  <div className="settings-row-text">
                    <span className="settings-row-title">{opt.label}</span>
                    <span className="settings-row-hint">{opt.description}</span>
                  </div>
                  <ToggleSwitch
                    checked={enabled[type]}
                    label={opt.label}
                    disabled={loading || saving}
                    onToggle={(next) => toggle(type, next)}
                  />
                </div>
              );
            })}
          </div>
        </SettingsSection>
      ))}
      <SettingsSaveBar
        changes={changes}
        savedNote={savedNote}
        blockers={[]}
        error={error}
        busy={saving}
        saveDisabled={changes === 0 || saving || loading}
        onDiscard={() => setEnabled(saved)}
        onSave={() => void save()}
      />
    </div>
  );
}
