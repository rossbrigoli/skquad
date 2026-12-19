"use client";

// T-12: the Squad Context content moved out of its own tab (the former
// /squads/<id>/prompt page) into the Settings tab, where it renders as
// a section. Layer-3 editor for the squad prompt (S-PROMPT WP4).
// S-211 semantics preserved: the mission field sits ABOVE the context
// editor and a single "Save context" action persists both — mission
// keeps its own DB field; the control plane prepends it to the squad
// context at injection time (prompt_handlers.go, S-179 composition).
import { useEffect, useState } from "react";
import { Loading } from "./Loading";
import { EmptyState } from "./EmptyState";
import { Modal } from "./Modal";
import { EffectivePromptPanel } from "./EffectivePromptPanel";
import { PromptRevisionsPanel } from "./PromptRevisionsPanel";
import { PromptTierEditor } from "./PromptTierEditor";
import { buildContextSavePayload } from "../lib/squadStats";
import { useApi } from "../lib/useApi";
import { useAuth } from "../lib/auth";
import { apiPatch, type Agent, type Squad } from "../lib/api";

export function SquadContextSection({
  squad,
  onSaved,
}: {
  readonly squad: Squad;
  // Called after a successful save so the parent can refetch the squad
  // (mirrors the old page's squads.refresh()).
  readonly onSaved?: () => void;
}) {
  const squadId = squad.id;
  const { token } = useAuth();
  const agents = useApi<Agent[]>(`/squads/${squadId}/agents`, 0);

  const [prompt, setPrompt] = useState("");
  const [mission, setMission] = useState("");
  const [loadedOnce, setLoadedOnce] = useState(false);
  const [previewAgent, setPreviewAgent] = useState<Agent | null>(null);

  // Prefill from the server once; don't clobber in-flight edits on refresh.
  useEffect(() => {
    if (!loadedOnce) {
      // eslint-disable-next-line react-hooks/set-state-in-effect -- one-shot prefill from the loaded entity
      setPrompt(squad.prompt ?? "");
      setMission(squad.mission ?? "");
      setLoadedOnce(true);
    }
  }, [squad, loadedOnce]);

  // S-211: one click saves BOTH the mission and the squad context.
  async function save() {
    const payload = buildContextSavePayload(mission, prompt);
    const updated = await apiPatch<Squad | null>(`/squads/${squadId}`, token, payload);
    // S-439: keep what was saved on screen. Re-running the prefill here
    // read the parent's not-yet-refetched squad and put the old text back.
    setMission(updated?.mission ?? payload.mission);
    setPrompt(updated?.prompt ?? payload.prompt);
    onSaved?.();
  }

  const agentItems = agents.data || [];

  return (
    <section style={{ marginTop: "var(--space-5)" }}>
      <div className="section-head">
        <h2>Squad Context</h2>
      </div>
      <p className="field-hint" style={{ marginBottom: "var(--space-4)" }}>
        Layer 3 of the prompt hierarchy: injected into every agent in this squad, below the
        platform and organization blocks. Saving here persists both the squad&rsquo;s{" "}
        <strong>mission</strong> and its context in one action; the mission is injected on top
        of the context at compose time.
      </p>

      {/* S-211: mission lives above the context editor and is saved with it. */}
      <label className="field" style={{ marginBottom: "var(--space-4)" }}>
        <span>Mission</span>
        <textarea
          value={mission}
          placeholder="What is this squad for?"
          onChange={(e) => setMission(e.target.value)}
          disabled={false}
        />
        <small className="field-hint">
          Short purpose statement. Prepended to the squad context in every agent&apos;s system
          prompt on its next wake.
        </small>
      </label>

      <PromptTierEditor
        scope="squad"
        label="Squad context"
        content={prompt}
        onChange={setPrompt}
        onSave={save}
        saveLabel="Save context"
        placeholder="What this squad is working toward, shared conventions, standing constraints…"
        hint="Template variables like {{agent.name}} or {{squad.roster}} are substituted at compose time. Reserved <skquad_…> delimiters are rejected."
      />

      <section style={{ marginTop: "var(--space-5)" }}>
        <div className="section-head">
          <h3>Effective prompt preview</h3>
        </div>
        <p className="field-hint" style={{ marginBottom: "var(--space-3)" }}>
          What an agent actually receives: platform → organization → squad → agent, composed by
          the control plane. Read-only.
        </p>
        {agents.loading && !agentItems.length ? (
          <Loading>Loading agents…</Loading>
        ) : agentItems.length === 0 ? (
          <EmptyState title="No agents in this squad" hint="Add an agent to preview its composed prompt." />
        ) : (
          <div className="entity-list">
            {agentItems.map((agent) => (
              <div key={agent.id} className="entity-row">
                <div className="entity-main">
                  <span className="entity-title">{agent.name}</span>
                  <span className="entity-meta">{agent.role ? agent.role : "no role set"}</span>
                </div>
                <div className="entity-side">
                  <button type="button" className="btn btn-sm" onClick={() => setPreviewAgent(agent)}>
                    Preview effective prompt
                  </button>
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      <section style={{ marginTop: "var(--space-5)" }}>
        <div className="section-head">
          <h3>Revision history</h3>
        </div>
        <PromptRevisionsPanel
          scope="squad"
          scopeId={squadId}
          onRestore={(content) => {
            setPrompt(content);
          }}
        />
      </section>

      {previewAgent ? (
        <Modal title={`Effective prompt — ${previewAgent.name}`} wide onClose={() => setPreviewAgent(null)}>
          <EffectivePromptPanel agentId={previewAgent.id} />
        </Modal>
      ) : null}
    </section>
  );
}
