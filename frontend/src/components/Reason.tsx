// 2.7.2 P12-1, P12-2: why a run is in its state. The server stores a sentence or
// a short code; where it is a code the API sends the words beside it. The words
// are what is shown, the code is the tooltip (UN-Q21): the manuals and the
// guides list the problems by code. No screen turns a code into words itself.
// An old row's sentence that is reworded has no code to show; one that was cut
// short shows the whole of it.
const CODE = /^[a-z0-9_]+(:|$)/;

export function Reason({ stored, text }: { stored?: string | null; text?: string | null }) {
  if (!stored) return null;
  // A run's detail breaks its values anywhere, for its ids: a sentence breaks
  // between words.
  return <span title={text && (CODE.test(stored) || stored.length > text.length) ? stored : undefined} style={{ wordBreak: "normal", overflowWrap: "anywhere" }}>{text || stored}</span>;
}
