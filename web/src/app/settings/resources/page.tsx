"use client";

// S-401: Settings → Resources is one page (design canvas "Settings,
// resources on one page"). A sticky index with a filter box and counts;
// a table per type that has entries (name, what it points at, granted
// to, billing for APIs, status); the empty types as compact one-line
// rows at the end, each with Add. Tools and MCP servers keep their
// detail routes (tool configuration, MCP tool approval).

import Link from "next/link";
import { useMemo, useState, type ReactNode } from "react";
import { AppShell } from "../../../components/AppShell";
import { AuthGate } from "../../../components/AuthGate";
import { DeleteResourceButton } from "../../../components/DeleteResourceButton";
import { GitResourceModal } from "../../../components/GitResourcePanel";
import { McpServerModal } from "../../../components/McpServerModal";
import { SettingsTabs } from "../../../components/SettingsTabs";
import { ResourceModal } from "../../../components/ResourceRegistryPanel";
import { RestResourceModal } from "../../../components/RestResourcePanel";
import { SshResourceModal } from "../../../components/SshResourcePanel";
import { isPlatformAdmin } from "../../../lib/aimodels";
import { useAuth } from "../../../lib/auth";
import { toolsFromList, type BuiltinToolsList } from "../../../lib/builtinTools";
import {
  billingLabel,
  detailColumn,
  detailValue,
  emptyLine,
  grantedLabel,
  GRANTS_QUERY,
  matchesQuery,
  mcpPendingCount,
  RESOURCE_SECTIONS,
  resourceSummary,
  statusLabel,
  type CountedResource,
  type ResourceSection,
} from "../../../lib/resourceSections";
import { builtinToolItems, mergeToolItems, registryToolItem, toolTileHref, type ToolItem } from "../../../lib/toolsPage";
import { orText } from "../../../lib/format";
import { useApi } from "../../../lib/useApi";

// How many tools show before "Show all".
const TOOLS_FOLDED = 6;

type Editing = { section: ResourceSection; resource: CountedResource | null } | null;

type CountedTools = { tools?: Array<{ name: string; enabled?: boolean; granted_agents?: number }> };

type ToolRow = ToolItem & { granted?: number };

function StatusCell({ status }: { readonly status: string }) {
  return <span className={`status-dot status-${status === "active" ? "on" : "off"}`}>{statusLabel(status)}</span>;
}

// MCP rows show how many enumerated tools still await review.
function PendingToolsCell({ pending }: { readonly pending: number }) {
  if (pending > 0) return <span className="tag tag-attention">{pending} to review</span>;
  return <span className="muted">None</span>;
}

function SectionHead({
  section,
  count,
  action,
}: {
  readonly section: ResourceSection;
  readonly count: number;
  readonly action?: ReactNode;
}) {
  return (
    <header className="settings-section-head">
      <div>
        <h2 id={`${section.id}-title`}>
          {section.label}
          <span className="section-count">{count}</span>
        </h2>
        <p>{section.hint}</p>
      </div>
      {action}
    </header>
  );
}

