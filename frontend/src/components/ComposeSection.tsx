import { useEffect, useId, useState, type ReactNode } from "react";
import { c } from "../theme";
import { ExpandChevron, InfoBody, InfoToggle } from "./ui";
import { useSectionOpen } from "./sectionChoices";

// Moved out of JobComposer.tsx (2.7.0 deferred item 7) so the Workflow Editor
// can use the same parts; behaviour unchanged.
//
// ComposeSection (2.7.0) — one of the form's six parts: a heading a step above
// the field labels, one line saying what the part is for, a rule above it. The
// form was a single column of about twenty fields under identical small
// labels, with nothing to show where "where it runs" ended and "what the
// script is handed" began. Longer explanation goes behind the ⓘ, as on a field.
//
// 2.7.0 — a part folds from its heading (`collapseId`). Folded, it shows
// `summary`, one line of what it holds, and its fields stay mounted in a
// display:none wrapper, so nothing typed is lost and a save sends it. Three
// guards: a NEW job opens every part and never reads or writes the stored
// choices (folding one is for this visit); an edit uses the choices kept in
// this browser; a failed save (`openAll` moves) opens every part for the rest
// of the visit without rewriting a stored choice.
export function ComposeSection({
  title,
  purpose,
  info,
  children,
  collapseId,
  summary,
  remembered,
  openAll,
  mark,
  defaultOpen = true,
}: {
  title: string;
  purpose: string;
  info?: ReactNode;
  /** A function is called with the part's state: for content that must not
   * be drawn while hidden (a graph that measures itself). It holds no state. */
  children: ReactNode | ((open: boolean) => ReactNode);
  collapseId?: string;
  summary?: ReactNode;
  /** Use the choices kept in this browser (an edit), else fold for this visit only (a new job). */
  remembered?: boolean;
  /** Moves on a failed save: every part opens. */
  openAll?: number;
  /** What a folded part still says: the warnings it holds (2.7.0). */
  mark?: string[];
  /** Open until a choice is made (default true). The graph editor's parts start folded on an edit. */
  defaultOpen?: boolean;
}) {
  const [showInfo, setShowInfo] = useState(false);
  const [stored, setStored] = useSectionOpen(collapseId && remembered ? collapseId : undefined, defaultOpen);
  const [visit, setVisit] = useState<boolean | null>(null);
  useEffect(() => {
    if (openAll) setVisit(true);
  }, [openAll]);
  const open = !collapseId ? true : (visit ?? (remembered ? stored : true));
  const toggle = () => {
    if (remembered && visit === null) setStored(!open);
    else setVisit(!open);
  };
  const bodyId = useId();
  return (
    <section aria-label={title} style={{ display: "flex", flexDirection: "column", gap: 16, borderTop: `1px solid ${c.border}`, paddingTop: 18 }}>
      <div>
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          {collapseId ? (
            <>
              <span onClick={toggle} style={{ cursor: "pointer" }}>
                <ExpandChevron open={open} style={{ width: 12, display: "inline-block" }} />
              </span>
              <h2 style={{ margin: 0, fontSize: c.fontHead, fontWeight: 600, color: c.text }}>
                <button
                  type="button"
                  onClick={toggle}
                  aria-expanded={open}
                  aria-controls={bodyId}
                  style={{ padding: 0, border: "none", background: "transparent", font: "inherit", color: "inherit", cursor: "pointer", textAlign: "left" }}
                >
                  {title}
                </button>
              </h2>
            </>
          ) : (
            <h2 style={{ margin: 0, fontSize: c.fontHead, fontWeight: 600, color: c.text }}>{title}</h2>
          )}
          {open && info != null && <InfoToggle open={showInfo} onToggle={() => setShowInfo((v) => !v)} />}
        </div>
        <div style={{ fontSize: c.fontSm, color: c.textSec, marginTop: 2, maxWidth: "70ch" }}>
          {open ? purpose : (summary ?? purpose)}
          {!open && mark && mark.length > 0 && <span style={{ color: c.warning, marginLeft: 8 }}>⚠ {mark.join(" · ")}</span>}
        </div>
        {open && info != null && showInfo && <InfoBody margin="8px 0 0">{info}</InfoBody>}
      </div>
      <div id={bodyId} style={open ? { display: "flex", flexDirection: "column", gap: 16 } : { display: "none" }}>
        {typeof children === "function" ? children(open) : children}
      </div>
    </section>
  );
}
