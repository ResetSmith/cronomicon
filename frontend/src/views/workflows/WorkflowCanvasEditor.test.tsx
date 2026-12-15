// @vitest-environment jsdom
import { describe, it, expect, vi, beforeAll, afterEach } from "vitest";
import { render, screen, cleanup, fireEvent } from "@testing-library/react";
import { WorkflowCanvasEditor, type JobOption } from "./WorkflowCanvasEditor";
import { newJobNode, newBranchNode, appendNode, updateNode, __resetIds } from "./canvasEdit";
import type { CanvasNode } from "./canvasModel";

// React Flow (rendered by the embedded WorkflowCanvas preview) needs a couple of DOM
// APIs jsdom doesn't ship. This is a mount-without-throwing smoke, not a layout test.
beforeAll(() => {
  class RO {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", RO);
  if (!("DOMMatrixReadOnly" in globalThis)) {
    class DOMMatrixReadOnly {
      m22 = 1;
    }
    vi.stubGlobal("DOMMatrixReadOnly", DOMMatrixReadOnly);
  }
});
afterEach(cleanup);

const JOBS: JobOption[] = [{ name: "build" }, { name: "deploy" }, { name: "notify" }, { name: "cleanup" }];

// build → branch(build){ pass: deploy | fail: notify } — a valid nested graph.
function sampleTree(): CanvasNode[] {
  __resetIds(0);
  let tree: CanvasNode[] = [newJobNode("build")];
  const br = newBranchNode();
  tree = [...tree, br];
  tree = appendNode(tree, { containerId: br.id, which: "pass" }, newJobNode("deploy"));
  tree = appendNode(tree, { containerId: br.id, which: "fail" }, newJobNode("notify"));
  return updateNode(tree, br.id, { condition: { type: "job_status", jobRef: "build", field: "", operator: "==", value: "" } });
}

describe("WorkflowCanvasEditor (jsdom smoke)", () => {
  it("mounts a nested tree without throwing and renders the canvas + lane controls", () => {
    render(<WorkflowCanvasEditor value={sampleTree()} onChange={() => {}} jobs={JOBS} />);
    // The embedded React Flow canvas mounted (WorkflowCanvas's role="img" container).
    expect(screen.getByRole("img", { name: /workflow graph/i })).toBeTruthy();
    // Validation summary + per-lane toolbars are present.
    expect(screen.getByText("✓ Valid graph")).toBeTruthy();
    expect(screen.getAllByText("+ Job").length).toBeGreaterThan(0);
    expect(screen.getAllByText("+ Branch").length).toBeGreaterThan(0);
  });

  it("emits a longer tree when a lane's '+ Job' is clicked (controlled edit)", () => {
    const onChange = vi.fn();
    render(<WorkflowCanvasEditor value={sampleTree()} onChange={onChange} jobs={JOBS} />);
    const addJob = screen.getAllByText("+ Job");
    fireEvent.click(addJob[addJob.length - 1]); // the root lane's toolbar renders last
    expect(onChange).toHaveBeenCalledTimes(1);
    const next = onChange.mock.calls[0][0] as CanvasNode[];
    expect(next.length).toBe(3); // build, branch, + the new job
    expect(next[2].kind).toBe("job");
  });

  it("surfaces validation issues on an invalid tree", () => {
    __resetIds(100);
    render(<WorkflowCanvasEditor value={[newJobNode("")]} onChange={() => {}} jobs={JOBS} />);
    expect(screen.getByText(/issue/i)).toBeTruthy(); // "1 issue — see the highlighted steps above"
  });

  it("shows an empty-state hint when there are no steps (WC-P5)", () => {
    render(<WorkflowCanvasEditor value={[]} onChange={() => {}} jobs={JOBS} />);
    expect(screen.getByText(/No steps yet/i)).toBeTruthy();
  });

  it("labels node action buttons for keyboard / assistive tech (WC-P5)", () => {
    render(<WorkflowCanvasEditor value={sampleTree()} onChange={() => {}} jobs={JOBS} />);
    expect(screen.getAllByLabelText(/Delete .* step/i).length).toBeGreaterThan(0);
    expect(screen.getAllByLabelText(/Move .* (up|down)/i).length).toBeGreaterThan(0);
  });
});

// 2.6.0 DS5 (question 276): the step's source is a statement the job must
// meet, never a precedence. The select's words say so ("Job must be"; no
// "auto", no "A11"), and a visible line says what the engine does with it: a
// step by name is answered only by a job of that kind, a pinned step runs its
// job whatever the select says (workflow.resolveJobDefOn reads the uid alone).
describe("WorkflowCanvasEditor — the job's kind (DS5)", () => {
  const one = (patch: Partial<CanvasNode>): CanvasNode[] => {
    __resetIds(0);
    const n = newJobNode("deploy");
    return updateNode([n], n.id, patch);
  };
  const openAdvanced = () => fireEvent.click(screen.getByRole("button", { name: /Show advanced fields for deploy/ }));

  it("labels the select by what it states, with the wire values kept", () => {
    render(<WorkflowCanvasEditor value={one({})} onChange={() => {}} jobs={JOBS} />);
    openAdvanced();
    const sel = screen.getByLabelText("Job must be") as HTMLSelectElement;
    expect([...sel.options].map((o) => [o.value, o.textContent])).toEqual([
      ["", "either kind"],
      ["git", "managed in Git"],
      ["cronomicon", "built in the app"],
    ]);
    expect(screen.queryByText(/A11/)).toBeNull();
    expect(screen.queryByText(/only a job .* answers this step/i)).toBeNull();
  });

  it("says a step by name is answered only by a job of that kind", () => {
    render(<WorkflowCanvasEditor value={one({ jobSource: "git" })} onChange={() => {}} jobs={JOBS} />);
    openAdvanced();
    expect(screen.getByText("Only a job managed in Git of this name answers this step; otherwise it fails.")).toBeTruthy();
  });

  it("says a pinned step runs its job whatever the select says", () => {
    render(<WorkflowCanvasEditor value={one({ jobSource: "cronomicon", jobUid: "u-1" })} onChange={() => {}} jobs={JOBS} />);
    openAdvanced();
    expect(screen.getByText("This step names its job by identity: it runs that job whatever this says.")).toBeTruthy();
  });
});
