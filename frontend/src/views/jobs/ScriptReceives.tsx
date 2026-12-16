import { useState, type CSSProperties, type ReactNode } from "react";
import { api } from "../../api/client";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { Btn, Input, inputStyle, type EnvKV } from "../../components/ui";
import { ComposeKeyPicker, ComposeReferencePicker, ReferenceRow } from "../../components/ReferenceBindings";
import { isRunnerOnly } from "../../runtypes";
import type { components } from "../../api/schema";

// "What the script receives" (2.6.3) — everything a job hands its script, as
// ONE list with one Add control. Before, the composer asked for these in five
// fields a screen apart (SSH keys, Secrets & variables, Environment, Run
// inputs, and Runner environment passthrough under Advanced), each with its
// own add button and its own idea of a row, and nothing said which name the
// script would read each under.
//
// It is a different drawing of the same form, not new state: the five lists
// stay the composer's (refBindings, sshKeys, jobEnvRows, jobPrompts,
// preserved.envPassthrough), are saved as they always were, and this component
// only reads and edits them. JobComposer.Payload.test.tsx holds a save's body
// to what it was.
//
// What is NOT here, on purpose: the key and user a run logs in with, the
// become password and the Ansible Vault password. Cronomicon and Ansible use
// those to reach the host and to open files; the script is never handed them.
// In one list with these, an author would look for the login key in a variable.

type ReferenceBinding = components["schemas"]["ReferenceBinding"];

export interface PromptRow {
  name: string;
  label: string;
  required: boolean;
  default: string;
  options: string;
}

type AddKind = "secret" | "var" | "key" | "fixed" | "prompt" | "passthrough";

const NEEDS_MANAGE = "needs the Manage Env Vars permission";

function KindTag({ children, title }: { children: ReactNode; title?: string }) {
  return (
    <span
      title={title}
      style={{ fontSize: c.fontXs, color: c.textSec, border: `1px solid ${c.border}`, borderRadius: c.radiusChip, padding: "0 6px", whiteSpace: "nowrap", flexShrink: 0 }}
    >
      {children}
    </span>
  );
}

// One row of the list that is not a stored reference (those are ReferenceRow's,
// with their verdicts): the same line, dot and anchored × so the list reads as one.
const rowStyle = (): CSSProperties => ({
  display: "flex",
  alignItems: "center",
  flexWrap: "wrap",
  gap: 8,
  position: "relative",
  paddingRight: 22,
  paddingTop: 3,
  paddingBottom: 3,
  fontSize: c.fontSm,
  lineHeight: 1.4,
});
const dot = (color: string): CSSProperties => ({ width: 7, height: 7, borderRadius: "50%", background: color, flexShrink: 0 });
const cell = (): CSSProperties => ({ ...inputStyle(), padding: "3px 8px", fontFamily: c.mono, fontSize: c.fontSm, background: c.panel2 });

function RemoveBtn({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      title={label}
      aria-label={label}
      style={{ position: "absolute", top: 2, right: 0, border: "none", background: "transparent", color: c.textMuted, cursor: "pointer", fontSize: c.fontBody, lineHeight: 1, padding: "0 2px" }}
    >
      ×
    </button>
  );
}

