import type { Agent } from "../lib/api";
import { runtimePresence } from "../lib/status";

// S-473: Online / Offline / Not running beside an agent's status chip.
// Renders nothing when the platform does not report the agent's pod, or
// while it is starting (the status chip then reads "Waking up…").
export function RuntimePresence({ agent }: { readonly agent: Pick<Agent, "runtime"> | null | undefined }) {
  const presence = runtimePresence(agent);
  if (!presence) return null;
  return (
    <span className={`presence presence-${presence.key}`} title={presence.title} aria-label={presence.title}>
      {presence.label}
    </span>
  );
}
