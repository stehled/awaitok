package proposal

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCheckpointResolution(t *testing.T) {
	x := outputFixture(t)
	x.d.Actions[0].Workflow.Checkpoint = "after_resolution"
	plan := diamond()
	left := &plan.Steps[1]
	left.Checkpoint = "none"
	left.Bindings = schemaMap{"/title": schemaMap{"step": "root", "path": "/number"}}
	delete(left.Payload, "title")
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	x.decide(id, "approve")
	e := x.accepted()
	r, err := e.NewBearerOutputRequest(t.Context(), x.d.Connections["personal"].ResultURL, map[string]string{"number": "FV-421"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	x.report(r, 201)
	x.restart()
	x.count("outbox", 2)
	x.count("outbox o JOIN workflow_steps s USING(action_id) WHERE s.name='right'", 1)
	x.count("outbox o JOIN workflow_steps s USING(action_id) WHERE s.name='left'", 0)
	if !strings.Contains(x.review("/", nil, 200), id+"#step-left") || !strings.Contains(x.review("/history", nil, 200), "checkpoint") {
		t.Fatal("missing checkpoint")
	}
	path := "/workflows/" + id
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	body := x.request(h, path, nil, 200)
	if !strings.Contains(body, "FV-421") {
		t.Fatal("missing resolved payload")
	}
	form := formFor(body, "checkpoint:left")
	form.Set("proof", "forged")
	x.request(h, path, form, 409)
	form = formFor(body, "checkpoint:left")
	x.request(h, path, form, 303)
	x.request(h, path, form, 409)
	x.count("outbox", 3)
	x.count("outbox o JOIN workflow_steps s USING(action_id) JOIN approval_hashes h USING(action_id) JOIN workflow_checkpoints c USING(action_id) WHERE s.name='left' AND o.revision=2 AND h.hash=c.digest", 1)
}

func TestCheckpointDecisions(t *testing.T) {
	for _, op := range []string{"reject", "expire", "confirm"} {
		t.Run(op, func(t *testing.T) {
			x := newFlowFixture(t)
			plan := diamond()
			plan.Steps[3].Checkpoint = "always"
			x.d.Actions[0].Approval.RequireConfirmation = op == "confirm"
			id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
			path := "/workflows/" + id
			h, err := Review(x.d, x.Store, x.verify)
			if err != nil {
				t.Fatal(err)
			}
			body := x.request(h, path, nil, 200)
			if op == "confirm" {
				body = x.request(h, path, formFor(body, "confirm"), 200)
			}
			x.request(h, path, formFor(body, "approve"), 303)
			x.count("outbox", 0)
			body = x.request(h, path, nil, 200)
			switch op {
			case "reject":
				x.request(h, path, formFor(body, "reject_checkpoint:root"), 303)
			case "expire":
				if _, err := x.db.Exec("UPDATE workflow_checkpoints SET due=1"); err != nil {
					t.Fatal(err)
				}
				x.request(h, path, formFor(body, "checkpoint:root"), 409)
				if err := x.expireMetadata(t.Context()); err != nil {
					t.Fatal(err)
				}
				x.count("workflow_events WHERE event LIKE 'checkpoint_expired%'", 1)
			case "confirm":
				body = x.request(h, path, formFor(body, "checkpoint:root"), 200)
				x.count("outbox", 0)
				x.request(h, path, formFor(body, "checkpoint:root"), 303)
				x.count("outbox", 1)
				return
			}
			x.count("outbox", 0)
			x.count("workflows WHERE status='stopped'", 1)
		})
	}
}

func TestCheckpointProofIsStepSpecific(t *testing.T) {
	x := newFlowFixture(t)
	plan := diamond()
	plan.Steps = plan.Steps[1:3]
	for i := range plan.Steps {
		plan.Steps[i].Depends = nil
		plan.Steps[i].Checkpoint = "always"
	}
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	x.decide(id, "approve")
	path := "/workflows/" + id
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	body := x.request(h, path, nil, 200)
	if strings.Count(body, `name="proof"`) != 2 {
		t.Fatal("expected two ready checkpoints")
	}
	// formFor takes the last hidden value, which belongs to right.
	form := formFor(body, "checkpoint:left")
	x.request(h, path, form, 409)
	x.count("outbox", 0)
	form.Set("decision", "checkpoint:right")
	x.request(h, path, form, 303)
	x.count("outbox o JOIN workflow_steps s USING(action_id) WHERE s.name='right'", 1)
	x.count("outbox", 1)
	x.decide(id, "checkpoint:left")
	x.count("outbox", 2)
}

func TestCheckpointTighteningStopsPendingPlan(t *testing.T) {
	x := newFlowFixture(t)
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	x.d.Actions[0].Workflow.Checkpoint = "always"
	x.restart()
	if status := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; status != "stopped" {
		t.Fatal(status)
	}
	x.count("outbox", 0)
}

func TestReviewerAddsCheckpoint(t *testing.T) {
	x := newFlowFixture(t)
	plan := diamond()
	plan.Steps[1].Checkpoint = "always"
	// Without bindings this mode does not stop the step on its own.
	plan.Steps[2].Checkpoint = "after_resolution"
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	path := "/workflows/" + id
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	body := x.request(h, path, nil, 200)
	for name, want := range map[string]bool{"join": true, "right": true, "left": false, "root": false} {
		if strings.Contains(body, `value="add_checkpoint:`+name+`"`) != want {
			t.Fatal("wrong control for", name)
		}
	}
	if strings.Contains(x.request(h, path+"?edit=root", nil, 200), "add_checkpoint:") {
		t.Fatal("control would discard unsaved edits")
	}
	for _, name := range []string{"left", "root", "missing"} {
		x.request(h, path, formFor(body, "add_checkpoint:"+name), 409)
	}
	forged := formFor(body, "add_checkpoint:join")
	forged.Set("csrf", "forged")
	x.request(h, path, forged, 403)
	x.count("workflows WHERE revision=1", 1)

	for _, name := range []string{"right", "join"} {
		x.request(h, path, formFor(x.request(h, path, nil, 200), "add_checkpoint:"+name), 303)
	}
	x.count("workflows WHERE revision=3", 1)
	x.count("workflow_checkpoints WHERE mode='always'", 3)
	x.count("workflow_events WHERE event LIKE 'checkpoint_added%' AND subject<>''", 2)
	// The page loaded before the change must not approve the tightened plan.
	x.request(h, path, formFor(body, "approve"), 409)

	x.restart()
	x.decide(id, "approve")
	h, err = Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	body = x.request(h, path, nil, 200)
	if strings.Contains(body, "add_checkpoint:") || strings.Contains(body, "remove_checkpoint:") {
		t.Fatal("control shown after approval")
	}
	x.request(h, path, formFor(body, "remove_checkpoint:right"), 409)
	x.report(succeeded(t, x), 201)
	x.count("outbox", 1)
	x.decide(id, "checkpoint:right")
	x.count("outbox o JOIN workflow_steps s USING(action_id) WHERE s.name='right'", 1)
}

func succeeded(t *testing.T, x *flowFixture) *http.Request {
	t.Helper()
	r, err := x.accepted().NewBearerResultRequest(t.Context(), x.d.Connections["personal"].ResultURL, "succeeded", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReviewerRemovesCheckpoint(t *testing.T) {
	x := outputFixture(t)
	x.d.Actions[0].Workflow.Checkpoint = "after_resolution"
	plan := diamond()
	left := &plan.Steps[1]
	left.Bindings = schemaMap{"/title": schemaMap{"step": "root", "path": "/number"}}
	delete(left.Payload, "title")
	plan.Steps[2].Checkpoint = "always"
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	path := "/workflows/" + id
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	decide := func(op string, code int) string {
		t.Helper()
		x.request(h, path, formFor(x.request(h, path, nil, 200), op), code)
		return x.request(h, path, nil, 200)
	}
	// Neither the configured nor the requested checkpoint belongs to the reviewer.
	for _, name := range []string{"left", "right", "join"} {
		decide("remove_checkpoint:"+name, 409)
	}
	body := decide("add_checkpoint:join", 303)
	stale := formFor(body, "approve")
	if strings.Count(body, `class="gate"`) != 3 {
		t.Fatal("graph must mark every checkpoint")
	}
	if strings.Count(body, " · required</span>") != 2 || !strings.Contains(body, "Checkpoint before <strong>join</strong></span>") {
		t.Fatal("dividers must tell required checkpoints from added ones")
	}
	if strings.Count(body, `value="remove_checkpoint:`) != 1 || strings.Contains(body, "add_checkpoint:join") {
		t.Fatal("expected removal only for the added checkpoint")
	}
	decide("add_checkpoint:join", 409)
	body = decide("remove_checkpoint:join", 303)
	if strings.Contains(body, "remove_checkpoint:") || !strings.Contains(body, "add_checkpoint:join") || !strings.Contains(body, "Revision 3") {
		t.Fatal("checkpoint not removed")
	}
	x.request(h, path, stale, 409)
	x.count("reviewer_checkpoints", 0)
	x.count("workflow_checkpoints WHERE mode='after_resolution'", 3) // The proposed mode is back.
	x.count("workflow_events WHERE event='checkpoint_removed · join'", 1)

	// A policy tightened after the addition makes the checkpoint mandatory.
	decide("add_checkpoint:join", 303)
	x.d.Actions[0].Workflow.Checkpoint = "always"
	decide("remove_checkpoint:join", 409)
	x.d.Actions[0].Workflow.Checkpoint = "after_resolution"
	decide("remove_checkpoint:join", 303)
	x.restart()
	x.decide(id, "approve")
	x.count("outbox", 1)
}

func TestAddCheckpointRequiresHistory(t *testing.T) {
	x := newFlowFixture(t)
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	path := "/workflows/" + id
	delete(x.d.Connections["personal"].Grants, "history")
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	body := x.request(h, path, nil, 200)
	if strings.Contains(body, "add_checkpoint:") || !strings.Contains(body, `value="approve"`) {
		t.Fatal("offered a checkpoint this reviewer cannot release")
	}
	x.request(h, path, formFor(body, "add_checkpoint:join"), 409)
	x.count("workflow_checkpoints", 0)
}
