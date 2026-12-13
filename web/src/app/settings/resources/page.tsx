"use client";

// S-401: Settings → Resources is one page. One section per resource type
// (Tools, APIs, MCP servers, Git repos, SSH hosts, Knowledge bases,
// Skills, Project workspaces) with an in-page index and counts, Add per
// section and a one-line empty state. Tools and MCP servers keep their
// detail routes (tool configuration, MCP tool approval).

import Link from "next/link";
import { useMemo, useState, type ReactNode } from "react";
import { AppShell } from "../../../components/AppShell";
import { AuthGate } from "../../../components/AuthGate";
import { DeleteResourceButton } from "../../../components/DeleteResourceButton";
import { GitResourceModal } from "../../../components/GitResourcePanel";
import { ResourceModal } from "../../../components/ResourceRegistryPanel";
import { RestResourceModal } from "../../../components/RestResourcePanel";
import { SshResourceModal } from "../../../components/SshResourcePanel";
import type { RegistryResource } from "../../../lib/api";
import { isPlatformAdmin } from "../../../lib/aimodels";
import { useAuth } from "../../../lib/auth";
import { toolsFromList, type BuiltinToolsList } from "../../../lib/builtinTools";
import {
  emptyLine,
  mcpPendingCount,
  RESOURCE_SECTIONS,
  resourceSummary,
  statusLabel,
  type ResourceSection,
} from "../../../lib/resourceSections";
import { builtinToolItems, mergeToolItems, registryToolItem, toolTileHref, type ToolItem } from "../../../lib/toolsPage";
import { useApi } from "../../../lib/useApi";

type Editing = { section: ResourceSection; resource: RegistryResource | null } | null;

function SectionShell({
  section,
  count,
  action,
  children,
}: {
  readonly section: ResourceSection;
  readonly count: number | null;
  readonly action?: ReactNode;
  readonly children: ReactNode;
}) {
  return (
    <section id={section.id} className="settings-section" aria-labelledby={`${section.id}-title`}>
      <header className="settings-section-head">
        <div>
          <h2 id={`${section.id}-title`}>
            {section.label}
            {count !== null ? <span className="section-count">{count}</span> : null}
          </h2>
          <p>{section.hint}</p>
        </div>
        {action}
      </header>
      {children}
    </section>
  );
}

