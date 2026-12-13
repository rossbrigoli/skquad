"use client";

// S-130: About page — banner, licence, and the version of every Skquad
// component. Versions come from GET /api/v1/versions (env-driven, filled
// by the Helm chart from the deployed image tags). Accessible to all
// roles; the shell already requires auth.

import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { AboutBanner } from "../../components/AboutBanner";
import { useApi } from "../../lib/useApi";
import { buildInfo, versionLabel, versionText } from "../../lib/buildInfo";

type Versions = {
  readonly api_server?: string;
  readonly operator?: string;
  readonly agent_runtime?: string;
  readonly llm_gateway?: string;
  readonly web_ui?: string;
};

const VERSION_ROWS: readonly { readonly key: keyof Versions; readonly label: string }[] = [
  { key: "operator", label: "Skquad Kubernetes Operator" },
  { key: "web_ui", label: "Skquad UI" },
  { key: "api_server", label: "Skquad API server" },
  { key: "agent_runtime", label: "Skquad Agent Runtime" },
  { key: "llm_gateway", label: "Skquad LLM Gateway" },
];

export default function AboutPage() {
  const versions = useApi<Versions>("/versions");

  function renderVersions() {
    if (versions.loading) {
      return <p className="about-muted">loading versions…</p>;
    }
    if (versions.error) {
      return <p className="about-muted">versions unavailable: {versions.error}</p>;
    }
    return (
      <table className="about-versions">
        <tbody>
          {VERSION_ROWS.map((row) => (
            <tr key={row.key}>
              <th scope="row">{row.label}</th>
              <td className="about-version-value">{versionText(versions.data?.[row.key])}</td>
            </tr>
          ))}
        </tbody>
      </table>
    );
  }

  return (
    <AuthGate>
      <AppShell>
        <section className="about-page">
          <AboutBanner />

          <h1 className="about-title">About Skquad</h1>

          {/* S-141: release identity of this build — semantic version + commit. */}
          <p className="about-build">
            <span className="about-build-version">{versionLabel}</span>
            <span className="about-build-commit" title={buildInfo.commit}>
              commit {versionText(buildInfo.shortCommit)}
            </span>
          </p>

          <p className="about-license">
            Skquad is open source software licensed under the{" "}
            <a href="https://www.apache.org/licenses/LICENSE-2.0" target="_blank" rel="noopener noreferrer">
              Apache License, Version 2.0
            </a>
            {"."}
          </p>

          <h2 className="about-versions-heading">Component versions</h2>
          {renderVersions()}
        </section>
      </AppShell>
    </AuthGate>
  );
}
