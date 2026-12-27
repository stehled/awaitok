package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func outputFixture(t *testing.T) *flowFixture {
	x := newFlowFixture(t)
	dir := t.TempDir()
	raw, err := os.ReadFile("../../examples/config/note.create.json")
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(strings.Replace(string(raw), `"title": {`, `"title": {"x-awaitok-bindable":true,`, 1), "{", `{"outputSchema":{"type":"object","properties":{"number":{"type":"string"},"internal":{"type":"string"}},"required":["number"],"additionalProperties":false},`, 1))
	if err = os.WriteFile(filepath.Join(dir, "note.create.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../examples/config/results.json")
	if err != nil {
		t.Fatal(err)
	}
	d := strings.Replace(string(b), "e157be539d8c1abb5c9efbb7445967813a151a705c2d4fd460a37c4d313f2f77", fmt.Sprintf("%x", sha256.Sum256(raw)), 1)
	d = strings.Replace(d, "{", `{"workflow_actions":["note.create"],"workflow_transfers":[{"from":{"action":"note.create","connection":"personal","path":"/number"},"to":{"action":"note.create","connection":"personal","path":"/title"}}],`, 1)
	path := filepath.Join(dir, "results.json")
	if err = os.WriteFile(path, []byte(d), 0600); err != nil {
		t.Fatal(err)
	}
	x.d, err = catalog.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *flowFixture) accepted() webhook.Envelope {
	x.t.Helper()
	ctx := x.t.Context()
	v, n, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
	if err != nil {
		x.t.Fatal(err)
	}
	if err = x.finishAttempt(ctx, v, n, "delivered", 0, 200); err != nil {
		x.t.Fatal(err)
	}
	if x.d.Connections[v.Envelope.ConnectionID].ExecutorAuth.Mode == "bearer" {
		grant := webhook.ResultAccess{Token: newToken("akr_"), Expires: time.Now().Unix() + 3600}
		if _, err = x.db.Exec("INSERT INTO result_grants VALUES(?,?,?)", digest([]byte(grant.Token)), v.Envelope.ExecutionID, grant.Expires); err != nil {
			x.t.Fatal(err)
		}
		v.Envelope.ResultAccess = grant
	}
	return v.Envelope
}
func (x *flowFixture) report(r *http.Request, want int) []byte {
	x.t.Helper()
	w := httptest.NewRecorder()
	x.Results(x.d).ServeHTTP(w, r)
	if w.Code != want {
		x.t.Fatalf("got %d want %d", w.Code, want)
	}
	return w.Body.Bytes()
}

func TestWorkflowOutput(t *testing.T) {
	for _, mode := range []string{"signature", "bearer"} {
		t.Run(mode, func(t *testing.T) {
			x := outputFixture(t)
			c := x.d.Connections["personal"]
			pub, key, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: "demo", Ed25519Key: key}
			if mode == "signature" {
				c.ExecutorAuth = catalog.ExecutorAuth{Mode: mode, Fingerprint: "trusted", Verifier: webhook.Verifier{Profile: webhook.Ed25519, Ed25519Keys: map[string]ed25519.PublicKey{"demo": pub}}}
				x.d.Connections["personal"] = c
			}
			id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
			x.decide(id, "approve")
			e := x.accepted()
			send := func(output any, want int) {
				t.Helper()
				var r *http.Request
				if mode == "signature" {
					r, err = signer.NewOutputRequest(t.Context(), c.ResultURL, e, output, time.Now())
				} else {
					r, err = e.NewBearerOutputRequest(t.Context(), c.ResultURL, output, time.Now())
				}
				if err != nil {
					t.Fatal(err)
				}
				x.report(r, want)
			}
			send(map[string]int{"number": 42}, 400)
			send(map[string]string{"number": strings.Repeat("x", 17000)}, map[bool]int{true: 401, false: 400}[mode == "signature"])
			x.count("execution_outputs", 0)
			output := map[string]string{"number": "FV42", "internal": "private"}
			send(output, 201)
			send(output, 200)
			send(map[string]string{"number": "other"}, 409)
			view := func(tool, key, id string, visible bool) {
				b, _ := json.Marshal(x.call(tool, schemaMap{key: id}, false))
				if strings.Contains(string(b), "private") || strings.Contains(string(b), "FV42") != visible {
					t.Fatal(string(b))
				}
			}
			history := func(visible bool) {
				body := x.review("/history/"+e.ActionID, nil, 200)
				if strings.Contains(body, "private") || strings.Contains(body, "FV42") != visible {
					t.Fatal("unexpected output visibility")
				}
			}
			history(false)
			view("get_action", "action_id", e.ActionID, false)
			view("get_workflow", "workflow_id", id, false)
			x.d.PublishedOutputs = []catalog.Endpoint{{Action: "note.create", Connection: "personal", Path: "/number"}}
			history(true)
			view("get_action", "action_id", e.ActionID, true)
			view("get_workflow", "workflow_id", id, true)
			if _, err = x.db.Exec("UPDATE actions SET completed_at=0 WHERE id=?", e.ActionID); err != nil {
				t.Fatal(err)
			}
			if err = x.cleanup(t.Context()); err != nil {
				t.Fatal(err)
			}
			x.count("execution_outputs", 0)
		})
	}
}

