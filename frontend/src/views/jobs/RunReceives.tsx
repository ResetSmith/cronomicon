import { useEffect, useState, type ReactNode } from "react";
import { fetchCapabilities } from "../../api/client";
import { PERMISSIONS } from "../../api/permissions";
import { c } from "../../theme";
import { Input, type EnvKV, SubLabel } from "../../components/ui";
import { ReferencePreflightPanel, type RunReferencePreflight } from "../../components/ReferenceBindings";
import type { components } from "../../api/schema";
import { KindTag, RemoveBtn, cell, dot, refKindTag, rowStyle } from "../../components/receivesParts";

// The Run dialog's "What the script receives" (2.7.0): everything this run hands
// the script, as ONE list with one Add control, as the composer's part of the
// same name is (ScriptReceives.tsx). The section held three areas before: the
// inputs to answer, a nested "Add an override" editor, and a references panel
// with its own add form.
//
// A view over the dialog's state, not new state: the answers (the inputs
// panel, passed in as it was), the values for this run (envRows), the
// references added for this run (addedRefs, through the preflight panel's
// halves), and the job's fixed values (jobEnv, read-only). What a run sends is
// held to what it was by Jobs.RunDialog.Payload.test.tsx.
//
// The answers panel is not flattened into rows: it pages a long list, has
// "outstanding only", and carries the state the Run button reads. It is the
// first block of the list, as it was.

type ReferenceBinding = components["schemas"]["ReferenceBinding"];
type AddKind = "value" | "secret" | "var" | "key";

const NEEDS_MANAGE = `needs the ${PERMISSIONS.manageEnvVars.label} permission`;


