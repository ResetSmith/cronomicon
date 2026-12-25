package api_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// 2.7.3: the spec said that starting a job always answers a Run, and a workflow
// a WorkflowRun. A deferred start answers a PendingRun and one that waits
// behind an active run a QueuedRun: each answer is held to the schema it is
// told by, and both operations name all of theirs.
func TestEveryStartAnswersWhatTheSpecSays(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		Ref string `yaml:"$ref"`
	}
	var spec struct {
		Paths map[string]struct {
			Post struct {
				Responses map[string]struct {
					Content map[string]struct{ Schema ref }
				}
			}
		}
		Components struct {
			Schemas map[string]struct {
				Required   []string
				AnyOf      []ref `yaml:"anyOf"`
				Properties map[string]any
			}
		}
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	const pre = "#/components/schemas/"
	for path, want := range map[string]string{
		"/jobs/{jobId}/run": "JobRunStart", "/trigger/jobs/{name}": "JobRunStart", "/trigger/jobs/by-uid/{uid}": "JobRunStart",
		"/workflows/{workflowId}/trigger": "WorkflowRunStart", "/trigger/workflows/{name}": "WorkflowRunStart", "/trigger/workflows/by-uid/{uid}": "WorkflowRunStart",
	} {
		if got := spec.Paths[path].Post.Responses["202"].Content["application/json"].Schema.Ref; got != pre+want {
			t.Errorf("POST %s answers %q, want %s", path, got, want)
		}
	}

	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (rowid, uid, name, source, run_type, command, scope, concurrency_policy, enabled, synced_at, owner_agency)
	      VALUES (901, 'uid-line', 'in-line', 'cronomicon', 'bash', 'true', 'fin-hosts', 'Queue', 1, 't', 'ag:FIN')`)
	exec(`INSERT INTO workflows (rowid, uid, name, source, steps, synced_at, owner_agency)
	      VALUES (902, 'uid-flow', 'flow', 'cronomicon', '[]', 't', 'ag:FIN')`)
	later := `{"runAt":"` + time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339) + `"}`
	for _, c := range []struct{ what, path, body, union, schema, mark string }{
		{"a job", "/jobs/901/run", `{}`, "JobRunStart", "Run", ""},
		{"a job behind its active run", "/jobs/901/run", `{}`, "JobRunStart", "QueuedRun", "queued"},
		{"a job for later", "/jobs/901/run", later, "JobRunStart", "PendingRun", "pending"},
		{"a workflow", "/workflows/902/trigger", `{}`, "WorkflowRunStart", "WorkflowRun", ""},
		{"a workflow for later", "/workflows/902/trigger", later, "WorkflowRunStart", "PendingRun", "pending"},
	} {
		if !slices.Contains(spec.Components.Schemas[c.union].AnyOf, ref{pre + c.schema}) {
			t.Errorf("%s: %s does not name %s", c.what, c.union, c.schema)
		}
		rec := gateReq(t, h, http.MethodPost, "/api/v1"+c.path, gFinOperator, c.body)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != http.StatusAccepted || err != nil {
			t.Errorf("%s: %d %v: %s", c.what, rec.Code, err, rec.Body)
			continue
		}
		s := spec.Components.Schemas[c.schema]
		for k := range body {
			if s.Properties[k] == nil {
				t.Errorf("%s: %s is not in %s", c.what, k, c.schema)
			}
		}
		for _, k := range s.Required {
			if body[k] == nil {
				t.Errorf("%s: %s is required and not there: %v", c.what, k, body)
			}
		}
		for _, mark := range []string{"pending", "queued"} {
			if got := body[mark] == true; got != (mark == c.mark) {
				t.Errorf("%s: %s = %v", c.what, mark, body[mark])
			}
		}
	}
	// The started workflow's walk writes to the test's folder until it ends.
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		var n int
		if err := pool.QueryRow(`SELECT COUNT(*) FROM workflow_runs WHERE status = 'running'`).Scan(&n); err != nil || n == 0 {
			break
		}
	}
}