function ToolsSection({
  section,
  items,
  loading,
  error,
  isAdmin,
  onAdd,
}: {
  readonly section: ResourceSection;
  readonly items: ToolItem[];
  readonly loading: boolean;
  readonly error: string;
  readonly isAdmin: boolean;
  readonly onAdd: () => void;
}) {
  return (
    <SectionShell
      section={section}
      count={loading && items.length === 0 ? null : items.length}
      action={
        isAdmin ? (
          <button type="button" className="btn btn-sm" onClick={onAdd}>
            {section.addLabel}
          </button>
        ) : null
      }
    >
      {error ? <div className="notice error">{error}</div> : null}
      {items.length === 0 ? (
        loading ? null : <p className="resource-empty">{emptyLine(section, isAdmin)}</p>
      ) : (
        <div className="panel-card">
          <table className="data-table resource-table">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Type</th>
                <th scope="col">State</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {items.map((t) => (
                <tr key={t.id}>
                  <th scope="row">
                    <span className="resource-name">{t.name}</span>
                    {t.description ? (
                      <span className="resource-summary" title={t.description}>
                        {t.description}
                      </span>
                    ) : null}
                  </th>
                  <td>{t.kind === "builtin" ? "Built-in" : "Registered"}</td>
                  <td>
                    <span className={t.enabled ? "state-on" : "state-off"}>{t.enabled ? "Enabled" : "Disabled"}</span>
                  </td>
                  <td className="row-actions">
                    <Link href={toolTileHref(t.id)} className="btn btn-sm" aria-label={`Configure ${t.name}`}>
                      Configure
                    </Link>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </SectionShell>
  );
}

function RegistrySection({
  section,
  items,
  loading,
  error,
  isAdmin,
  onAdd,
  onEdit,
  onDeleted,
}: {
  readonly section: ResourceSection;
  readonly items: RegistryResource[];
  readonly loading: boolean;
  readonly error: string;
  readonly isAdmin: boolean;
  readonly onAdd: () => void;
  readonly onEdit: (r: RegistryResource) => void;
  readonly onDeleted: () => void;
}) {
  const canAdd = isAdmin && section.editor !== "none";
  return (
    <SectionShell
      section={section}
      count={loading && items.length === 0 ? null : items.length}
      action={
        canAdd ? (
          <button type="button" className="btn btn-sm" onClick={onAdd}>
            {section.addLabel}
          </button>
        ) : null
      }
    >
      {error ? <div className="notice error">{error}</div> : null}
      {items.length === 0 ? (
        loading ? null : <p className="resource-empty">{emptyLine(section, isAdmin)}</p>
      ) : (
        <div className="panel-card">
          <table className="data-table resource-table">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Status</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {items.map((r) => {
                const summary = resourceSummary(section.key, r);
                const pending = section.key === "mcp" ? mcpPendingCount(r) : 0;
                return (
                  <tr key={r.id}>
                    <th scope="row">
                      <span className="resource-name">
                        {section.key === "mcp" ? (
                          <Link href={`/settings/resources/mcp/${r.id}`}>{r.name}</Link>
                        ) : (
                          r.name
                        )}
                        {pending > 0 ? <span className="tag tag-attention">{pending} to review</span> : null}
                      </span>
                      {summary ? (
                        <span className="resource-summary" title={summary}>
                          {summary}
                        </span>
                      ) : null}
                    </th>
                    <td>{statusLabel(r.status)}</td>
                    <td className="row-actions">
                      {section.key === "mcp" ? (
                        <Link href={`/settings/resources/mcp/${r.id}`} className="btn btn-sm" aria-label={`Review ${r.name} tools`}>
                          Tools
                        </Link>
                      ) : null}
                      {isAdmin && section.editor !== "none" ? (
                        <button type="button" className="btn btn-sm" onClick={() => onEdit(r)}>
                          Edit
                        </button>
                      ) : null}
                      {isAdmin && section.key !== "mcp" ? (
                        <DeleteResourceButton path={`/registry/${section.key}/${r.id}`} name={r.name} onDeleted={onDeleted} />
                      ) : null}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </SectionShell>
  );
}

function EditorModal({ editing, onClose, onSaved }: { readonly editing: NonNullable<Editing>; readonly onClose: () => void; readonly onSaved: () => void }) {
  const { section, resource } = editing;
  switch (section.editor) {
    case "rest":
      return <RestResourceModal resource={resource} onClose={onClose} onSaved={onSaved} />;
    case "git":
      return <GitResourceModal resource={resource} onClose={onClose} onSaved={onSaved} />;
    case "ssh":
      return <SshResourceModal resource={resource} onClose={onClose} onSaved={onSaved} />;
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

  // One list per registry type; built-in tool configs are admin-only (the
  // empty path makes useApi a no-op for other roles).
  const lists = {
    tools: useApi<RegistryResource[]>("/registry/tools", 60000),
    apis: useApi<RegistryResource[]>("/registry/apis", 60000),
    mcp: useApi<RegistryResource[]>("/registry/mcp", 60000),
    git: useApi<RegistryResource[]>("/registry/git", 60000),
    ssh: useApi<RegistryResource[]>("/registry/ssh", 60000),
    "knowledge-bases": useApi<RegistryResource[]>("/registry/knowledge-bases", 60000),
    skills: useApi<RegistryResource[]>("/registry/skills", 60000),
    "project-workspaces": useApi<RegistryResource[]>("/registry/project-workspaces", 60000),
  } as const;
  const builtins = useApi<BuiltinToolsList>(isAdmin ? "/admin/tools" : "", 0);

  const toolItems = useMemo(
    () => mergeToolItems(builtinToolItems(toolsFromList(builtins.data)), (lists.tools.data ?? []).map(registryToolItem)),
    [builtins.data, lists.tools.data],
  );

  function listFor(key: string) {
    return lists[key as keyof typeof lists];
  }

  function countFor(section: ResourceSection): number | null {
    if (section.key === "tools") {
      const loading = lists.tools.loading || (isAdmin && builtins.loading);
      return loading && toolItems.length === 0 ? null : toolItems.length;
    }
    const l = listFor(section.key);
    return l.loading && !l.data ? null : (l.data ?? []).length;
  }

  return (
    <AuthGate>
      <AppShell>
        <h1 className="page-title">Resources</h1>
        <p className="page-subtitle">Everything agents can be granted access to.</p>
        {!isAdmin ? (
          <div className="notice" style={{ marginBottom: "var(--space-4)" }}>
            You are signed in as <strong>{user?.role ?? "user"}</strong>. Registering or changing resources requires the{" "}
            <strong>platform_admin</strong> role.
          </div>
        ) : null}
        <div className="settings-layout resources-layout">
          <nav className="settings-nav" aria-label="Resource types">
            {RESOURCE_SECTIONS.map((s) => {
              const n = countFor(s);
              return (
                <a key={s.id} href={`#${s.id}`}>
                  <span>{s.label}</span>
                  <span className="nav-count">{n === null ? "…" : n}</span>
                </a>
              );
            })}
          </nav>
          <div className="settings-body">
            {RESOURCE_SECTIONS.map((s) => {
              if (s.key === "tools") {
                return (
                  <ToolsSection
                    key={s.id}
                    section={s}
                    items={toolItems}
                    loading={lists.tools.loading || (isAdmin && builtins.loading)}
                    error={lists.tools.error || (isAdmin ? builtins.error : "")}
                    isAdmin={isAdmin}
                    onAdd={() => setEditing({ section: s, resource: null })}
                  />
                );
              }
              const l = listFor(s.key);
              return (
                <RegistrySection
                  key={s.id}
                  section={s}
                  items={l.data ?? []}
                  loading={l.loading}
                  error={l.error}
                  isAdmin={isAdmin}
                  onAdd={() => setEditing({ section: s, resource: null })}
                  onEdit={(r) => setEditing({ section: s, resource: r })}
                  onDeleted={() => l.refresh()}
                />
              );
            })}
          </div>
        </div>
        {editing ? (
          <EditorModal
            editing={editing}
            onClose={() => setEditing(null)}
            onSaved={() => {
              listFor(editing.section.key).refresh();
              setEditing(null);
            }}
          />
        ) : null}
      </AppShell>
    </AuthGate>
  );
}
