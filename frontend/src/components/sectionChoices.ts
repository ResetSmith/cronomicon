import { useSyncExternalStore } from "react";

// ── Collapsible sections (2.6.3) ──────────────────────────────────────────
// Which expanded-panel sections a person folded away, kept in this browser
// as ONE object under `am_sections`: {"jobs.analytics": false, …}. Only a
// choice someone made is stored; a section nobody touched follows its
// default. The choice is per page and section, never per row: fold Analytics
// on one job and every job's panel shows it folded. Ids are stable strings
// given by the caller (`<page>.<section>`), never a title (titles carry
// counts). A browser that refuses storage keeps the choices for this visit.
const SECTIONS_KEY = "am_sections";
let sectionMemory: Record<string, boolean> = {};
let sectionVersion = 0;
const sectionListeners = new Set<() => void>();

function readSectionChoices(): Record<string, boolean> {
  try {
    const raw = localStorage.getItem(SECTIONS_KEY);
    const parsed = raw ? (JSON.parse(raw) as unknown) : {};
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) return { ...(parsed as Record<string, boolean>), ...sectionMemory };
  } catch {
    /* unreadable or refused: what this visit chose */
  }
  return { ...sectionMemory };
}

/** The stored choice for one section: true open, false folded, undefined never chosen. */
export function sectionChoice(id: string): boolean | undefined {
  const v = readSectionChoices()[id];
  return typeof v === "boolean" ? v : undefined;
}

export function setSectionChoice(id: string, open: boolean) {
  const next = { ...readSectionChoices(), [id]: open };
  try {
    localStorage.setItem(SECTIONS_KEY, JSON.stringify(next));
    sectionMemory = {};
  } catch {
    sectionMemory = { ...sectionMemory, [id]: open };
  }
  sectionVersion++;
  sectionListeners.forEach((l) => l());
}

/** For tests: forget this visit's choices (localStorage is the test's to clear). */
export function resetSectionChoicesForTests() {
  sectionMemory = {};
  sectionVersion++;
}

function subscribeSections(l: () => void) {
  sectionListeners.add(l);
  return () => {
    sectionListeners.delete(l);
  };
}

/** Re-render when any section choice changes (for callers that read several by id). */
export function useSectionChoices(): number {
  return useSyncExternalStore(subscribeSections, () => sectionVersion, () => sectionVersion);
}

/** One section's open state: the stored choice, else `defaultOpen`. No id: always open. */
export function useSectionOpen(id: string | undefined, defaultOpen = true): [boolean, (open: boolean) => void] {
  useSectionChoices();
  if (!id) return [true, () => {}];
  const chosen = sectionChoice(id);
  return [chosen ?? defaultOpen, (open: boolean) => setSectionChoice(id, open)];
}