func TestWorkflowBindings(t *testing.T) {
	for _, mode := range []string{"concat", "edited", "invalid", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			x := outputFixture(t)
			plan := diamond()
			plan.Steps = plan.Steps[1:]
			plan.Steps = append(plan.Steps[:1], plan.Steps[2])
			dest := &plan.Steps[0]
			ref := schemaMap{"step": "root", "path": "/number"}
			dest.Bindings = schemaMap{"/title": ref}
			x.call("validate_workflow", plan, true)
			delete(dest.Payload, "title")
			for _, bad := range []any{schemaMap{"step": "left", "path": "/number"}, schemaMap{"step": "root", "path": "/internal"}, schemaMap{"concat": []any{"only text"}}, []any{ref}} {
				dest.Bindings["/title"] = bad
				x.call("validate_workflow", plan, true)
			}
			dest.Bindings["/title"] = ref
			if mode == "concat" || mode == "edited" {
				dest.Bindings["/title"] = schemaMap{"concat": []any{"Invoice ", ref}}
			}
			id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
			if body := x.review("/workflows/"+id, nil, 200); !strings.Contains(body, "/number") {
				t.Fatal(body)
			}
			want := "Invoice {{root.internal}}"
			if mode == "edited" {
				h, err := Review(x.d, x.Store, x.verify)
				if err != nil {
					t.Fatal(err)
				}
				path := "/workflows/" + id
				editor := x.request(h, path+"?edit=left", nil, 200)
				if !strings.Contains(editor, `name="text:0:/title"`) || !strings.Contains(editor, `name="text:2:/title"`) || strings.Contains(editor, `name="edit:/title"`) {
					t.Fatal("missing protected text editor")
				}
				form := formFor(editor, "edit:left")
				form.Set("text:0:/title", "Receipt ")
				form.Set("text:2:/title", " ready")
				form.Set("text:1:/title", "forged")
				x.request(h, path, form, 422)
				form.Del("text:1:/title")
				form.Set("edit:/title", "forged")
				x.request(h, path, form, 422)
				form.Del("edit:/title")
				x.request(h, path, form, 303)
				x.request(h, path, form, 409)
				x.restart()
				if body := x.review(path, nil, 200); !strings.Contains(body, "Receipt ") || !strings.Contains(body, "/number") || !strings.Contains(body, "Revision 2") {
					t.Fatal("edit missing after restart")
				}
				want = "Receipt {{root.internal}} ready"
			}
			x.decide(id, "approve")
			e := x.accepted()
			if mode == "revoked" {
				x.d.WorkflowTransfers = nil
			}
			number := "{{root.internal}}"
			if mode == "invalid" {
				number = ""
			}
			r, err := e.NewBearerOutputRequest(t.Context(), x.d.Connections["personal"].ResultURL, map[string]string{"number": number}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			x.report(r, 201)
			x.restart()
			if mode != "concat" && mode != "edited" {
				x.count("outbox", 1)
				if got := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; got != "paused" {
					t.Fatal(got)
				}
				return
			}
			next := x.accepted()
			if !strings.Contains(string(next.Payload), want) || next.Revision != 2 {
				t.Fatal(string(next.Payload), next.Revision)
			}
			if body := x.review("/workflows/"+id, nil, 200); !strings.Contains(body, want) {
				t.Fatal(body)
			}
		})
	}
}

