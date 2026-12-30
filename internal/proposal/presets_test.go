package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const presetHTML = "Kind regards<br>"

func newPresetFixture(t *testing.T, path string) *flowFixture {
	t.Helper()
	d, err := catalog.Load("../../examples/config/signature.json")
	if err != nil {
		t.Fatal(err)
	}
	c := d.Connections["office"]
	c.ResultURL, c.ResultTimeout = "https://results.example.org/v1/results/office", 60
	d.Connections["office"] = c
	d.WorkflowActions = []string{"email.send"}
	if path == "" {
		path = filepath.Join(t.TempDir(), "presets.db")
	}
	x := &flowFixture{t: t, d: d, owner: d.Roles["operator"][0], path: path}
	x.restart()
	t.Cleanup(func() { _ = x.Close() })
	return x
}

func email() map[string]any {
	return map[string]any{"to": "ann@example.org", "subject": "Hello", "body": "Text"}
}

func (x *flowFixture) envelope(id string) webhook.Envelope {
	x.t.Helper()
	v, err := loadDetail(x.t.Context(), x.db, id)
	if err != nil {
		x.t.Fatal(err)
	}
	return v.Envelope
}

func signature(t *testing.T, e webhook.Envelope) string {
	t.Helper()
	var payload struct{ Signature string }
	if err := json.Unmarshal(e.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Signature
}

func TestPresetProposal(t *testing.T) {
	x := newPresetFixture(t, "")
	args := map[string]any{"connection": "office", "payload": email(), "request_id": "one"}
	id := x.call("propose_email_send", args, false)["action_id"].(string)
	e := x.envelope(id)
	if !strings.Contains(signature(t, e), presetHTML) || !slices.Equal(e.PresetFields, []string{"/signature"}) {
		t.Fatalf("%s %v", e.Payload, e.PresetFields)
	}

	// A supplied value fails exactly like a field that does not exist.
	failure := func(name string) string {
		payload := email()
		payload[name] = "<b>Agent</b>"
		raw, err := json.Marshal(x.call("propose_email_send", map[string]any{"connection": "office", "payload": payload}, true))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(raw), name, "FIELD")
	}
	if known, unknown := failure("signature"), failure("nonsense"); known != unknown {
		t.Fatalf("preset is distinguishable: %s %s", known, unknown)
	}
	schema, err := json.Marshal(inputSchema(x.d.Actions[0], []string{"office"}))
	if err != nil || strings.Contains(string(schema), "signature") {
		t.Fatal(string(schema), err)
	}

	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	// The page separates the preset and never inlines its markup.
	page := x.request(h, "/actions/"+id, nil, 200)
	preview := "/actions/" + id + "/revisions/1/presets/signature"
	if !strings.Contains(page, `<details class="presets">`) || !strings.Contains(page, `<iframe sandbox loading="lazy"`) || !strings.Contains(page, preview) || strings.Contains(page, presetHTML) {
		t.Fatal(page)
	}
	proposed, _, _ := strings.Cut(page, `<details class="presets">`)
	if strings.Contains(proposed, "ignature") || strings.Contains(x.review("/", nil, 200), "Kind regards") {
		t.Fatal("preset shown among proposed fields")
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", preview, nil))
	csp := w.Header().Get("Content-Security-Policy")
	if w.Code != 200 || w.Body.String() != "<!doctype html>"+signature(t, e) || !strings.HasSuffix(csp, "; sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatal(w.Code, csp, w.Body.String())
	}
	x.review("/actions/"+id+"/revisions/1/presets/body", nil, 404)
	x.review("/actions/"+id+"/revisions/2/presets/signature", nil, 404)

	// Edits keep the preset and cannot target it.
	edit := formFor(page, "edit")
	edit.Set("edit:/signature", "<b>Edited</b>")
	x.request(h, "/actions/"+id+"/decision", edit, 422)
	edit.Del("edit:/signature")
	edit.Set("edit:/body", "Better text")
	x.request(h, "/actions/"+id+"/decision", edit, 303)
	if next := x.envelope(id); next.Revision != 2 || signature(t, next) != signature(t, e) {
		t.Fatalf("revision %d %s", next.Revision, next.Payload)
	}

	owner := x.owner
	x.owner.Subject = "stranger"
	x.review("/actions/"+id+"/revisions/2/presets/signature", nil, 404)
	x.owner = owner

	// A changed value applies to new proposals. Open ones keep the reviewed text.
	x.d.Actions[0].Presets["office"]["/signature"] = "<b>New</b>"
	x.restart()
	if replay := x.call("propose_email_send", args, false); replay["action_id"] != id {
		t.Fatal("replay created another action", replay)
	}
	args["request_id"] = "two"
	next := x.call("propose_email_send", args, false)["action_id"].(string)
	if got := signature(t, x.envelope(next)); got != "<b>New</b>" {
		t.Fatal(got)
	}
	decide := func(id string, code int) {
		h, err := Review(x.d, x.Store, x.verify)
		if err != nil {
			t.Fatal(err)
		}
		path := "/actions/" + id
		x.request(h, path+"/decision", formFor(x.request(h, path, nil, 200), "approve"), code)
	}
	decide(id, 303)

	// Changing which fields are preset invalidates what is still open.
	delete(x.d.Actions[0].Presets, "office")
	x.restart()
	if v, err := loadDetail(t.Context(), x.db, next); err != nil || v.Status != "blocked" {
		t.Fatal(v.Status, err)
	}
}

func TestPresetsPerConnection(t *testing.T) {
	x := newPresetFixture(t, "")
	x.d.Connections["sales"] = x.d.Connections["office"]
	a := &x.d.Actions[0]
	a.Connections = append(a.Connections, "sales")
	a.Presets["sales"] = map[string]any{"/signature": "<i>Sales</i>"}
	for connection, want := range map[string]string{"office": presetHTML, "sales": "<i>Sales</i>"} {
		id := x.call("propose_email_send", map[string]any{"connection": connection, "payload": email()}, false)["action_id"].(string)
		if got := signature(t, x.envelope(id)); !strings.Contains(got, want) {
			t.Errorf("%s: %s", connection, got)
		}
		if got := x.review("/actions/"+id+"/revisions/1/presets/signature", nil, 200); !strings.Contains(got, want) {
			t.Errorf("%s preview: %s", connection, got)
		}
	}
	plan := catalog.Plan{Title: "Both", Steps: []catalog.Step{
		{ID: "office", Action: "email.send", Connection: "office", Payload: email()},
		{ID: "sales", Action: "email.send", Connection: "sales", Payload: email()},
	}}
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	x.decide(id, "approve")
	var count int
	if err := x.db.QueryRow(`SELECT count(DISTINCT json_extract(CAST(envelope AS TEXT),'$.payload.signature')) FROM outbox`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestPresetWorkflow(t *testing.T) {
	x := newPresetFixture(t, "")
	types, err := json.Marshal(x.call("list_action_types", map[string]any{}, false))
	if err != nil || strings.Contains(string(types), "signature") {
		t.Fatal(string(types), err)
	}
	plan := catalog.Plan{Title: "Mail", RequestID: "mail", Steps: []catalog.Step{{ID: "mail", Action: "email.send", Connection: "office", Payload: email()}}}
	x.call("validate_workflow", catalog.Plan{Title: plan.Title, Steps: plan.Steps}, false)
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	x.d.Actions[0].Presets["office"]["/signature"] = "<b>New</b>"
	if replay := x.call("propose_workflow", plan, false); replay["workflow_id"] != id {
		t.Fatal(replay)
	}
	payload := email()
	payload["signature"] = "<b>Agent</b>"
	forged := catalog.Plan{Title: "Mail", Steps: []catalog.Step{{ID: "mail", Action: "email.send", Connection: "office", Payload: payload}}}
	x.call("validate_workflow", forged, true)
	x.call("propose_workflow", forged, true)

	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	page := x.request(h, "/workflows/"+id, nil, 200)
	_, link, ok := strings.Cut(page, `src="/actions/`)
	link, _, _ = strings.Cut(link, `"`)
	if !ok || !strings.Contains(page, `<details class="presets">`) {
		t.Fatal(page)
	}
	// Someone who may only approve can open the preview of the pending plan.
	c := x.d.Connections["office"]
	history := c.Grants["history"]
	c.Grants["history"] = nil
	if got := x.review("/actions/"+link, nil, 200); !strings.Contains(got, presetHTML) {
		t.Fatal(got)
	}
	c.Grants["history"] = history

	edit := formFor(page, "edit:mail")
	edit.Set("edit:/body", "Better text")
	x.request(h, "/workflows/"+id, edit, 303)
	x.decide(id, "approve")
	var raw []byte
	var e webhook.Envelope
	if err := x.db.QueryRow("SELECT envelope FROM outbox").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(signature(t, e), presetHTML) || !strings.Contains(string(e.Payload), "Better text") {
		t.Fatal(string(e.Payload))
	}
}
