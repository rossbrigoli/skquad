// The word shown while an agent works on a reply ("Pondering…"), in the
// chat thread and beside the composer. One is picked at random for each
// turn and kept until that turn's final reply.
export const WORKING_VERBS = [
  "Thinking",
  "Pondering",
  "Contemplating",
  "Mulling",
  "Musing",
  "Reasoning",
  "Considering",
  "Deliberating",
  "Reflecting",
  "Ruminating",
  "Weighing",
  "Puzzling",
  "Figuring",
  "Untangling",
  "Tinkering",
  "Brewing",
  "Percolating",
  "Crafting",
  "Composing",
  "Sifting",
] as const;

export function pickWorkingVerb(random: () => number = Math.random): string {
  const index = Math.floor(random() * WORKING_VERBS.length);
  return WORKING_VERBS[Math.min(Math.max(index, 0), WORKING_VERBS.length - 1)];
}