func TestWorkflowVariableEdits(t *testing.T) {
	x := outputFixture(t)
	plan := diamond()
	plan.Steps = plan.Steps[1:]
	path := "/workflows/" + x.call("propose_workflow", plan, false)["workflow_id"].(string)
	edit := func(parts string, code int) {
		t.Helper()
		h, err := Review(x.d, x.Store, x.verify)
		if err != nil {
			t.Fatal(err)
		}
		editor := x.request(h, path+"?edit=left", nil, 200)
		if !strings.Contains(editor, `data-variable-editor="/title"`) || strings.Contains(editor, `data-variable-editor="/content"`) {
			t.Fatal("incorrect variable scope")
		}
		form := formFor(editor, "edit:left")
		form.Set("parts:/title", parts)
		x.request(h, path, form, code)
	}
	for _, bad := range []string{`[{"step":"root","path":"/internal"}]`, `[{"step":"right","path":"/number"}]`, `[{"step":"root","path":"/number","extra":true}]`, `[]`, `["left"]`, `[null]`} {
		edit(bad, 422)
	}
	edit(`[{"step":"root","path":"/number"}," suffix"]`, 303)
	x.count("workflow_bindings", 1)
	edit(`["prefix ",{"step":"root","path":"/number"}]`, 303)
	edit(`[""]`, 422)
	edit(`["{{root.number}}"]`, 303)
	x.count("workflow_bindings", 0)
	x.restart()
	if body := x.review(path, nil, 200); !strings.Contains(body, "{{root.number}}") || !strings.Contains(body, "Revision 4") {
		t.Fatal("literal or revision lost")
	}
}

func TestOptionalOutputEdits(t *testing.T) {
	x := outputFixture(t)
	transfer := x.d.WorkflowTransfers[0]
	transfer.From.Path = "/internal"
	x.d.WorkflowTransfers = append(x.d.WorkflowTransfers, transfer)
	plan := diamond()
	plan.Steps = plan.Steps[1:]
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	path := "/workflows/" + id
	for i, text := range []string{`[{"step":"root","path":"/internal"}]`, `["fixed"]`, `[{"step":"root","path":"/internal"}]`} {
		h, err := Review(x.d, x.Store, x.verify)
		if err != nil {
			t.Fatal(err)
		}
		f := formFor(x.request(h, path+"?edit=left", nil, 200), "edit:left")
		f.Set("parts:/title", text)
		x.request(h, path, f, 303)
		if strings.Contains(x.review(path, nil, 200), "Requested outputs") != (i != 1) {
			t.Fatal("stale request", i)
		}
	}
	x.restart()
	x.decide(id, "approve")
	ctx := t.Context()
	first, n, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if err = x.finishAttempt(ctx, first, n, "retrying", 0, 503); err != nil {
		t.Fatal(err)
	}
	retry := x.accepted()
	if !first.Envelope.OutputRequested("/internal") || !retry.OutputRequested("/internal") || first.Envelope.ExecutionID != retry.ExecutionID {
		t.Fatal("transport retry changed request")
	}
	fail, err := retry.NewBearerResultRequest(ctx, x.d.Connections["personal"].ResultURL, "soft_fail", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	x.report(fail, 201)
	if _, err = x.db.Exec("UPDATE outbox SET next_attempt_at=0"); err != nil {
		t.Fatal(err)
	}
	e := x.accepted()
	if retry.ExecutionID == e.ExecutionID {
		t.Fatal("execution retry reused ID")
	}
	if e.Revision != 4 || !e.OutputRequested("/internal") || e.OutputRequested("/number") {
		t.Fatal(e.Revision, e.RequestedOutputs)
	}
	output := map[string]string{"number": "FV42"}
	for _, code := range []int{400, 201} {
		r, err := e.NewBearerOutputRequest(t.Context(), x.d.Connections["personal"].ResultURL, output, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		x.report(r, code)
		output["internal"] = "requested"
	}
}
