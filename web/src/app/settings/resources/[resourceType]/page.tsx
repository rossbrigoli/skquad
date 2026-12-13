"use client";

// S-401: the per-type registry pages are folded into the one Resources
// page. Old links (/settings/resources/apis, /git, /ssh, /skills,
// /knowledge-bases, /project-workspaces) land on that type's section.
// "tools" and "mcp" are static routes (tool configuration, MCP tool
// approval), so Next.js never renders them here. Unknown types 404.

import { useEffect } from "react";
import { notFound, useParams, useRouter } from "next/navigation";
import { AppShell } from "../../../../components/AppShell";
import { AuthGate } from "../../../../components/AuthGate";
import { findResourceSection, resourceSectionHref } from "../../../../lib/resourceSections";

export default function ResourceCategoryRedirect() {
  const params = useParams<{ resourceType: string }>();
  const raw = Array.isArray(params?.resourceType) ? params.resourceType[0] : params?.resourceType ?? "";
  const router = useRouter();
  const section = findResourceSection(raw);

  useEffect(() => {
    if (section) router.replace(resourceSectionHref(section.key));
  }, [router, section]);

  if (!section) {
    notFound();
  }

  return (
    <AuthGate>
      <AppShell>
        <p className="page-subtitle">Opening {section.label}…</p>
      </AppShell>
    </AuthGate>
  );
}
