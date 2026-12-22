// 2.7.2 (F9, UN-Q6) — one way to choose a word by a count. Before, about 205
// hand-written `n === 1 ? "x" : "y"` ternaries and seven local helpers did
// it, and seven places printed "(s)". datetime-vocabulary's sibling,
// words-vocabulary.test.ts, fails on a new ternary of that shape.

/** byCount is `one` when n is exactly 1, else `many` (0 is "many": "0 hosts"). */
export function byCount<T>(n: number | null | undefined, one: T, many: T): T {
  return n === 1 ? one : many;
}

/** plural is the word for n: "host" / "hosts", or the irregular form given. */
export function plural(n: number | null | undefined, one: string, many: string = one + "s"): string {
  return byCount(n, one, many);
}

/** count is n and its word: "1 host", "3 hosts", "0 entries" (with the form given). */
export function count(n: number, one: string, many?: string): string {
  return `${n} ${plural(n, one, many)}`;
}
