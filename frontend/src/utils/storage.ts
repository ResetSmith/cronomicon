// 2.7.2 (F15, UN-Q9) — the one place a choice is kept in this browser. Eleven
// places read and wrote localStorage each with its own try/catch, and one
// (column widths) used a stored value without checking its shape.
//
// Every key keeps the name it had: renaming one forgets what people chose
// (the fold-id precedent). A new key is `am_<name>`. The person's clock is
// the one choice kept on the server (user_preferences); nothing else moved.
//
// Storage can be missing or refuse (private browsing, a full quota, a
// sandboxed frame): a read then gives the fallback and a write is dropped,
// so the choice lives for this page only.

/** readChoice is the stored text for `key`, or null when none or unreadable. */
export function readChoice(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

/** writeChoice keeps `value` under `key`; a refusal is dropped. */
export function writeChoice(key: string, value: string): void {
  try {
    localStorage.setItem(key, value);
  } catch {
    /* private browsing: in-memory only */
  }
}

/** clearChoice forgets `key`. */
export function clearChoice(key: string): void {
  try {
    localStorage.removeItem(key);
  } catch {
    /* ignore */
  }
}

/**
 * readJSONChoice is the stored JSON for `key`, passed through `check`, which
 * returns the value when it is the shape wanted and undefined when not: a
 * value from an older release, or one edited by hand, gives the fallback.
 */
export function readJSONChoice<T>(key: string, check: (v: unknown) => T | undefined, fallback: T): T {
  const raw = readChoice(key);
  if (raw == null) return fallback;
  try {
    return check(JSON.parse(raw)) ?? fallback;
  } catch {
    return fallback;
  }
}

/** writeJSONChoice keeps `value` as JSON under `key`. */
export function writeJSONChoice(key: string, value: unknown): void {
  writeChoice(key, JSON.stringify(value));
}
