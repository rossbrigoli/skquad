"use client";

// S-224 (S-203 WP2): admin Budget tab. Platform-wide budget knobs
// (default for new users / global max / optional platform monthly limit)
// plus a per-user budget editor with current-month spend. Talks to the
// WP1 endpoints only; the server enforces platform_admin, the page also
// hides the whole tab from non-admins (defence in depth).
//
// S-400 (UI v3): one Save for the whole tab instead of a button per row.
// Every field is validated first (planBudgetSave); the platform knobs are
// written before the user budgets, so a new maximum applies to them. Money
// shows to 2 decimals and every amount input carries a $ prefix. Users
// read as a table with this month's spend against their budget.

import { useCallback, useEffect, useMemo, useState } from "react";
import { apiGet, apiPut } from "../lib/api";
import { formatMoneyCents } from "../lib/format";
import {
  budgetKnobInputs,
  budgetSpendRatio,
  knobToInput,
  planBudgetSave,
  type AdminBudgetsPayload,
  type BudgetKnobInputs,
  type CostBudgetStatus,
  type PlatformBudgetPutResponse,
} from "../lib/costs";
import { Loading } from "./Loading";

// userLabel picks the most human identifier available for a budget row.
// Falls back through name -> email -> id so the row is never blank.
function userLabel(user: { name?: string; email?: string; user_id: string }): string {
  if (user.name) {
    return user.name;
  }
  if (user.email) {
    return user.email;
  }
  return user.user_id;
}

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

function initialUserInputs(payload: AdminBudgetsPayload): Record<string, string> {
  return Object.fromEntries(payload.users.map((u) => [u.user_id, knobToInput(u.monthly_budget_usd)]));
}

// MoneyInput: an amount field with a $ prefix, aligned in its column.
function MoneyInput({
  id,
  label,
  value,
  placeholder,
  error,
  onChange,
}: {
  readonly id: string;
  readonly label: string;
  readonly value: string;
  readonly placeholder?: string;
  readonly error?: string;
  readonly onChange: (value: string) => void;
}) {
  return (
    <span className={error ? "money-input is-invalid" : "money-input"}>
      <span className="money-input-prefix" aria-hidden="true">
        $
      </span>
      <input
        id={id}
        type="text"
        inputMode="decimal"
        aria-label={label}
        aria-invalid={error ? true : undefined}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
    </span>
  );
}

const KNOBS: { key: keyof BudgetKnobInputs; label: string; placeholder: string; hint: string }[] = [
  {
    key: "defaultMonthly",
    label: "Default monthly budget",
    placeholder: "No default",
    hint: "For users without their own budget.",
  },
  {
    key: "max",
    label: "Maximum per user",
    placeholder: "No maximum",
    hint: "Lowering it brings higher user budgets down to it.",
  },
  {
    key: "platformLimit",
    label: "Platform monthly limit",
    placeholder: "No limit",
    hint: "Stops new turns platform-wide once reached.",
  },
];

function PlatformLimits({
  payload,
  knobs,
  errors,
  onChange,
}: {
  readonly payload: AdminBudgetsPayload;
  readonly knobs: BudgetKnobInputs;
  readonly errors: Record<string, string>;
  readonly onChange: (knobs: BudgetKnobInputs) => void;
}) {
  return (
    <section className="settings-section" aria-labelledby="budget-platform-title">
      <header className="settings-section-head">
        <div>
          <h2 id="budget-platform-title">Platform limits</h2>
          <p>Spent this month across the platform: {formatMoneyCents(payload.platform.platform_mtd_cost)}</p>
        </div>
      </header>
      <div className="settings-card">
        <div className="settings-grid cols-3">
          {KNOBS.map((knob) => (
            <label key={knob.key} className="field" htmlFor={`budget-${knob.key}`}>
              <span>{knob.label}</span>
              <MoneyInput
                id={`budget-${knob.key}`}
                label={knob.label}
                value={knobs[knob.key]}
                placeholder={knob.placeholder}
                error={errors[knob.key]}
                onChange={(value) => onChange({ ...knobs, [knob.key]: value })}
              />
              {errors[knob.key] ? (
                <span className="field-error">{errors[knob.key]}</span>
              ) : (
                <span className="field-hint">{knob.hint}</span>
              )}
            </label>
          ))}
        </div>
        {payload.platform.platform_overrun_usd != null ? (
          <div className="notice error" role="alert" style={{ margin: "var(--space-4)" }}>
            The platform is over its monthly limit by {formatMoneyCents(payload.platform.platform_overrun_usd)}. New
            turns are blocked platform-wide until the limit is raised or the month ends.
          </div>
        ) : null}
      </div>
    </section>
  );
}

