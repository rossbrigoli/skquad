"use client";

// T-53: the full notifications screen. The top-bar bell popover is a
// preview; this page lists every notification and is the only place
// notifications can be deleted — one at a time or all at once — plus a
// bulk "Mark all as read". Rows reuse the bell's presentation helpers
// (lib/notifications) so chips, severity stripes and deep links stay
// consistent between the two surfaces.

import { useCallback, useEffect, useState } from "react";
import Link from "next/link";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { EmptyState } from "../../components/EmptyState";
import {
  apiDelete,
  apiDeleteWithBody,
  apiGet,
  apiPost,
  type AppNotification,
} from "../../lib/api";
import { useAuth } from "../../lib/auth";
import { formatRelativeTime } from "../../lib/format";
import {
  isUnread,
  notificationLink,
  notificationMeta,
  notificationSeverityClass,
  unreadCount,
} from "../../lib/notifications";

// The backend caps a single listing at 200 rows; the page asks for the
// maximum so the "all notifications" promise holds for realistic volumes.
const LIST_LIMIT = 200;

function errMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

function asArray<T>(value: unknown): T[] {
  return Array.isArray(value) ? value : [];
}

export default function NotificationsPage() {
  const { token, authed } = useAuth();
  const [items, setItems] = useState<AppNotification[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [unreadOnly, setUnreadOnly] = useState(false);
  const [confirmDeleteAll, setConfirmDeleteAll] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    if (!authed) {
      setItems([]);
      setLoading(false);
      return;
    }
    setLoading(true);
    try {
      const query = unreadOnly ? `?unread=true&limit=${LIST_LIMIT}` : `?limit=${LIST_LIMIT}`;
      const next = await apiGet<AppNotification[]>(`/notifications${query}`, token);
      setItems(asArray<AppNotification>(next));
      setError("");
    } catch (err) {
      setError(errMessage(err, "failed to load notifications"));
    } finally {
      setLoading(false);
    }
  }, [authed, token, unreadOnly]);

  useEffect(() => {
    // Filter-driven refetch by design; setState lands after an await.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    refresh().catch(() => undefined);
  }, [refresh]);

  const markRead = useCallback(async (id: string) => {
    try {
      const updated = await apiPost<AppNotification>(`/notifications/${id}/read`, token, {});
      setItems((prev) => prev.map((n) => (n.id === id ? updated : n)));
    } catch (err) {
      setError(errMessage(err, "mark read failed"));
    }
  }, [token]);

  const markAllRead = useCallback(async () => {
    try {
      await apiPost("/notifications/read-all", token, {});
      setItems((prev) =>
        prev.map((n) => (isUnread(n.read_at) ? { ...n, read_at: new Date().toISOString() } : n)),
      );
    } catch (err) {
      setError(errMessage(err, "mark all read failed"));
    }
  }, [token]);

  const deleteOne = useCallback(async (id: string) => {
    try {
      await apiDelete(`/notifications/${id}`, token);
      setItems((prev) => prev.filter((n) => n.id !== id));
    } catch (err) {
      setError(errMessage(err, "delete failed"));
    }
  }, [token]);

  const deleteAll = useCallback(async () => {
    try {
      await apiDeleteWithBody<{ deleted: number }>("/notifications", token, {});
      setItems([]);
    } catch (err) {
      setError(errMessage(err, "delete all failed"));
    } finally {
      setConfirmDeleteAll(null);
    }
  }, [token]);

  const unread = unreadCount(items);

  return (
    <AuthGate>
      <AppShell>
        <div className="inbox-header">
          <h1 className="page-title">
            Notifications{unread > 0 ? ` — ${unread} unread` : ""}
          </h1>
          <div className="inbox-controls">
            <label className="inbox-filter">
              <span>Show</span>
              <select
                className="form-control"
                value={unreadOnly ? "unread" : "all"}
                onChange={(e) => setUnreadOnly(e.target.value === "unread")}
              >
                <option value="all">All</option>
                <option value="unread">Unread only</option>
              </select>
            </label>
            <button
              type="button"
              className="btn"
              disabled={unread === 0}
              onClick={() => { markAllRead().catch(() => undefined); }}
            >
              Mark all as read
            </button>
            <button
              type="button"
              className="btn btn-danger"
              disabled={items.length === 0}
              onClick={() => setConfirmDeleteAll(String(items.length))}
            >
              Delete all
            </button>
          </div>
        </div>
        {error ? <div className="notice error">{error}</div> : null}
        {loading && items.length === 0 ? (
          <EmptyState title="Loading notifications…" hint="Task failures, stuck work, and alerts." />
        ) : items.length === 0 ? (
          <EmptyState
            title={unreadOnly ? "No unread notifications" : "No notifications"}
            hint="Task failures, stuck work, agent deaths, and blocked-task alerts land here."
          />
        ) : (
          <ul className="notif-page-list">
            {items.map((n) => {
              const meta = notificationMeta(n);
              const href = notificationLink(n);
              return (
                <li
                  key={n.id}
                  className={`notif-item ${isUnread(n.read_at) ? "notif-unread" : "notif-read"} ${notificationSeverityClass(n.severity)}`}
                >
                  <div className="notif-item-main">
                    <span className={`chip ${meta.className}`}>{meta.label}</span>
                    {href ? (
                      <Link
                        className="notif-message notif-message-link"
                        href={href}
                        onClick={() => {
                          if (isUnread(n.read_at)) markRead(n.id).catch(() => undefined);
                        }}
                      >
                        {n.message}
                      </Link>
                    ) : (
                      <span className="notif-message">{n.message}</span>
                    )}
                    <span className="notif-time">{formatRelativeTime(n.created_at)}</span>
                  </div>
                  <div className="notif-page-actions">
                    {isUnread(n.read_at) ? (
                      <button
                        type="button"
                        className="btn btn-small"
                        onClick={() => { markRead(n.id).catch(() => undefined); }}
                      >
                        Mark read
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className="btn btn-small btn-danger"
                      onClick={() => { deleteOne(n.id).catch(() => undefined); }}
                    >
                      Delete
                    </button>
                  </div>
                </li>
              );
            })}
          </ul>
        )}
        {confirmDeleteAll ? (
          <ConfirmDialog
            title="Delete all notifications"
            body={`This permanently removes all ${confirmDeleteAll} notifications, read and unread. Continue?`}
            confirmLabel="Delete all"
            onConfirm={deleteAll}
            onClose={() => setConfirmDeleteAll(null)}
          />
        ) : null}
      </AppShell>
    </AuthGate>
  );
}
