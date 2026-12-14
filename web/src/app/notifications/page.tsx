"use client";

// T-53: the full notifications page, reachable from the bell popover's
// "All notifications" link. The popover is a preview (latest 50); this
// page lists every alert with paging and the full action set:
//   * Mark all as read (header button, POST /notifications/read-all)
//   * Delete selected rows (checkbox multi-select, DELETE /notifications/{id})
//   * Delete all (confirm-gated, DELETE /notifications/all)
// Rows follow the bell's conventions: unread rows are highlighted and
// click-to-read, type chips and severity borders come from the shared
// notifications lib, and items deep-link to their task/costs page.

import { useCallback, useEffect, useMemo, useState } from "react";
import Link from "next/link";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { EmptyState } from "../../components/EmptyState";
import { DEFAULT_PAGE_SIZE, Pager, pageCount } from "../../components/Pager";
import { apiDelete, apiGetWithTotal, apiPost, type AppNotification } from "../../lib/api";
import { useAuth } from "../../lib/auth";
import { formatRelativeTime } from "../../lib/format";
import { toggleItem, toggleSelectAll } from "../../lib/inboxGroups";
import {
  isUnread,
  notificationLink,
  notificationMeta,
  notificationSeverityClass,
  unreadCount,
} from "../../lib/notifications";
import { Select } from "../../components/Select";

function errMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

function asArray<T>(value: unknown): T[] {
  return Array.isArray(value) ? value : [];
}

function buildQuery(unreadOnly: boolean, limit: number, offset: number): string {
  const params = new URLSearchParams();
  if (unreadOnly) params.set("unread", "true");
  params.set("limit", String(limit));
  if (offset > 0) params.set("offset", String(offset));
  return `?${params.toString()}`;
}

function NoNotifications({ loading }: { readonly loading: boolean }) {
  if (loading) {
    return <EmptyState title="Loading your notifications…" hint="Task failures, stuck tasks, agent alerts and budget events." />;
  }
  return (
    <EmptyState
      title="No notifications"
      hint="Task failures, stuck tasks, agent alerts and budget events land here. Nothing needs you right now."
    />
  );
}

