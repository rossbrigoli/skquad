// S-416 (UI v3 design): the settings index highlights the section in view.
// A section is in view once its top has scrolled past the offset line
// (just under the sticky top bar); at the very bottom of the page the last
// section wins, since a short last section never reaches the line.

export type SectionTop = { readonly id: string; readonly top: number };

export const SETTINGS_SPY_OFFSET = 140;

export function pickActiveSection(sections: readonly SectionTop[], atBottom: boolean, offset = SETTINGS_SPY_OFFSET): string {
  if (sections.length === 0) return "";
  if (atBottom) return sections[sections.length - 1].id;
  let active = sections[0].id;
  for (const s of sections) {
    if (s.top - offset <= 0) active = s.id;
  }
  return active;
}
