// 2.7.2 P12-1, P12-2: why a run is in its state. The server stores a sentence or
// a short code; where it is a code the API sends the words beside it. The words
// are what is shown, the code is the tooltip (UN-Q21): the manuals and the
// guides list the problems by code. No screen turns a code into words itself.
export function Reason({ stored, text }: { stored?: string | null; text?: string | null }) {
  if (!stored) return null;
  return text ? <span title={stored}>{text}</span> : <>{stored}</>;
}
