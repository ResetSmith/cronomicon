// 2.5.9 FO-9: the freezes in force for a run, and the override.
//
// The note names every freeze in force. When the reader may walk through them
// all (`overridable`, the server's answer for THIS reader), it offers "Run
// during the freeze…", which asks for the reason (1 to 500 characters) and
// names each freeze before the reason is held for the run. When they may not,
// it says who may and offers nothing (FX-7: a precondition explains); the
// person's Run is refused while the freeze holds.
// The refusal decides at the click: a dialog replaces the list it shows with
// the one a refusal carries, and drops a held reason.
import { useState } from "react";
import { c } from "../../theme";
import { Btn, Modal } from "../../components/ui";
import { freezeWords, whoMayOverride, type FreezeInForceView } from "./freezeWords";
import { byCount } from "../../utils/words";

export const MAX_FREEZE_REASON = 500;

export function FreezeNote({
  freezes,
  offerOverride,
  overrideReason,
  onOverride,
  onDropOverride,
  what = "this run",
  neutral,
}: {
  freezes: FreezeInForceView[];
  /** The reader may start this run through every freeze listed. */
  offerOverride: boolean;
  /** The reason held for the run, or null. */
  overrideReason: string | null;
  onOverride: (reason: string) => void;
  onDropOverride: () => void;
  /** "this run", "this setup run". */
  what?: string;
  /**
   * The list's authority was judged on another scope than the one the run
   * will name (a job with no scope, or another scope picked): the override
   * is offered, and the server judges it at the click.
   */
  neutral?: boolean;
}) {
  const [asking, setAsking] = useState(false);
  const [reason, setReason] = useState("");
  if (freezes.length === 0) return null;
  const trimmed = reason.trim();
  const reasonWhy = trimmed === "" ? "Say why it must start during the freeze" : trimmed.length > MAX_FREEZE_REASON ? `At most ${MAX_FREEZE_REASON} characters` : "";
  const lacking = freezes.filter((f) => !f.overridable);
  return (
    <div
      data-testid="freeze-note"
      role="note"
      style={{
        marginTop: 12,
        padding: "8px 10px",
        borderRadius: c.radiusSurface,
        border: `1px solid ${c.danger}55`,
        background: c.dangerBg,
        color: c.text,
        fontSize: c.fontSm,
        lineHeight: 1.5,
      }}
    >
      <div style={{ fontWeight: 600 }}>
        {byCount(freezes.length, "A freeze is in force", "Freezes are in force")}: {freezes.map((f) => freezeWords(f)).join("; ")}.
      </div>
      {overrideReason !== null ? (
        <div style={{ marginTop: 4 }}>
          {what[0].toUpperCase() + what.slice(1)} will start during the freeze, recorded and announced. Reason:{" "}
          <strong>{overrideReason}</strong>{" "}
          <Btn small onClick={onDropOverride}>
            Don't run during the freeze
          </Btn>
        </div>
      ) : offerOverride ? (
        <div style={{ marginTop: 4, display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <span style={{ color: c.textSec }}>
            {neutral
              ? `${what[0].toUpperCase() + what.slice(1)} is refused while it holds, unless you start it during the freeze (which takes Manage freezes, judged on the scope it runs on).`
              : `${what[0].toUpperCase() + what.slice(1)} is refused while it holds. You hold Manage freezes here: you may start it during the freeze, with a reason.`}
          </span>
          <Btn small danger onClick={() => setAsking(true)}>
            Run during the freeze…
          </Btn>
        </div>
      ) : (
        <div style={{ marginTop: 4, color: c.textSec }}>
          {what[0].toUpperCase() + what.slice(1)} is refused while it holds. Only {whoMayOverride(lacking[0] ?? freezes[0])} may start it
          during the freeze; otherwise it cannot be started until the freeze is lifted.
        </div>
      )}
      {asking && (
        <Modal
          title="Run during the freeze"
          onClose={() => setAsking(false)}
          footer={
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <Btn onClick={() => setAsking(false)}>Cancel</Btn>
              <Btn
                danger
                disabled={!!reasonWhy}
                title={reasonWhy || undefined}
                onClick={() => {
                  onOverride(trimmed);
                  setAsking(false);
                }}
              >
                Run during the freeze
              </Btn>
            </div>
          }
        >
          <div style={{ fontSize: c.fontSm, color: c.text, lineHeight: 1.6 }}>
            <div>
              {what[0].toUpperCase() + what.slice(1)} starts now, through:
              <ul style={{ margin: "6px 0", paddingLeft: 18 }}>
                {freezes.map((f) => (
                  <li key={f.kind + (f.uid ?? f.setAt ?? "")}>{freezeWords(f)}</li>
                ))}
              </ul>
            </div>
            <div style={{ color: c.textSec }}>
              Only this run: nothing else passes the freeze. Your name and the reason are recorded on the run, in the change
              log and in Activity, and the alert &ldquo;A run is started during a freeze&rdquo; is sent to the rules that ask
              for it.
            </div>
            <label style={{ display: "flex", flexDirection: "column", gap: 4, marginTop: 10 }}>
              Why it must start during the freeze
              <textarea
                aria-label="Why it must start during the freeze"
                value={reason}
                onChange={(e) => setReason(e.target.value)}
                maxLength={MAX_FREEZE_REASON}
                rows={3}
                style={{ background: c.bg, color: c.text, border: `1px solid ${c.borderStrong}`, borderRadius: c.radiusChip, padding: 6 }}
              />
            </label>
          </div>
        </Modal>
      )}
    </div>
  );
}
