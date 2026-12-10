package runref

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestASecretIsStoredAndReadForFileDelivery: 2.5.7 RK-12. A binding's delivery
// is stored and read back; only a secret may be delivered as a file; a run's
// own reference carries it in its envelope; the API's JSON spells it
// "delivery": "file".
func TestASecretIsStoredAndReadForFileDelivery(t *testing.T) {
	f := newOwnerFixture(t)
	ctx := context.Background()
	f.exec(`INSERT INTO jobs (name, source, run_type, scope, synced_at, uid) VALUES ('play', 'git', 'ansible', 's', 't', 'uid-play')`)
	job := Owner{Kind: "job", Source: "git", Name: "play", UID: "uid-play"}
	in := []Binding{{Kind: KindSecret, Name: "DB_PASS", File: true}, {Kind: KindSecret, Name: "API_TOKEN"}}
	if err := ReplaceBindings(ctx, f.pool, job, in, "t"); err != nil {
		t.Fatal(err)
	}
	got, err := ListBindings(ctx, f.pool, job)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for _, b := range got {
		files[b.Name] = b.File
	}
	if !files["DB_PASS"] || files["API_TOKEN"] {
		t.Errorf("read back: %+v", got)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"name":"DB_PASS","reference":"CRONOMICON_SECRET_DB_PASS","delivery":"file"`) ||
		strings.Count(string(b), `"delivery"`) != 1 {
		t.Errorf("JSON: %s", b)
	}
	for _, k := range []Kind{KindVar, KindKey} {
		if err := ReplaceBindings(ctx, f.pool, job, []Binding{{Kind: k, Name: "X", File: true}}, "t"); err == nil {
			t.Errorf("a %s delivered as a file was stored", k)
		}
	}
	perRun := OverrideBindings(`{"references":[{"kind":"secret","name":"P","delivery":"file"},{"kind":"var","name":"V","delivery":"file"}]}`)
	if len(perRun) != 2 || !perRun[0].File || perRun[1].File {
		t.Errorf("per-run: %+v (a var is never a file)", perRun)
	}
}

// TestAShellRunBoundToASecretFileIsRefusedAtEveryProducer: RK-12 at the seam
// every producer calls. A shell job (its run type changed by a sync after the
// binding was saved, say) or a shell run's own reference asking for a file is
// refused first, with its own reason and code; an Ansible run is not.
func TestAShellRunBoundToASecretFileIsRefusedAtEveryProducer(t *testing.T) {
	f := newOwnerFixture(t)
	ctx := context.Background()
	f.exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, delivery, created_at)
	        VALUES ('job', 'git', 'j', 'uid-j', 'secret', 'DB_PASS', 'file', 't')`)
	owners := []Owner{{Kind: "job", Source: "git", Name: "j", UID: "uid-j"}}
	got, err := KeyBindingsNeedAgent(ctx, f.pool, owners, nil, "bash", "ag-a", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].FileOnShell || KeyBindingReason(got) != ReasonFileDeliveryLocalOnly ||
		KeyBindingCode(got) != CodeFileDeliveryLocalOnly || !strings.Contains(KeyBindingRefusal(got), "DB_PASS") {
		t.Errorf("a shell job's file binding: %+v %q %q", got, KeyBindingReason(got), KeyBindingCode(got))
	}
	if got, _ := KeyBindingsNeedAgent(ctx, f.pool, owners, nil, "ansible", "ag-a", ""); len(got) != 0 {
		t.Errorf("an Ansible run was refused: %+v", got)
	}
	perRun := []Binding{{Kind: KindSecret, Name: "ADHOC", File: true}}
	if got, _ := KeyBindingsNeedAgent(ctx, f.pool, nil, perRun, "python", "ag-a", ""); len(got) != 1 || got[0].Name != "ADHOC" {
		t.Errorf("a shell run's own file reference: %+v", got)
	}
}