// SpendBar: the drawn bar is decoration; a visually hidden native <meter>
// carries the value for assistive tech (budgetSpendRatio caps it at 100%).
function SpendBar({ percent, level, label }: { readonly percent: number; readonly level: string; readonly label: string }) {
  return (
    <>
      <span className={`budget-spend-bar is-${level}`} aria-hidden="true">
        <span style={{ width: `${percent}%` }} />
      </span>
      <meter className="sr-only" aria-label={label} min={0} max={100} value={percent} />
    </>
  );
}

function SpendCell({ user }: { readonly user: CostBudgetStatus }) {
  const ratio = budgetSpendRatio(user);
  let level = "ok";
  if (user.over_budget) level = "over";
  else if (ratio != null && ratio >= 0.8) level = "warn";
  let note = "No budget";
  if (user.over_budget) {
    note = `Over by ${formatMoneyCents(user.overrun_usd ?? user.mtd_cost - (user.monthly_budget_usd ?? 0))}`;
  } else if (user.remaining_usd != null) {
    note = `${formatMoneyCents(user.remaining_usd)} left`;
  }
  return (
    <div className="budget-spend">
      <div className="budget-spend-figures">
        <span className="mono">{formatMoneyCents(user.mtd_cost)}</span>
        <span className={user.over_budget ? "budget-spend-note is-over" : "budget-spend-note"}>{note}</span>
      </div>
      {ratio == null ? null : <SpendBar percent={Math.round(ratio * 100)} level={level} label={`Spend for ${userLabel(user)}`} />}
    </div>
  );
}