export function ScriptReceives({
  refBindings,
  onRefBindings,
  sshKeys,
  onSshKeys,
  envRows,
  onEnvRows,
  prompts,
  onPrompts,
  passthrough,
  onPassthrough,
  scope,
  runType,
  canManageEnv,
  scriptRef,
}: {
  refBindings: ReferenceBinding[];
  onRefBindings: (b: ReferenceBinding[]) => void;
  sshKeys: string[];
  onSshKeys: (k: string[]) => void;
  envRows: EnvKV[];
  onEnvRows: (r: EnvKV[]) => void;
  prompts: PromptRow[];
  onPrompts: (p: PromptRow[]) => void;
  passthrough: string[];
  onPassthrough: (names: string[]) => void;
  scope?: string | null;
  runType?: string | null;
  canManageEnv: boolean;
  /** The chosen script: what IT declares is handed to the run too, and is shown read-only. */
  scriptRef?: string;
}) {
  const [adding, setAdding] = useState<AddKind | null>(null);
  // Which run inputs show their details. A new one opens; a loaded one is a line.
  const [openPrompts, setOpenPrompts] = useState<Set<number>>(new Set());
  const [ptDraft, setPtDraft] = useState("");
  const runnerOnly = isRunnerOnly(runType);
  const script = (scriptRef ?? "").trim();

  // What the script itself declares (Scripts page): added at dispatch to what
  // the job declares, so the list is the whole of what a run is handed.
  const scriptQ = useGet<unknown>(
    () => (script ? api.GET("/script-reference-bindings/{name}", { params: { path: { name: script } } }) : Promise.resolve({ data: undefined })),
    [script],
  );
  const declared = (scriptQ.data as { bindings?: unknown } | undefined)?.bindings;
  const scriptBindings: ReferenceBinding[] = Array.isArray(declared) ? (declared as ReferenceBinding[]) : [];

  const fixedNames = envRows.map((r) => r.key.trim()).filter(Boolean);
  const dupFixed = new Set(fixedNames.filter((n, i) => fixedNames.indexOf(n) !== i));
  const patchEnv = (i: number, p: Partial<EnvKV>) => onEnvRows(envRows.map((r, j) => (j === i ? { ...r, ...p } : r)));
  const patchPrompt = (i: number, p: Partial<PromptRow>) => onPrompts(prompts.map((r, j) => (j === i ? { ...r, ...p } : r)));
  const togglePrompt = (i: number) =>
    setOpenPrompts((cur) => {
      const next = new Set(cur);
      if (next.has(i)) next.delete(i);
      else next.add(i);
      return next;
    });
  const removePrompt = (i: number) => {
    onPrompts(prompts.filter((_, j) => j !== i));
    // The open set is by position: the rows after the removed one move up.
    setOpenPrompts((cur) => new Set([...cur].filter((j) => j !== i).map((j) => (j > i ? j - 1 : j))));
  };

  const pick = (kind: AddKind | "") => {
    if (kind === "fixed") {
      onEnvRows([...envRows, { key: "", value: "" }]);
      setAdding(null);
    } else if (kind === "prompt") {
      onPrompts([...prompts, { name: "", label: "", required: false, default: "", options: "" }]);
      setOpenPrompts((cur) => new Set([...cur, prompts.length]));
      setAdding(null);
    } else {
      setAdding(kind === "" ? null : kind);
    }
  };
  const addPassthrough = () => {
    const names = ptDraft.split(",").map((n) => n.trim()).filter((n) => n && !passthrough.includes(n));
    if (names.length === 0) return;
    onPassthrough([...passthrough, ...names]);
    setPtDraft("");
  };

  const nothing =
    refBindings.length === 0 && sshKeys.length === 0 && envRows.length === 0 && prompts.length === 0 &&
    (!runnerOnly || passthrough.length === 0) && scriptBindings.length === 0;

  const kindOf = (b: ReferenceBinding): ReactNode =>
    b.kind === "secret" ? (
      <KindTag title="A secret stored under Env Vars. Its value is handed to the run and masked in the run's log.">Stored secret</KindTag>
    ) : b.kind === "key" ? (
      <KindTag title="A stored SSH key, written to a file for the run. The name holds the file's path, not the key.">SSH key file</KindTag>
    ) : (
      <KindTag title="A variable stored under Env Vars. Its value is handed to the run and is visible in the run's log.">Stored variable</KindTag>
    );

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      <div role="group" aria-label="What the script receives" style={{ display: "flex", flexDirection: "column", gap: 0 }}>
        {nothing && (
          <div style={{ fontSize: c.fontSm, color: c.textMuted, maxWidth: "70ch" }}>
            Nothing declared: this job&rsquo;s runs receive no stored secrets, variables or key files, no fixed values, and ask for
            nothing.
          </div>
        )}
        {/* Stored secrets and variables, then key files: one binding set, with
            the validator's verdict on each row. */}
        <ComposeReferencePicker part="rows" bindings={refBindings} onChange={onRefBindings} scope={scope} canManage={canManageEnv} runType={runType} trailing={kindOf} />
        <ComposeKeyPicker
          part="rows"
          keys={sshKeys}
          onChange={onSshKeys}
          scope={scope}
          runType={runType}
          canManage={canManageEnv}
          trailing={kindOf({ kind: "key", name: "", reference: "" } as ReferenceBinding)}
        />
        {(envRows.length > 0 || prompts.length > 0 || (runnerOnly && passthrough.length > 0)) && (
          <ul style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 2 }}>
            {envRows.map((row, i) => {
              const key = row.key.trim();
              return (
                <li key={`f${i}`} style={rowStyle()}>
                  <span aria-hidden style={dot(c.textMuted)} />
                  <Input placeholder="KEY" aria-label="Fixed value name" value={row.key} onChange={(e) => patchEnv(i, { key: e.target.value })} style={{ ...cell(), flex: "0 1 220px" }} />
                  <span aria-hidden style={{ color: c.textMuted }}>=</span>
                  <Input placeholder="value" aria-label={`Value of ${key || "the fixed value"}`} value={row.value} onChange={(e) => patchEnv(i, { value: e.target.value })} style={{ ...cell(), flex: "1 1 180px" }} />
                  <KindTag title="Typed here and the same on every run. Plaintext: visible in the job and in run logs.">Fixed value</KindTag>
                  {key && dupFixed.has(key) && (
                    <span style={{ fontSize: c.fontXs, color: c.warning }}>Named twice: the last one is the one kept.</span>
                  )}
                  <RemoveBtn label={`Remove fixed value ${key || "(unnamed)"}`} onClick={() => onEnvRows(envRows.filter((_, j) => j !== i))} />
                </li>
              );
            })}
            {prompts.map((p, i) => {
              const name = p.name.trim();
              const open = openPrompts.has(i);
              const facts = [
                p.required ? "required" : "optional",
                p.default.trim() ? `default ${p.default.trim()}` : "no default",
                p.options.trim() ? `${p.options.split(",").map((o) => o.trim()).filter(Boolean).length} options` : "",
              ].filter(Boolean);
              return (
                <li key={`p${i}`} style={rowStyle()}>
                  <span aria-hidden style={dot(c.accent)} />
                  <Input placeholder="VARIABLE_NAME" aria-label="Run input name" value={p.name} onChange={(e) => patchPrompt(i, { name: e.target.value })} style={{ ...cell(), flex: "0 1 220px" }} />
                  <KindTag title="Asked for in the Run dialog before a run by hand. Plaintext: visible in run logs.">Asked at run time</KindTag>
                  <span style={{ fontSize: c.fontXs, color: c.textSec }}>{facts.join(" · ")}</span>
                  {name && fixedNames.includes(name) && (
                    <span style={{ fontSize: c.fontXs, color: c.textSec }}>The fixed value of this name answers it when nobody does.</span>
                  )}
                  <Btn small onClick={() => togglePrompt(i)} ariaExpanded={open} ariaLabel={`${open ? "Hide" : "Show"} the details of run input ${name || "(unnamed)"}`}>
                    {open ? "Hide details" : "Details"}
                  </Btn>
                  <RemoveBtn label={`Remove run input ${name || "(unnamed)"}`} onClick={() => removePrompt(i)} />
                  {open && (
                    <div style={{ flexBasis: "100%", display: "flex", flexWrap: "wrap", gap: 6, alignItems: "center", paddingLeft: 15 }}>
                      <Input style={{ ...cell(), fontFamily: c.sans, flex: "1 1 180px" }} value={p.label} onChange={(e) => patchPrompt(i, { label: e.target.value })} placeholder="Label (optional)" />
                      <Input style={{ ...cell(), flex: "1 1 160px" }} value={p.default} onChange={(e) => patchPrompt(i, { default: e.target.value })} placeholder="Default (optional)" />
                      <Input style={{ ...cell(), flex: "2 1 220px" }} value={p.options} onChange={(e) => patchPrompt(i, { options: e.target.value })} placeholder="Options: dev, staging, prod (optional)" />
                      <label style={{ display: "flex", alignItems: "center", gap: 4, fontSize: c.fontSm, color: c.textSec, whiteSpace: "nowrap" }}>
                        <input type="checkbox" checked={p.required} onChange={(e) => patchPrompt(i, { required: e.target.checked })} /> required
                      </label>
                    </div>
                  )}
                </li>
              );
            })}
            {runnerOnly &&
              passthrough.map((n) => (
                <li key={`t${n}`} style={rowStyle()}>
                  <span aria-hidden style={dot(c.textSec)} />
                  <span style={{ fontFamily: c.mono, color: c.text }}>{n}</span>
                  <KindTag title="Read by the runner from its own environment and passed to the run. The value never leaves the runner; an unset name fails the run.">
                    From the runner&rsquo;s environment
                  </KindTag>
                  <RemoveBtn label={`Remove ${n} from the runner's environment`} onClick={() => onPassthrough(passthrough.filter((x) => x !== n))} />
                </li>
              ))}
          </ul>
        )}
        {scriptBindings.length > 0 && (
          <ul aria-label={`Declared by the script ${script}`} style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 2 }}>
            {scriptBindings.map((b) => (
              <ReferenceRow
                key={`s:${b.kind}:${b.name}:${b.as ?? ""}`}
                b={b}
                trailing={
                  <>
                    {kindOf(b)}
                    <span style={{ fontSize: c.fontXs, color: c.textMuted }}>from the script: change it on the Scripts page</span>
                  </>
                }
              />
            ))}
          </ul>
        )}
      </div>

      {/* One Add for every kind. A kind this person may not add, or that this
          run type cannot take, is shown disabled with the reason (FX-7). */}
      <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
        <select
          value={adding ?? ""}
          aria-label="Add something the script receives"
          onChange={(e) => pick(e.target.value as AddKind | "")}
          style={{ alignSelf: "flex-start", fontSize: c.fontSm, padding: "4px 8px", borderRadius: c.radiusChip, background: c.panel2, color: c.text, border: `1px solid ${c.borderStrong}` }}
        >
          <option value="">+ Add…</option>
          <option value="secret" disabled={!canManageEnv}>Stored secret{canManageEnv ? "" : ` (${NEEDS_MANAGE})`}</option>
          <option value="var" disabled={!canManageEnv}>Stored variable{canManageEnv ? "" : ` (${NEEDS_MANAGE})`}</option>
          <option value="key" disabled={!canManageEnv}>SSH key file{canManageEnv ? "" : ` (${NEEDS_MANAGE})`}</option>
          <option value="fixed">Fixed value, typed here</option>
          <option value="prompt">Value asked at run time</option>
          <option value="passthrough" disabled={!runnerOnly}>
            From the runner&rsquo;s environment{runnerOnly ? "" : " (Ansible and Terraform jobs only)"}
          </option>
        </select>
        {(adding === "secret" || adding === "var") && (
          <div>
            <div style={{ fontSize: c.fontXs, color: c.textSec, marginBottom: 4, maxWidth: "70ch" }}>
              A {adding === "secret" ? "secret" : "variable"} stored under Env Vars, by name. The script reads it as{" "}
              <code style={{ fontFamily: c.mono }}>{adding === "secret" ? "CRONOMICON_SECRET_<name>" : "CRONOMICON_VAR_<name>"}</code>, or under the
              name you give in &ldquo;inject as&rdquo;.
            </div>
            <ComposeReferencePicker key={adding} part="add" initialKind={adding} bindings={refBindings} onChange={onRefBindings} scope={scope} canManage={canManageEnv} runType={runType} />
          </div>
        )}
        {adding === "key" && (
          <div>
            <div style={{ fontSize: c.fontXs, color: c.textSec, marginBottom: 4, maxWidth: "70ch" }}>
              A stored SSH key, written to a file for the run, for a script that makes its own SSH connections. The script reads the
              file&rsquo;s path from <code style={{ fontFamily: c.mono }}>CRONOMICON_KEY_&lt;label&gt;</code>. This is not the key the run logs
              in with: that is &ldquo;Log in with key&rdquo;, under How it logs in.
            </div>
            <ComposeKeyPicker part="add" keys={sshKeys} onChange={onSshKeys} scope={scope} runType={runType} canManage={canManageEnv} />
          </div>
        )}
        {adding === "passthrough" && runnerOnly && (
          <div>
            <div style={{ fontSize: c.fontXs, color: c.textSec, marginBottom: 4, maxWidth: "70ch" }}>
              Names the runner reads from <strong>its own environment</strong> and passes into this job&rsquo;s {runType} process: for a value
              the agent&rsquo;s host holds and Cronomicon does not. Names only; the value never leaves the runner, and an unset name fails
              the run.
            </div>
            <div style={{ display: "flex", gap: 6, alignItems: "center" }}>
              <Input
                aria-label="Name in the runner's environment"
                placeholder="e.g. SITE_LICENCE_KEY, VAULT_ADDR"
                value={ptDraft}
                onChange={(e) => setPtDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    addPassthrough();
                  }
                }}
                style={{ ...cell(), flex: "0 1 320px" }}
              />
              <Btn small onClick={addPassthrough}>
                Add
              </Btn>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
