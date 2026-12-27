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
	if len(invoice.RequestedOutputs) != 1 || !invoice.OutputRequested("/pdf") {
		t.Fatal("missing signed request", invoice.RequestedOutputs)
	}
	missing, err := invoice.NewBearerOutputRequest(ctx, d.Connections["billing"].ResultURL, map[string]string{"number": "FV-42"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	x.report(missing, 400)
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
	x.count("uploads", 2) // Late success still belongs to the producing action.
	x.restart()
	report(invoice, "FV-42", file, 201)
	report(invoice, "FV-42", file, 200)
	x.restart()
	x.count("outbox", 2)
	outputURL := fmt.Sprintf("/actions/%s/revisions/%d/files/%s", invoice.ActionID, invoice.Revision, file)
	history := x.review("/history/"+invoice.ActionID, nil, 200)
	if !strings.Contains(history, outputURL+"?preview=1") || !strings.Contains(history, "FV-42") {
		t.Fatal("missing producer output", history)
	}
	if x.review(outputURL+"?preview=1", nil, 200) != pdf {
		t.Fatal("wrong output bytes")
	}
	billing := d.Connections["billing"].Grants
	read := billing["read_files"]
	delete(billing, "read_files")
	x.review(outputURL, nil, 404)
	if strings.Contains(x.review("/history/"+invoice.ActionID, nil, 200), file) {
		t.Fatal("file disclosed without read_files")
	}
	billing["read_files"] = read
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
	// Both recipients use the same stored PDF, each under a different grant.
	plan.RequestID = "parallel"
	plan.Steps[2] = plan.Steps[1]
	plan.Steps[2].ID = "archive"
	d.Actions[1].Workflow.Checkpoint = "none"
	plan.RequestID = "readers"
	draft := "/workflows/" + x.call("propose_workflow", plan, false)["workflow_id"].(string)
	offered := strings.Contains(x.review(draft, nil, 200), "add_checkpoint:email")
	delete(grants, "read_files")
	if !offered || strings.Contains(x.review(draft, nil, 200), "add_checkpoint:email") {
		t.Fatal("a checkpoint with files must be offered only to file readers")
	}
	grants["read_files"] = readers
	plan.RequestID = "parallel"
	propose()
	producer := deliver("billing")
	if len(producer.RequestedOutputs) != 1 || !producer.OutputRequested("/pdf") {
		t.Fatal(producer.RequestedOutputs)
	}
	shared, location, secret := reserve(producer)
	put(location, secret, 201)
	report(producer, "FV-44", shared, 201)
	x.restart()
	a, b := deliver("office"), deliver("office")
	for _, consumer := range []webhook.Envelope{a, b} {
		if len(consumer.Files) != 1 || consumer.Files[0].ID != shared {
			t.Fatal(consumer.Files)
		}
		done(consumer)
	}
	if a.Access.Token == b.Access.Token {
		t.Fatal("shared grants")
	}
	pathFor := func(e webhook.Envelope) string {
		return fmt.Sprintf("/actions/%s/revisions/%d/files/%s", e.ActionID, e.Revision, shared)
	}
	download := func(e webhook.Envelope, token string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", d.Files.PublicBaseURL+"/v1"+pathFor(e), nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		x.Files(d).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal("grant", w.Code, want)
		}
	}
	download(a, b.Access.Token, 404)
	download(b, b.Access.Token, 200)
	download(producer, b.Access.Token, 404)
	expire := func(e webhook.Envelope) {
		t.Helper()
		if _, err := x.db.Exec("UPDATE actions SET completed_at=1 WHERE id=?", e.ActionID); err != nil {
			t.Fatal(err)
		}
		if err := x.cleanup(ctx); err != nil {
			t.Fatal(err)
		}
		x.review(pathFor(e), nil, 404)
	}
	x.count("generated_files WHERE file_id='"+shared+"'", 3)
	if _, err = x.db.Exec("UPDATE actions SET completed_at=? WHERE id=?", reviewNow().UnixMilli()-x.deliveredFileMillis-1000, producer.ActionID); err != nil {
		t.Fatal(err)
	}
	if err = x.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	x.review(pathFor(producer), nil, 200)
	if _, err = x.db.Exec("UPDATE output_manifests SET sealed_at=1 WHERE file_id=?", shared); err != nil {
		t.Fatal(err)
	}
	if err = x.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	x.review(pathFor(producer), nil, 404)
	checkExpired := func() {
		body := x.review("/history/"+producer.ActionID, nil, 200)
		if !strings.Contains(body, "File no longer available") || !strings.Contains(body, digest([]byte(pdf))) || strings.Contains(body, pathFor(producer)) {
			t.Fatal("expired manifest lost or downloadable")
		}
	}
	checkExpired()
	x.restart()
	if x.review(pathFor(a), nil, 200) != pdf {
		t.Fatal("producer purge removed input")
	}
	expire(a)
	download(b, b.Access.Token, 200)
	x.count("generated_files WHERE file_id='"+shared+"'", 1)
	expire(b)
	checkExpired()
	expire(producer)
	x.count("output_manifests WHERE file_id='"+shared+"'", 0)
	if hasTestFile(t, x.Store, shared) {
		t.Fatal("last reference did not release PDF")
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

func TestOptionalFileNotRequested(t *testing.T) {
	x := newFlowFixture(t)
	d, err := catalog.Load("../../examples/workflow/deployment.json")
	if err != nil {
		t.Fatal(err)
	}
	x.d = d
	x.restart()
	payload := schemaMap{"customer": "Demo", "amount_czk": 120}
	for _, standalone := range []bool{true, false} {
		if standalone {
			id := x.call("propose_invoice_create", schemaMap{"connection": "billing", "payload": payload}, false)["action_id"].(string)
			h, err := Review(d, x.Store, x.verify)
			if err != nil {
				t.Fatal(err)
			}
			path := "/actions/" + id
			x.request(h, path+"/decision", formFor(x.request(h, path, nil, 200), "approve"), 303)
		} else {
			plan := catalog.Plan{Title: "Only invoice", Steps: []catalog.Step{{ID: "invoice", Action: "invoice.create", Connection: "billing", Payload: payload}}}
			id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
			x.decide(id, "approve")
		}
		e := x.accepted()
		if len(e.RequestedOutputs) != 0 {
			t.Fatal(e.RequestedOutputs)
		}
		url := d.Connections["billing"].ResultURL
		u := webhook.OutputUpload{Path: "/pdf", Filename: "file.pdf", ContentType: "application/pdf", Size: 42}
		req, err := e.NewBearerUploadRequest(t.Context(), url, u, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		x.report(req, 400)
		out := map[string]string{"number": "FV-99", "pdf": "760dc451-10bd-4590-b1a0-3fcf38543212"}
		for _, code := range []int{400, 201} {
			req, err = e.NewBearerOutputRequest(t.Context(), url, out, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			x.report(req, code)
			delete(out, "pdf")
		}
		x.count("uploads", 0)
	}
}

func TestUpgradeSealedOutputReferences(t *testing.T) {
	x := newFlowFixture(t)
	x.call("propose_workflow", diamond(), false)
	// Restore the two kinds of v10 sealed outputs. One has already moved to
	// its recipient. The other is waiting for its recipient's second parent.
	_, err := x.db.Exec(`DROP VIEW action_files;
 DROP TRIGGER discard_last_reference;
 DROP TRIGGER discard_output_file;
 DROP TABLE generated_files;
 CREATE TRIGGER discard_output_file AFTER DELETE ON output_files BEGIN
 DELETE FROM uploads WHERE id=OLD.file_id AND action_id IS NULL;
 END;
 INSERT INTO execution_rounds SELECT action_id,1,'round','succeeded' FROM workflow_steps WHERE name='root';
 INSERT INTO execution_outputs SELECT action_id,'round',x'7b7d' FROM workflow_steps WHERE name='root';
 PRAGMA user_version=10;`)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"attached", "waiting", "expired"} {
		putTestFile(t, x.Store, id)
		_, err = x.db.Exec(`INSERT INTO uploads(id,issuer,subject,filename,mime,size,expires,sha,action_id)
 VALUES(?1,'','billing','invoice.pdf','application/pdf',1,
 CASE WHEN ?1='expired' THEN 0 ELSE unixepoch()+600 END,?2,
 CASE WHEN ?1='attached' THEN (SELECT action_id FROM workflow_steps WHERE name='left') END)`, id, digest([]byte("a")))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = x.db.Exec("INSERT INTO output_files VALUES('round',?,?,?)", "/"+id, id, digest([]byte("a"))); err != nil {
			t.Fatal(err)
		}
	}
	x.restart()
	if err = x.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.count("action_files f JOIN workflow_steps s USING(action_id) WHERE f.id='attached' AND output=0 AND name='left'", 1)
	x.count("action_files f JOIN workflow_steps s USING(action_id) WHERE f.id='waiting' AND output=1 AND name='root'", 1)
	x.count("uploads", 2)
	if _, err = x.db.Exec("UPDATE uploads SET expires=0"); err != nil {
		t.Fatal(err)
	}
	x.restart()
	if err = x.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.count("uploads", 2)
}
