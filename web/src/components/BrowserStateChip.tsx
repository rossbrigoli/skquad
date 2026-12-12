import type { AgentBrowser } from "../lib/api";
import { browserChip } from "../lib/browserState";

// S-375: a small chip for an agent's dedicated browser pod. Renders
// nothing when the agent has no browser or the platform does not report
// one. `prefix` labels it where the context does not ("Browser online").
export function BrowserStateChip({
  browser,
  prefix,
}: {
  readonly browser: AgentBrowser | null | undefined;
  readonly prefix?: string;
}) {
  const chip = browserChip(browser);
  if (!chip) return null;
  const text = prefix ? `${prefix} ${chip.label.toLowerCase()}` : chip.label;
  return (
    <span className={`chip ${chip.chipClass}`} title={chip.detail} data-testid="browser-state-chip">
      {text}
    </span>
  );
}