export function RunReceives({
  inputs,
  inputNames,
  preflight,
  scope,
  addedRefs,
  onAddRef,
  onRemoveRef,
  runType,
  jobEnv,
  scheduleSetsValues = false,
  envRows,
  onEnvRows,
}: {
  /** The inputs panel to answer, or null when the job declares none. */
  inputs: ReactNode;
  /** The names of the declared inputs, for "outranks the answer" on a value for this run. */
  inputNames: string[];
  preflight: RunReferencePreflight;
  scope: string;
  addedRefs: ReferenceBinding[];
  onAddRef: (b: ReferenceBinding) => void;
  onRemoveRef: (b: ReferenceBinding) => void;
  runType?: string | null;
  /** The job's fixed values (its env), shown read-only. */
  jobEnv: Record<string, string>;
  /** The job has a schedule that hands its runs values: this run, started by hand, takes none. */
  scheduleSetsValues?: boolean;
  envRows: EnvKV[];
  onEnvRows: (rows: EnvKV[]) => void;
}) {
  const [adding, setAdding] = useState<AddKind | null>(null);
  const [canManage, setCanManage] = useState(false);
  useEffect(() => {
    fetchCapabilities().then((caps) => setCanManage(!!caps.manageEnvVars));
  }, []);

  const runValueNames = envRows.map((r) => r.key.trim()).filter(Boolean);
  const fixed = Object.entries(jobEnv);
  const hasRefs = preflight.refs.length > 0;
  const nothing = !preflight.unread && !inputs && !hasRefs && fixed.length === 0 && envRows.length === 0;
  const patch = (i: number, p: Partial<EnvKV>) => onEnvRows(envRows.map((r, j) => (j === i ? { ...r, ...p } : r)));

  const pick = (k: AddKind | "") => {
    if (k === "value") {
      onEnvRows([...envRows, { key: "", value: "" }]);
      setAdding(null);
    } else {
      setAdding(k === "" ? null : k);
    }
  };

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      {preflight.unread && (
        <div role="alert" style={{ fontSize: c.fontSm, color: c.danger, overflowWrap: "anywhere" }}>
          Could not read all this run receives: {preflight.unread}
        </div>
      )}
      {nothing && (
        <div style={{ fontSize: c.fontSm, color: c.textMuted }}>
          Nothing declared: this run receives no stored secrets, variables or key files, no fixed values, and asks for nothing.
        </div>
      )}

      {inputs && (
        <div>
          <SubLabel>Asked at run time</SubLabel>
          {inputs}
        </div>
      )}

      <div role="group" aria-label="What this run receives" style={{ display: "flex", flexDirection: "column", gap: 0 }}>
        {hasRefs && (
          <ReferencePreflightPanel
            part="rows"
            state={preflight}
            scope={scope}
            added={addedRefs}
            onRemove={onRemoveRef}
            runType={runType}
            trailing={(b, added) => (
              <>
                {refKindTag(b.kind)}
                <span style={{ fontSize: c.fontXs, color: added ? c.warning : c.textMuted }}>{added ? "this run only" : "declared"}</span>
              </>
            )}
          />
        )}
        {(fixed.length > 0 || envRows.length > 0) && (
          <ul style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 2 }}>
            {fixed.map(([k, v]) => (
              <li key={`j${k}`} style={{ ...rowStyle(), paddingRight: 0 }}>
                <span aria-hidden style={dot(c.textMuted)} />
                <span style={{ fontFamily: c.mono, color: c.text }}>{k}</span>
                <span aria-hidden style={{ color: c.textMuted }}>=</span>
                <span style={{ fontFamily: c.mono, color: c.textSec, overflowWrap: "anywhere" }}>{v === "" ? <em>empty</em> : v}</span>
                <KindTag title="The job's own value, the same on every run. A value for this run of the same name replaces it.">Fixed value</KindTag>
                <span style={{ fontSize: c.fontXs, color: c.textMuted }}>the job&rsquo;s</span>
                {runValueNames.includes(k) && (
                  <span style={{ fontSize: c.fontXs, color: c.warning }}>replaced for this run by the value below</span>
                )}
              </li>
            ))}
            {envRows.map((row, i) => {
              const key = row.key.trim();
              // A blank row over an input is not sent (Jobs.tsx sentEnvRows):
              // the answer is used, so it outranks nothing.
              const blankOverInput = !!key && inputNames.includes(key) && row.value.trim() === "";
              const outranks = blankOverInput
                ? []
                : [
                    key && inputNames.includes(key) ? "the answer to this input" : "",
                    key && key in jobEnv ? "the job's fixed value" : "",
                  ].filter(Boolean);
              return (
                <li key={`r${i}`} style={rowStyle()}>
                  <span aria-hidden style={dot(c.warning)} />
                  <Input placeholder="KEY" aria-label="Name of a value for this run" value={row.key} onChange={(e) => patch(i, { key: e.target.value })} style={{ ...cell(), flex: "0 1 200px" }} />
                  <span aria-hidden style={{ color: c.textMuted }}>=</span>
                  <Input placeholder="value" aria-label={`Value of ${key || "the value for this run"}`} value={row.value} onChange={(e) => patch(i, { value: e.target.value })} style={{ ...cell(), flex: "1 1 160px" }} />
                  <KindTag title="Typed here, for this run only. Plaintext: visible in the run's log.">Value for this run</KindTag>
                  {outranks.length > 0 && (
                    <span style={{ fontSize: c.fontXs, color: c.warning }}>outranks {outranks.join(" and ")}</span>
                  )}
                  {blankOverInput && (
                    <span style={{ fontSize: c.fontXs, color: c.textMuted }}>left blank: not sent, the answer above is used</span>
                  )}
                  <RemoveBtn label={`Remove the value for this run ${key || "(unnamed)"}`} onClick={() => onEnvRows(envRows.filter((_, j) => j !== i))} />
                </li>
              );
            })}
          </ul>
        )}
        {scheduleSetsValues && (
          <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: 4, maxWidth: "70ch" }}>
            Runs the job&rsquo;s schedules start are also given their schedule&rsquo;s values; this run is not.
          </div>
        )}
      </div>

      {/* One Add, for this run only. The stored kinds need Manage variables & secrets and
          are offered disabled with the reason without it (FX-7). */}
      <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
        <select
          value={adding ?? ""}
          aria-label="Add something for this run"
          onChange={(e) => pick(e.target.value as AddKind | "")}
          style={{ alignSelf: "flex-start", fontSize: c.fontSm, padding: "4px 8px", borderRadius: c.radiusChip, background: c.panel2, color: c.text, border: `1px solid ${c.borderStrong}` }}
        >
          <option value="">+ Add for this run…</option>
          <option value="value">Value for this run</option>
          <option value="secret" disabled={!canManage}>Stored secret{canManage ? "" : ` (${NEEDS_MANAGE})`}</option>
          <option value="var" disabled={!canManage}>Stored variable{canManage ? "" : ` (${NEEDS_MANAGE})`}</option>
          <option value="key" disabled={!canManage}>SSH key file{canManage ? "" : ` (${NEEDS_MANAGE})`}</option>
        </select>
        {(adding === "secret" || adding === "var" || adding === "key") && canManage && (
          <div>
            <div style={{ fontSize: c.fontXs, color: c.textSec, marginBottom: 4, maxWidth: "70ch" }}>
              {adding === "key"
                ? "A stored SSH key, written to a file for this run only. The script reads the file's path from CRONOMICON_KEY_<label>. To use another key to log in, change Log in with key under How it logs in."
                : `A ${adding === "secret" ? "secret" : "variable"} stored under Env Vars, handed to this run only, as ${adding === "secret" ? "CRONOMICON_SECRET_<name>" : "CRONOMICON_VAR_<name>"} or under the name in “inject as” (type it before choosing).`}
            </div>
            <ReferencePreflightPanel key={adding} part="add" kind={adding} state={preflight} scope={scope} added={addedRefs} onAdd={onAddRef} runType={runType} />
          </div>
        )}
      </div>
    </div>
  );
}