export default function NotificationsPage() {
  const { token, authed } = useAuth();

  const [items, setItems] = useState<AppNotification[]>([]);
  const [unreadOnly, setUnreadOnly] = useState(false);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [selectedIds, setSelectedIds] = useState<ReadonlySet<string>>(new Set());
  const [pendingDeleteSelected, setPendingDeleteSelected] = useState(false);
  const [pendingDeleteAll, setPendingDeleteAll] = useState(false);

  const load = useCallback(async () => {
    if (!authed) return;
    try {
      const query = buildQuery(unreadOnly, pageSize, (page - 1) * pageSize);
      const { items: pageItems, total: totalCount } = await apiGetWithTotal<AppNotification[]>(
        `/notifications${query}`,
        token,
      );
      setItems(asArray<AppNotification>(pageItems));
      setTotal(totalCount);
      setError("");
    } catch (err) {
      setError(errMessage(err, "notification fetch failed"));
    } finally {
      setLoading(false);
    }
  }, [authed, token, unreadOnly, page, pageSize]);

  useEffect(() => {
    // Reload-on-filter effect by design; every setState in load() lands
    // after an await, never synchronously during the effect body.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    load().catch(() => undefined);
  }, [load]);

  const unread = useMemo(() => unreadCount(items), [items]);
  const visibleIds = useMemo(() => items.map((n) => n.id), [items]);
  const allVisibleSelected =
    visibleIds.length > 0 && visibleIds.every((id) => selectedIds.has(id));

  // Filter/page-size changes clear the selection (bulk actions must never
  // touch rows the user can no longer see) and jump back to page 1.
  const changeUnreadOnly = useCallback((value: boolean) => {
    setUnreadOnly(value);
    setSelectedIds(new Set());
    setPage(1);
  }, []);
  const changePageSize = useCallback((size: number) => {
    setPageSize(size);
    setSelectedIds(new Set());
    setPage(1);
  }, []);

  // After removing rows, shrink the known total and step back a page if
  // the current one fell off the end.
  const accountRemoval = useCallback(
    (removed: number) => {
      const nextTotal = Math.max(0, total - removed);
      setTotal(nextTotal);
      const pages = pageCount(nextTotal, pageSize);
      if (page > pages) setPage(pages);
    },
    [total, page, pageSize],
  );

  const markRead = useCallback(
    async (id: string) => {
      setItems((prev) =>
        prev.map((n) => (n.id === id ? { ...n, read_at: new Date().toISOString() } : n)),
      );
      try {
        await apiPost(`/notifications/${id}/read`, token, {});
      } catch {
        // Transient: a manual refresh re-syncs; never block the UI.
      }
    },
    [token],
  );

  const openItem = useCallback(
    (n: AppNotification) => {
      if (isUnread(n.read_at)) markRead(n.id).catch(() => undefined);
    },
    [markRead],
  );

  const doMarkAllRead = useCallback(async () => {
    try {
      await apiPost("/notifications/read-all", token, {});
      setItems((prev) =>
        prev.map((n) => (isUnread(n.read_at) ? { ...n, read_at: new Date().toISOString() } : n)),
      );
      setError("");
    } catch (err) {
      setError(errMessage(err, "mark all read failed"));
    }
  }, [token]);

  const doDeleteSelected = useCallback(async () => {
    const ids = [...selectedIds];
    let removed = 0;
    try {
      for (const id of ids) {
        await apiDelete(`/notifications/${id}`, token);
        removed += 1;
      }
      setItems((prev) => prev.filter((n) => !selectedIds.has(n.id)));
      accountRemoval(removed);
      setError("");
    } catch (err) {
      setError(errMessage(err, "delete failed"));
      if (removed > 0) accountRemoval(removed);
    } finally {
      setSelectedIds(new Set());
      setPendingDeleteSelected(false);
    }
  }, [selectedIds, token, accountRemoval]);

  const doDeleteAll = useCallback(async () => {
    try {
      await apiDelete("/notifications/all", token);
      setItems([]);
      setTotal(0);
      setPage(1);
      setSelectedIds(new Set());
      setError("");
    } catch (err) {
      setError(errMessage(err, "delete all failed"));
    } finally {
      setPendingDeleteAll(false);
    }
  }, [token]);

  const toggleSelected = useCallback((id: string) => {
    setSelectedIds((prev) => toggleItem(prev, id));
  }, []);

  return (
    <AuthGate>
      <AppShell>
        <div className="inbox-header">
          <h1 className="page-title">
            {unread > 0 ? `Notifications — ${unread} new` : "Notifications"}
          </h1>
          <div className="notif-page-controls">
            <fieldset
              className="inbox-bulk"
              style={{ border: "none", padding: 0, margin: 0, minWidth: 0 }}
              aria-label="Bulk actions"
            >
              <button
                type="button"
                className="btn btn-small"
                onClick={() => {
                  doMarkAllRead().catch(() => undefined);
                }}
              >
                Mark all as read
              </button>
              <button
                type="button"
                className="btn btn-small btn-danger"
                disabled={selectedIds.size === 0}
                onClick={() => setPendingDeleteSelected(true)}
              >
                Delete selected
              </button>
              <button
                type="button"
                className="btn btn-small btn-danger"
                disabled={total === 0}
                onClick={() => setPendingDeleteAll(true)}
              >
                Delete all
              </button>
              {selectedIds.size > 0 ? (
                <span className="inbox-selection-count">{selectedIds.size} selected</span>
              ) : null}
            </fieldset>
            <label className="inbox-filter">
              <span>Show</span>
              <Select
                value={unreadOnly ? "unread" : "all"}
                onChange={(v) => changeUnreadOnly(v === "unread")}
                options={[
                  { value: "all", label: "All notifications" },
                  { value: "unread", label: "Unread only" },
                ]}
              />
            </label>
          </div>
        </div>
        {error ? <div className="notice error">{error}</div> : null}
        {items.length === 0 ? (
          <NoNotifications loading={loading} />
        ) : (
          <>
            <div className="notif-page-columns">
              <input
                type="checkbox"
                className="inbox-checkbox"
                checked={allVisibleSelected}
                aria-label="Select all visible notifications"
                onChange={() => setSelectedIds((prev) => toggleSelectAll(prev, visibleIds))}
              />
              <span>Notification</span>
              <span>Time</span>
            </div>
            <div className="notif-page-list">
              {items.map((n) => {
                const meta = notificationMeta(n);
                const href = notificationLink(n);
                return (
                  <div
                    key={n.id}
                    className={`notif-page-item ${
                      isUnread(n.read_at) ? "notif-unread" : "notif-read"
                    } ${notificationSeverityClass(n.severity)}`}
                  >
                    <input
                      type="checkbox"
                      className="inbox-checkbox"
                      checked={selectedIds.has(n.id)}
                      aria-label={`Select: ${n.message}`}
                      onChange={() => toggleSelected(n.id)}
                    />
                    <div className="notif-page-item-main">
                      <span className={`chip ${meta.className}`}>{meta.label}</span>
                      {href ? (
                        <Link
                          className="notif-page-message notif-message-link"
                          href={href}
                          onClick={() => openItem(n)}
                        >
                          {n.message}
                        </Link>
                      ) : (
                        <button
                          type="button"
                          className="notif-item-main-btn notif-page-message"
                          onClick={() => openItem(n)}
                        >
                          {n.message}
                        </button>
                      )}
                    </div>
                    <div className="notif-page-actions">
                      <span className="notif-time">{formatRelativeTime(n.created_at)}</span>
                      {isUnread(n.read_at) ? (
                        <button
                          type="button"
                          className="btn btn-small"
                          onClick={() => {
                            markRead(n.id).catch(() => undefined);
                          }}
                        >
                          Mark read
                        </button>
                      ) : null}
                    </div>
                  </div>
                );
              })}
            </div>
            <Pager
              page={page}
              pageSize={pageSize}
              total={total}
              onPageChange={setPage}
              onPageSizeChange={changePageSize}
            />
          </>
        )}
        {pendingDeleteSelected ? (
          <ConfirmDialog
            title="Delete selected notifications"
            body={`Deleting these ${selectedIds.size} notifications is permanent. Continue?`}
            confirmLabel="Delete"
            onConfirm={doDeleteSelected}
            onClose={() => setPendingDeleteSelected(false)}
          />
        ) : null}
        {pendingDeleteAll ? (
          <ConfirmDialog
            title="Delete all notifications"
            body={`This permanently removes all ${total} of your notifications, read and unread alike. Continue?`}
            confirmLabel="Delete all"
            onConfirm={doDeleteAll}
            onClose={() => setPendingDeleteAll(false)}
          />
        ) : null}
      </AppShell>
    </AuthGate>
  );
}