function UserBudgets({
  users,
  values,
  errors,
  onChange,
}: {
  readonly users: CostBudgetStatus[];
  readonly values: Record<string, string>;
  readonly errors: Record<string, string>;
  readonly onChange: (userId: string, value: string) => void;
}) {
  return (
    <section className="settings-section" aria-labelledby="budget-users-title">
      <header className="settings-section-head">
        <div>
          <h2 id="budget-users-title">User budgets</h2>
          <p>Each user&apos;s monthly budget and what they have spent this month.</p>
        </div>
      </header>
      <div className="settings-card">
        <table className="data-table budget-table">
          <thead>
            <tr>
              <th>User</th>
              <th>Spent this month</th>
              <th className="budget-col-input">Monthly budget</th>
            </tr>
          </thead>
          <tbody>
            {users.map((u) => {
              const error = errors[`user:${u.user_id}`];
              return (
                <tr key={u.user_id}>
                  <td>
                    <span className="entity-title">{userLabel(u)}</span>
                    {u.name && u.email ? <span className="entity-meta budget-user-email">{u.email}</span> : null}
                  </td>
                  <td>
                    <SpendCell user={u} />
                  </td>
                  <td className="budget-col-input">
                    <MoneyInput
                      id={`budget-user-${u.user_id}`}
                      label={`Monthly budget for ${userLabel(u)}`}
                      value={values[u.user_id] ?? ""}
                      placeholder="Default"
                      error={error}
                      onChange={(value) => onChange(u.user_id, value)}
                    />
                    {error ? <span className="field-error">{error}</span> : null}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}

// saveBudgets performs the planned writes: platform first, then users.
// Returns the number of writes that succeeded and the per-field failures.
async function saveBudgets(
  token: string,
  plan: ReturnType<typeof planBudgetSave>,
): Promise<{ saved: number; clamped: number; failures: Record<string, string> }> {
  const failures: Record<string, string> = {};
  let saved = 0;
  let clamped = 0;
  if (Object.keys(plan.platformBody).length > 0) {
    try {
      const resp = await apiPut<PlatformBudgetPutResponse>("/admin/budgets/platform", token, plan.platformBody);
      clamped = resp.clamped_user_budgets ?? 0;
      saved++;
    } catch (err) {
      // Users are checked against the new max: without it, stop here.
      failures.platform = errorMessage(err, "Could not save the platform limits.");
      return { saved, clamped, failures };
    }
  }
  for (const update of plan.userUpdates) {
    try {
      await apiPut(`/admin/budgets/users/${encodeURIComponent(update.userId)}`, token, {
        monthly_budget_usd: update.value,
      });
      saved++;
    } catch (err) {
      failures[`user:${update.userId}`] = errorMessage(err, "Could not save this budget.");
    }
  }
  return { saved, clamped, failures };
}

function savedNote(saved: number, clamped: number): string {
  const changes = saved === 1 ? "1 change" : `${saved} changes`;
  if (clamped === 0) return `Saved ${changes}.`;
  const users = clamped === 1 ? "1 user budget was" : `${clamped} user budgets were`;
  return `Saved ${changes}. ${users} brought down to the new maximum.`;
}

export function AdminBudgetPanel({ token }: { readonly token: string }) {
  const [data, setData] = useState<AdminBudgetsPayload | null>(null);
  const [loadError, setLoadError] = useState("");
  const [loading, setLoading] = useState(true);
  const [knobs, setKnobs] = useState<BudgetKnobInputs>({ defaultMonthly: "", max: "", platformLimit: "" });
  const [userValues, setUserValues] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [saving, setSaving] = useState(false);
  const [note, setNote] = useState("");

  const load = useCallback(async () => {
    try {
      const payload = await apiGet<AdminBudgetsPayload>("/admin/budgets", token);
      setData(payload);
      setKnobs(budgetKnobInputs(payload.platform));
      setUserValues(initialUserInputs(payload));
      setLoadError("");
    } catch (err) {
      setLoadError(errorMessage(err, "Failed to load budgets"));
    } finally {
      setLoading(false);
    }
  }, [token]);

  useEffect(() => {
    // Async fetch: setState lands in callbacks, not the effect body.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    load().catch(() => undefined);
  }, [token, load]);

  const plan = useMemo(() => (data ? planBudgetSave(data, knobs, userValues) : null), [data, knobs, userValues]);
  const dirty = useMemo(() => {
    if (!data) return false;
    const original = budgetKnobInputs(data.platform);
    const knobsChanged = (Object.keys(original) as (keyof BudgetKnobInputs)[]).some((k) => original[k] !== knobs[k]);
    const usersChanged = data.users.some((u) => (userValues[u.user_id] ?? "") !== knobToInput(u.monthly_budget_usd));
    return knobsChanged || usersChanged;
  }, [data, knobs, userValues]);

  if (loading && !data) {
    return <div className="entity-meta"><Loading>Loading budgets…</Loading></div>;
  }
  if (!data || !plan) {
    return <div className="notice error">{loadError || "Budgets unavailable"}</div>;
  }

  const edit = () => {
    setNote("");
    setErrors({});
  };

  const save = async () => {
    if (Object.keys(plan.errors).length > 0) {
      setErrors(plan.errors);
      setNote("");
      return;
    }
    setSaving(true);
    const result = await saveBudgets(token, plan);
    setSaving(false);
    setErrors(result.failures);
    if (Object.keys(result.failures).length === 0) {
      setNote(savedNote(result.saved, result.clamped));
      await load();
      return;
    }
    setNote("");
    if (result.saved > 0) {
      // Reload the saved rows but keep the failed inputs as typed.
      const typed = userValues;
      await load();
      setUserValues((fresh) => {
        const next = { ...fresh };
        for (const key of Object.keys(result.failures)) {
          if (key.startsWith("user:")) next[key.slice(5)] = typed[key.slice(5)] ?? "";
        }
        return next;
      });
    }
  };

  const failedCount = Object.keys(errors).length;
  let state = note || "All changes saved";
  if (failedCount > 0) state = failedCount === 1 ? "1 field needs attention" : `${failedCount} fields need attention`;
  else if (dirty) state = "Unsaved changes";

  return (
    <div className="budget-panel">
      {loadError ? <div className="notice error">{loadError}</div> : null}
      {errors.platform ? <div className="notice error">{errors.platform}</div> : null}
      <PlatformLimits
        payload={data}
        knobs={knobs}
        errors={errors}
        onChange={(next) => {
          setKnobs(next);
          edit();
        }}
      />
      <UserBudgets
        users={data.users}
        values={userValues}
        errors={errors}
        onChange={(userId, value) => {
          setUserValues((prev) => ({ ...prev, [userId]: value }));
          edit();
        }}
      />
      <div className={dirty ? "config-save-bar is-dirty" : "config-save-bar"}>
        <output className="config-save-state">{state}</output>
        <button
          type="button"
          className="btn btn-primary"
          style={{ marginLeft: "auto" }}
          disabled={!dirty || saving}
          onClick={() => {
            save().catch(() => undefined);
          }}
        >
          {saving ? <Loading>Saving…</Loading> : "Save budgets"}
        </button>
      </div>
    </div>
  );
}