function ToolsSection({
  section,
  items,
  error,
  isAdmin,
  onAdd,
  filtering,
}: {
  readonly section: ResourceSection;
  readonly items: ToolRow[];
  readonly error: string;
  readonly isAdmin: boolean;
  readonly onAdd: () => void;
  readonly filtering: boolean;
}) {
  const [expanded, setExpanded] = useState(false);
  const shown = expanded || filtering ? items : items.slice(0, TOOLS_FOLDED);
  return (
    <section id={section.id} className="settings-section" aria-labelledby={`${section.id}-title`}>
      <SectionHead
        section={section}
        count={items.length}
        action={
          isAdmin ? (
            <button type="button" className="btn btn-sm" onClick={onAdd}>
              {section.addLabel}
            </button>
          ) : null
        }
      />
      {error ? <div className="notice error">{error}</div> : null}
      <div className="panel-card">
        <table className="data-table resource-table">
          <thead>
            <tr>
              <th scope="col">Tool</th>
              <th scope="col">What it does</th>
              <th scope="col">Granted to</th>
              <th scope="col">State</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((t) => (
              <tr key={t.id}>
                <th scope="row">
                  <Link href={toolTileHref(t.id)} className="resource-link mono" aria-label={`Configure ${t.name}`}>
                    {t.name}
                  </Link>
                  {t.kind === "registry" ? <span className="tag">Registered</span> : null}
                </th>
                <td className="resource-detail" title={t.description || undefined}>
                  {t.description || "—"}
                </td>
                <td>{grantedLabel(t.granted)}</td>
                <td>
                  <span className={`status-dot status-${t.enabled ? "on" : "off"}`}>{t.enabled ? "Enabled" : "Disabled"}</span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!filtering && items.length > TOOLS_FOLDED ? (
        <button type="button" className="link-button" onClick={() => setExpanded((v) => !v)} aria-expanded={expanded}>
          {expanded ? "Show fewer tools" : `Show all ${items.length} tools`}
        </button>
      ) : null}
    </section>
  );
}

function RegistrySection({
  section,
  items,
  error,
  isAdmin,
  onAdd,
  onEdit,
  onDeleted,
}: {
  readonly section: ResourceSection;
  readonly items: CountedResource[];
  readonly error: string;
  readonly isAdmin: boolean;
  readonly onAdd: () => void;
  readonly onEdit: (r: CountedResource) => void;
  readonly onDeleted: () => void;
}) {
  const canAdd = isAdmin && section.editor !== "none";
  const isMcp = section.key === "mcp";
  const showBilling = section.key === "apis";
  const showActions = isAdmin && !isMcp;
  return (
    <section id={section.id} className="settings-section" aria-labelledby={`${section.id}-title`}>
      <SectionHead
        section={section}
        count={items.length}
        action={
          canAdd ? (
            <button type="button" className="btn btn-sm" onClick={onAdd}>
              {section.addLabel}
            </button>
          ) : null
        }
      />
      {error ? <div className="notice error">{error}</div> : null}
      <div className="panel-card">
        <table className="data-table resource-table">
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">{detailColumn(section.key)}</th>
              <th scope="col">{isMcp ? "Tools to review" : "Granted to"}</th>
              {showBilling ? <th scope="col">Billing</th> : null}
              <th scope="col">Status</th>
              {showActions ? (
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              ) : null}
            </tr>
          </thead>
          <tbody>
            {items.map((r) => {
              const pending = isMcp ? mcpPendingCount(r) : 0;
              return (
                <tr key={r.id}>
                  <th scope="row">
                    {isMcp ? (
                      <Link href={`/settings/resources/mcp/${r.id}`} className="resource-link" aria-label={`Review ${r.name} tools`}>
                        {r.name}
                      </Link>
                    ) : (
                      r.name
                    )}
                  </th>
                  <td className="resource-detail mono" title={orText(resourceSummary(section.key, r), undefined)}>
                    {detailValue(section.key, r)}
                  </td>
                  <td>
                    {isMcp ? <PendingToolsCell pending={pending} /> : grantedLabel(r.granted_agents)}
                  </td>
                  {showBilling ? <td className="muted">{billingLabel(r)}</td> : null}
                  <td>
                    <StatusCell status={r.status} />
                  </td>
                  {showActions ? (
                    <td className="row-actions">
                      <button type="button" className="btn btn-sm" onClick={() => onEdit(r)}>
                        Edit
                      </button>
                      <DeleteResourceButton path={`/registry/${section.key}/${r.id}`} name={r.name} onDeleted={onDeleted} />
                    </td>
                  ) : null}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}

// EmptySections lists the types with no entries as compact rows.
function EmptySections({
  sections,
  isAdmin,
  onAdd,
}: {
  readonly sections: ResourceSection[];
  readonly isAdmin: boolean;
  readonly onAdd: (s: ResourceSection) => void;
}) {
  if (sections.length === 0) return null;
  return (
    <div className="resource-empty-list">
      {sections.map((s) => (
        <section key={s.id} id={s.id} className="resource-empty-row" aria-labelledby={`${s.id}-title`}>
          <h2 id={`${s.id}-title`}>{s.label}</h2>
          <span className="resource-empty-text">{emptyLine(s)}</span>
          {isAdmin && s.editor !== "none" ? (
            <button type="button" className="btn btn-sm" onClick={() => onAdd(s)} aria-label={s.addLabel}>
              Add
            </button>
          ) : null}
        </section>
      ))}
    </div>
  );
}

function EditorModal({
  editing,
  onClose,
  onSaved,
}: {
  readonly editing: NonNullable<Editing>;
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const { section, resource } = editing;
  switch (section.editor) {
    case "rest":
      return <RestResourceModal resource={resource} onClose={onClose} onSaved={onSaved} />;
    case "git":
      return <GitResourceModal resource={resource} onClose={onClose} onSaved={onSaved} />;
    case "ssh":
      return <SshResourceModal resource={resource} onClose={onClose} onSaved={onSaved} />;
    case "mcp":
      // Add only: an MCP server is changed on its own page.
      return <McpServerModal onClose={onClose} onSaved={onSaved} />;
    case "generic":
      return <ResourceModal resourceType={section.key} resource={resource} onClose={onClose} onSaved={onSaved} />;
    default:
      return null;
  }
}

export default function ResourcesPage() {
  const { user } = useAuth();
  const isAdmin = isPlatformAdmin(user?.role);
  const [editing, setEditing] = useState<Editing>(null);
  const [query, setQuery] = useState("");

  // One list per registry type, with grant counts; built-in tool configs
  // are admin-only (the empty path makes useApi a no-op for other roles).
  const lists = {
    tools: useApi<CountedResource[]>(`/registry/tools?${GRANTS_QUERY}`, 60000),
    apis: useApi<CountedResource[]>(`/registry/apis?${GRANTS_QUERY}`, 60000),
    mcp: useApi<CountedResource[]>("/registry/mcp", 60000),
    git: useApi<CountedResource[]>(`/registry/git?${GRANTS_QUERY}`, 60000),
    ssh: useApi<CountedResource[]>(`/registry/ssh?${GRANTS_QUERY}`, 60000),
    "knowledge-bases": useApi<CountedResource[]>(`/registry/knowledge-bases?${GRANTS_QUERY}`, 60000),
    skills: useApi<CountedResource[]>(`/registry/skills?${GRANTS_QUERY}`, 60000),
    "project-workspaces": useApi<CountedResource[]>(`/registry/project-workspaces?${GRANTS_QUERY}`, 60000),
  } as const;
  const builtins = useApi<CountedTools>(isAdmin ? `/admin/tools?${GRANTS_QUERY}` : "", 0);

  const toolItems = useMemo<ToolRow[]>(() => {
    const counts = new Map((builtins.data?.tools ?? []).map((t) => [t.name, t.granted_agents]));
    const registry = new Map((lists.tools.data ?? []).map((r) => [r.id, r.granted_agents]));
    return mergeToolItems(
      builtinToolItems(toolsFromList(builtins.data as BuiltinToolsList | null)),
      (lists.tools.data ?? []).map(registryToolItem),
    ).map((t) => ({ ...t, granted: t.kind === "builtin" ? counts.get(t.name) : registry.get(t.id) }));
  }, [builtins.data, lists.tools.data]);

  function listFor(key: string) {
    return lists[key as keyof typeof lists];
  }

  const toolsLoading = lists.tools.loading || (isAdmin && builtins.loading);
  const filtering = query.trim() !== "";
  const visibleTools = toolItems.filter((t) => matchesQuery(query, t.name, t.description));
  const visible = (key: string): CountedResource[] =>
    (listFor(key).data ?? []).filter((r) =>
      matchesQuery(query, r.name, detailValue(key, r), resourceSummary(key, r)),
    );

  function countFor(section: ResourceSection): number | null {
    if (section.key === "tools") return toolsLoading && toolItems.length === 0 ? null : visibleTools.length;
    const l = listFor(section.key);
    return l.loading && !l.data ? null : visible(section.key).length;
  }

  function isLoading(section: ResourceSection): boolean {
    if (section.key === "tools") return toolsLoading && toolItems.length === 0;
    const l = listFor(section.key);
    return l.loading && !l.data;
  }

  function errorFor(section: ResourceSection): string {
    if (section.key === "tools") return lists.tools.error || (isAdmin ? builtins.error : "");
    return listFor(section.key).error;
  }

  // A type with entries (or a load error) gets its own section; the
  // empty ones are listed compactly at the end.
  const filled = RESOURCE_SECTIONS.filter((s) => errorFor(s) !== "" || (!isLoading(s) && (countFor(s) ?? 0) > 0));
  const empty = RESOURCE_SECTIONS.filter((s) => errorFor(s) === "" && !isLoading(s) && (countFor(s) ?? 0) === 0);

  return (
    <AuthGate>
      <AppShell>
        {/* S-416: the Settings title and tab bar stay on this page
            (SettingsResources board), so the other tabs are one click away. */}
        <h1 className="page-title">Settings</h1>
        <SettingsTabs activeTab="resources" isAdmin={isAdmin} />
        {!isAdmin ? (
          <div className="notice" style={{ marginBottom: "var(--space-4)" }}>
            You are signed in as <strong>{user?.role ?? "user"}</strong>. Registering or changing resources requires the{" "}
            <strong>platform_admin</strong> role.
          </div>
        ) : null}
        <div className="settings-layout resources-layout">
          <nav className="settings-nav" aria-label="Resource types">
            <input
              type="search"
              className="nav-filter"
              placeholder="Filter resources"
              aria-label="Filter resources"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            {RESOURCE_SECTIONS.map((s) => {
              const n = countFor(s);
              return (
                <a key={s.id} href={`#${s.id}`}>
                  <span>{s.label}</span>
                  <span className="nav-count">{n ?? "…"}</span>
                </a>
              );
            })}
          </nav>
          <div className="settings-body">
            {filled.map((s) =>
              s.key === "tools" ? (
                <ToolsSection
                  key={s.id}
                  section={s}
                  items={visibleTools}
                  error={errorFor(s)}
                  isAdmin={isAdmin}
                  filtering={filtering}
                  onAdd={() => setEditing({ section: s, resource: null })}
                />
              ) : (
                <RegistrySection
                  key={s.id}
                  section={s}
                  items={visible(s.key)}
                  error={errorFor(s)}
                  isAdmin={isAdmin}
                  onAdd={() => setEditing({ section: s, resource: null })}
                  onEdit={(r) => setEditing({ section: s, resource: r })}
                  onDeleted={() => listFor(s.key).refresh()}
                />
              ),
            )}
            {filtering && filled.length === 0 ? (
              <p className="resource-empty-text">Nothing matches “{query.trim()}”.</p>
            ) : null}
            {filtering ? null : (
              <EmptySections
                sections={empty}
                isAdmin={isAdmin}
                onAdd={(s) => setEditing({ section: s, resource: null })}
              />
            )}
          </div>
        </div>
        {editing ? (
          <EditorModal
            editing={editing}
            onClose={() => setEditing(null)}
            onSaved={() => {
              if (editing.section.key === "tools") lists.tools.refresh();
              else listFor(editing.section.key).refresh();
              setEditing(null);
            }}
          />
        ) : null}
      </AppShell>
    </AuthGate>
  );
}
