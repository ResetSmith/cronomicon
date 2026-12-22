// 2.7.2 (F8, UN-Q7) — the one way each kind of long identifier is shortened
// for a cell. The whole value stays in the title (or on the clipboard).

/**
 * shortId is a run's (or any UUIDv7) id as a compact, DISTINCT token (LB6).
 * A UUIDv7 leads with a 48-bit millisecond timestamp, so two runs of the same
 * minute share their first block: `id.slice(0, 8)`, which three places used,
 * showed only that shared prefix. This drops the high timestamp block and
 * shows the low-timestamp/sequence head and the random tail:
 * `019ec1a6-3c4d-74f7-8bbc-86dfd09d5474` → `3c4d-74f7…d5474`. A non-UUID id
 * gets a plain middle ellipsis.
 */
export function shortId(id?: string | null): string {
  if (!id) return "—";
  const p = id.split("-");
  if (p.length === 5 && p[4].length >= 5) return `${p[1]}-${p[2]}…${p[4].slice(-5)}`;
  return id.length > 14 ? `${id.slice(0, 6)}…${id.slice(-5)}` : id;
}

/**
 * shortFingerprint is an SSH key's `SHA256:…` fingerprint for a LIST cell:
 * the algorithm and its first 16 characters ("SHA256:abcd…"). A screen that
 * shows a fingerprint to be compared (the host-key review, the CA line) shows
 * it whole. Two cells cut it two ways before (the first 30 characters; the
 * last 12 without the algorithm).
 */
export function shortFingerprint(fp?: string | null): string {
  if (!fp) return "—";
  const m = /^([A-Za-z0-9]+):(.*)$/.exec(fp);
  if (!m) return fp.length > 16 ? fp.slice(0, 16) + "…" : fp;
  return m[2].length > 16 ? `${m[1]}:${m[2].slice(0, 16)}…` : fp;
}

/** shortHash is a content hash or a commit's SHA, its `sha256:` prefix dropped, to `len` hex digits. */
export function shortHash(h?: string | null, len = 12): string {
  if (!h) return "—";
  const hex = h.replace(/^sha256:/, "");
  return hex.length > len ? hex.slice(0, len) : hex;
}
