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
	"strings"
	"testing"
	"time"
)

// All external destinations are replaced by a disposable local executor.
// Use real signed deliveries and the public result and file handlers.
func TestWorkflowInvoice(t *testing.T) {
	ctx := t.Context()
	x := newFlowFixture(t)
	d, err := catalog.Load("../../examples/workflow/deployment.json")
	if err != nil {
		t.Fatal(err)
	}
	x.d = d
	pub, sk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: "demo", Ed25519Key: sk}
	delivered := make(chan webhook.Envelope, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifier := webhook.Verifier{Profile: webhook.Ed25519, TargetURI: "http://" + r.Host + r.URL.Path, Ed25519Keys: map[string]ed25519.PublicKey{"demo": pub}}
		got, _, err := verifier.Verify(r)
		if err != nil {
			t.Error(err)
			w.WriteHeader(401)
			return
		}
		delivered <- got
		w.WriteHeader(201)
	}))
	defer server.Close()
	for id, c := range d.Connections {
		c.SignatureProfile = webhook.Ed25519
		c.Destination = server.URL + "/" + id
		d.Connections[id] = c
	}
	x.restart()
	raw, err := os.ReadFile("../../examples/workflow/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	var plan catalog.Plan
	if err = json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	propose := func() string {
		t.Helper()
		id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
		if body := x.review("/workflows/"+id, nil, 200); !strings.Contains(body, "/pdf") || !strings.Contains(body, "/number") {
			t.Fatal(body)
		}
		if plan.RequestID == "invoice-demo-1" {
			h, err := Review(d, x.Store, x.verify)
			if err != nil {
				t.Fatal(err)
			}
			path := "/workflows/" + id
			editor := x.request(h, path+"?edit=email", nil, 200)
			if !strings.Contains(editor, `name="text:0:/subject"`) || !strings.Contains(editor, `name="edit:/body"`) {
				t.Fatal("missing email editors")
			}
			form := formFor(editor, "edit:email")
			if !strings.Contains(editor, `data-variable-editor="/body"`) || !strings.Contains(editor, `data-variable-editor="/subject"`) {
				t.Fatal("missing variable picker")
			}
			form.Set("parts:/subject", `["Receipt ",{"step":"invoice","path":"/number"}," ready"]`)
			form.Set("parts:/body", `["New message ",{"step":"invoice","path":"/number"}," / ",{"step":"invoice","path":"/number"}," {{invoice.number}}"]`)
			form.Set("text:0:/files", "forged")
			x.request(h, path, form, 422)
			form.Del("text:0:/files")
			x.request(h, path, form, 303)
		}
		x.decide(id, "approve")
		return id
	}
	deliver := func(account string) webhook.Envelope {
		t.Helper()
		v, n, err := x.claim(ctx, d, actionsByType(d), "[]", "{}")
		if err != nil {
			t.Fatal(err)
		}
		if v.Envelope.ConnectionID != account {
			t.Fatal(v.Envelope.ConnectionID)
		}
		code, _ := x.send(ctx, server.Client(), v, d.Connections[account], signer, 3*time.Second)
		if code != 201 {
			t.Fatal(code)
		}
		if err = x.finishAttempt(ctx, v, n, "delivered", 0, code); err != nil {
			t.Fatal(err)
		}
		return <-delivered
	}
	id := propose()
	invoice := deliver("billing")
	const pdf = "%PDF-1.4\n% Synthetic invoice fixture\n%%EOF\n"
	reserve := func(e webhook.Envelope) (string, string, string) {
		t.Helper()
		u := webhook.OutputUpload{Path: "/pdf", Filename: "invoice.pdf", ContentType: "application/pdf", Size: int64(len(pdf))}
		r, err := e.NewBearerUploadRequest(ctx, d.Connections["billing"].ResultURL, u, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			ID     string `json:"file_id"`
			Upload struct{ URL, Token string }
		}
		if err = json.Unmarshal(x.report(r, 201), &body); err != nil {
			t.Fatal(err)
		}
		return body.ID, body.Upload.URL, body.Upload.Token
	}
	file, url, token := reserve(invoice)
	put := func(url, token string, want int) {
		r := httptest.NewRequest("PUT", url, strings.NewReader(pdf))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/pdf")
		r.Header.Set("If-None-Match", "*")
		w := httptest.NewRecorder()
		x.Files(d).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	report := func(e webhook.Envelope, number, ref string, want int) {
		t.Helper()
		r, err := e.NewBearerOutputRequest(ctx, d.Connections["billing"].ResultURL, map[string]string{"number": number, "pdf": ref}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		x.report(r, want)
	}
	report(invoice, "FV-42", file, 400)
	put(url, token, 201)
	put(url, token, 404)
	if got, _, _ := reserve(invoice); got != file {
		t.Fatal("reservation replay")
	}
	plan.RequestID = "another"
	otherID := propose()
	other := deliver("billing")
	report(other, "FV-43", file, 400)
	otherFile, otherURL, otherToken := reserve(other)
	put(otherURL, otherToken, 201)
	x.decide(otherID, "stop")
	x.restart()
	if got, _, _ := reserve(other); got != otherFile {
		t.Fatal("lost file on stop")
	}
	report(other, "FV-43", otherFile, 201)
	report(other, "FV-43", otherFile, 200)
	if status := x.call("get_workflow", schemaMap{"workflow_id": otherID}, false); status["status"] != "stopped" || status["steps"].([]any)[0].(map[string]any)["status"] != "executed" {
		t.Fatal(status)
	}
	x.count("outbox", 2)
	x.count("uploads", 1)
	x.restart()
	report(invoice, "FV-42", file, 201)
	report(invoice, "FV-42", file, 200)
	x.restart()
	x.count("outbox", 2)
	body := x.review("/workflows/"+id, nil, 200)
	if !strings.Contains(body, "Receipt FV-42 ready") || !strings.Contains(body, file+"?preview=1") || !strings.Contains(body, "checkpoint:email") {
		t.Fatal("missing email checkpoint or PDF preview")
	}
	h, err := Review(d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	path := "/workflows/" + id
	form := formFor(x.request(h, path, nil, 200), "checkpoint:email")
	grants := d.Connections["office"].Grants
	readers := grants["read_files"]
	delete(grants, "read_files")
	x.request(h, path, form, 409)
	x.count("outbox", 2)
	grants["read_files"] = readers
	x.request(h, path, form, 303)
	email := deliver("office")
	if len(email.Files) != 1 || email.Files[0].ID != file || email.Files[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(pdf))) || !strings.Contains(string(email.Payload), "Receipt FV-42 ready") || !strings.Contains(string(email.Payload), "New message FV-42 / FV-42 {{invoice.number}}") {
		t.Fatal(string(email.Payload), email.Files)
	}
	fetch := func(token string, want int) {
		r := httptest.NewRequest("GET", fmt.Sprintf("%s/v1/actions/%s/revisions/%d/files/%s", d.Files.PublicBaseURL, email.ActionID, email.Revision, file), nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		x.Files(d).ServeHTTP(w, r)
		if w.Code != want || want == 200 && w.Body.String() != pdf {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	fetch(invoice.ResultAccess.Token, 404)
	fetch(email.Access.Token, 200)
	if _, err = x.db.Exec("UPDATE result_deadlines SET due=0 WHERE execution_id=?", email.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if err = x.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	done := func(e webhook.Envelope) {
		r, err := e.NewBearerResultRequest(ctx, d.Connections[e.ConnectionID].ResultURL, "succeeded", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		x.report(r, 201)
	}
	done(email)
	x.count("outbox", 3)
	x.decide(id, "resume")
	done(deliver("chat"))
	status := x.call("get_workflow", schemaMap{"workflow_id": id}, false)
	data, _ := json.Marshal(status)
	if status["status"] != "succeeded" || strings.Contains(string(data), file) || !strings.Contains(string(data), "FV-42") {
		t.Fatal(status)
	}
	t.Log(string(data))
	// All selected criteria must hold on one Step of the authorized Workflow.
	link := "/workflows/" + id
	if body := x.review("/history?type=email.send&account=office&execution=executed", nil, 200); !strings.Contains(body, link) || !strings.Contains(body, "3 of 3 executed") {
		t.Fatal("missing matching workflow")
	}
	if body := x.review("/history?type=email.send&account=billing", nil, 200); strings.Contains(body, link) {
		t.Fatal("filters matched different steps")
	}
	delete(d.Connections["office"].Grants, "history")
	if body := x.review("/history", nil, 200); strings.Contains(body, link) || strings.Contains(body, plan.Title) || !strings.Contains(body, "/history/"+invoice.ActionID) {
		t.Fatal("partial access must expose only authorized actions")
	}
}

func TestWorkflowSignedUploadExpiry(t *testing.T) {
	x := newFlowFixture(t)
	d, err := catalog.Load("../../examples/workflow/deployment.json")
	if err != nil {
		t.Fatal(err)
	}
	x.d = d
	pub, sk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: "demo", Ed25519Key: sk}
	c := d.Connections["billing"]
	c.ExecutorAuth = catalog.ExecutorAuth{Mode: "signature", Fingerprint: "trusted", Verifier: webhook.Verifier{Profile: webhook.Ed25519, Ed25519Keys: map[string]ed25519.PublicKey{"demo": pub}}}
	d.Connections["billing"] = c
	x.restart()
	raw, err := os.ReadFile("../../examples/workflow/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	id := x.call("propose_workflow", json.RawMessage(raw), false)["workflow_id"].(string)
	x.decide(id, "approve")
	e := x.accepted()
	u := webhook.OutputUpload{Path: "/number", Filename: "file.pdf", ContentType: "application/pdf", Size: 42}
	reserve := func(code int) {
		r, err := signer.NewUploadRequest(t.Context(), c.ResultURL, e, u, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		x.report(r, code)
	}
	reserve(400)
	u.Path = "/pdf"
	reserve(201)
	u.Size++
	reserve(409)
	x.count("output_files", 1)
	if _, err = x.db.Exec("UPDATE uploads SET expires=0"); err != nil {
		t.Fatal(err)
	}
	if err = x.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.count("uploads", 0)
	x.count("output_files", 0)
}
