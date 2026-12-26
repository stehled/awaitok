package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type flowFixture struct {
	*Store
	t     *testing.T
	d     *catalog.Deployment
	owner catalog.Principal
	path  string
}

func newFlowFixture(t *testing.T) *flowFixture {
	t.Helper()
	d, err := catalog.Load("../../examples/config/results.json")
	if err != nil {
		t.Fatal(err)
	}
	d.WorkflowActions = []string{"note.create"}
	x := &flowFixture{t: t, d: d, owner: d.Roles["operator"][0], path: filepath.Join(t.TempDir(), "flows.db")}
	x.restart()
	t.Cleanup(func() {
		if err := x.Close(); err != nil {
			t.Error(err)
		}
	})
	return x
}
func (x *flowFixture) restart() {
	if x.Store != nil {
		if err := x.Close(); err != nil {
			x.t.Fatal(err)
		}
	}
	var err error
	x.Store, err = Open(x.path)
	if err != nil {
		x.t.Fatal(err)
	}
	if err = x.ConfigureRetention(x.d); err != nil {
		x.t.Fatal(err)
	}
	if err = x.BlockStale(x.d); err != nil {
		x.t.Fatal(err)
	}
}
func (x *flowFixture) verify(*http.Request) (catalog.Principal, error) { return x.owner, nil }
func (x *flowFixture) call(name string, args any, wantError bool) map[string]any {
	x.t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		x.t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, b)
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(raw))
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	w := httptest.NewRecorder()
	Handler(x.d, x.Store, nil, x.verify).ServeHTTP(w, r)
	var out struct {
		Result *struct {
			IsError           bool
			StructuredContent map[string]any
		}
	}
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Result == nil || out.Result.IsError != wantError {
		x.t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
	}
	return out.Result.StructuredContent
}

func (x *flowFixture) review(path string, form url.Values, code int) string {
	x.t.Helper()
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		x.t.Fatal(err)
	}
	return x.request(h, path, form, code)
}
func (x *flowFixture) request(h http.Handler, path string, form url.Values, code int) string {
	x.t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	if form != nil {
		r = httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", x.d.Access.ReviewOrigin())
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != code {
		x.t.Fatalf("%s expected %d got %d %s", path, code, w.Code, w.Body.String())
	}
	return w.Body.String()
}
func formFor(body, decision string) url.Values {
	f := url.Values{"decision": {decision}}
	for _, m := range regexp.MustCompile(`type="hidden" name="([^"]+)" value="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		f.Set(m[1], m[2])
	}
	return f
}
func (x *flowFixture) decide(id, op string) {
	x.t.Helper()
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		x.t.Fatal(err)
	}
	path := "/workflows/" + id
	x.request(h, path, formFor(x.request(h, path, nil, 200), op), 303)
}
func diamond() catalog.Plan {
	st := func(id string, parents ...string) catalog.Step {
		return catalog.Step{ID: id, Action: "note.create", Connection: "personal", Depends: parents, Payload: map[string]any{"title": id, "content": "example"}}
	}
	return catalog.Plan{Title: "Diamond", Steps: []catalog.Step{st("join", "left", "right"), st("left", "root"), st("right", "root"), st("root")}}
}
func (x *flowFixture) count(table string, want int) {
	x.t.Helper()
	var n int
	if err := x.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
		x.t.Fatalf("%s got %d want %d %v", table, n, want, err)
	}
}

func TestWorkflowValidation(t *testing.T) {
	x := newFlowFixture(t)
	x.call("list_action_types", map[string]any{}, false)
	x.call("validate_workflow", diamond(), false)
	for _, change := range []func(*catalog.Plan){
		func(p *catalog.Plan) { p.Steps[3].Depends = []string{"join"} },
		func(p *catalog.Plan) { p.Steps[3].Depends = []string{"missing"} },
		func(p *catalog.Plan) { p.Steps[0].Depends = []string{"left", "left"} },
		func(p *catalog.Plan) { p.Steps[0].ID = "root" },
		func(p *catalog.Plan) { p.Steps[0].ID = "bad name" },
		func(p *catalog.Plan) { p.Steps[0].Connection = "other" },
		func(p *catalog.Plan) { delete(p.Steps[0].Payload, "title") },
	} {
		p := diamond()
		change(&p)
		x.call("validate_workflow", p, true)
	}
	x.d.Actions[0].Rules = []catalog.Rule{{ID: "deny", Decision: "reject"}}
	x.call("propose_workflow", diamond(), true)
	x.d.Actions[0].Rules = nil
	c := x.d.Connections["personal"]
	for _, change := range []func(*catalog.Connection){
		func(c *catalog.Connection) { c.ResultTimeout = 0 },
		func(c *catalog.Connection) { c.ResultURL = "" },
		func(c *catalog.Connection) { c.Grants = nil },
	} {
		cc := c
		change(&cc)
		x.d.Connections["personal"] = cc
		x.call("propose_workflow", diamond(), true)
	}
	x.d.Connections["personal"] = c
	x.d.WorkflowActions = nil
	x.call("propose_workflow", diamond(), true)
	x.count("workflows", 0)
	x.count("actions", 0)
}

func TestWorkflowReview(t *testing.T) {
	x := newFlowFixture(t)
	x.d.Actions[0].Approval.RequireConfirmation = true
	p := diamond()
	p.RequestID = "one"
	id := x.call("propose_workflow", p, false)["workflow_id"].(string)
	path := "/workflows/" + id
	if body := x.review("/", nil, 200); strings.Count(body, path) != 1 || strings.Contains(body, "/actions/") {
		t.Fatal(body)
	}
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	old := formFor(x.request(h, path, nil, 200), "approve")
	x.request(h, path, old, 409)
	form := formFor(x.request(h, path+"?edit=root", nil, 200), "edit:root")
	form.Set("edit:/title", "Changed")
	x.request(h, path, form, 303)
	x.request(h, path, old, 409)
	if r := x.call("propose_workflow", p, false); r["workflow_id"] != id || r["revision"] != float64(2) {
		t.Fatal(r)
	}
	p.Title = "changed"
	x.call("propose_workflow", p, true)
	x.call("withdraw_workflow", schemaMap{"workflow_id": id, "revision": 1}, true)
	body := x.request(h, path, nil, 200)
	if !strings.Contains(body, "Changes since revision 1") || !strings.Contains(body, "Changed") {
		t.Fatal(body)
	}
	confirm := formFor(body, "confirm")
	final := formFor(x.request(h, path, confirm, 200), "approve")
	x.count("outbox", 0)
	x.request(h, path, final, 303)
	x.call("withdraw_workflow", schemaMap{"workflow_id": id, "revision": 2}, true)
	x.count("outbox", 1)
	x.decide(id, "stop")
	x.count("outbox", 1)
	if _, _, err := x.claim(t.Context(), x.d, actionsByType(x.d), "[]", "{}"); err != sql.ErrNoRows {
		t.Fatal(err)
	}
}

func TestWorkflowExecution(t *testing.T) {
	x := newFlowFixture(t)
	pub, sk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: "demo", Ed25519Key: sk}
	delivered := make(chan webhook.Envelope, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifier := webhook.Verifier{Profile: webhook.Ed25519, TargetURI: "http://" + r.Host + "/job", Ed25519Keys: map[string]ed25519.PublicKey{"demo": pub}}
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
	c := x.d.Connections["personal"]
	c.SignatureProfile = webhook.Ed25519
	c.Destination = server.URL + "/job"
	x.d.Connections["personal"] = c
	ctx := t.Context()
	send := func(e webhook.Envelope, code int) {
		t.Helper()
		r, err := e.NewBearerResultRequest(ctx, c.ResultURL, "succeeded", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		x.Results(x.d).ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("result got %d want %d", w.Code, code)
		}
	}
	deliver := func() webhook.Envelope {
		t.Helper()
		v, n, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
		if err != nil {
			t.Fatal(err)
		}
		code, _ := x.send(ctx, server.Client(), v, c, signer, 3*time.Second)
		if code != 201 {
			t.Fatal(code)
		}
		e := <-delivered
		send(e, 409)
		if err = x.finishAttempt(ctx, v, n, "delivered", 0, code); err != nil {
			t.Fatal(err)
		}
		return e
	}
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	x.decide(id, "approve")
	root := deliver()
	x.count("outbox", 1)
	send(root, 201)
	send(root, 200)
	x.count("outbox", 3)
	left, right := deliver(), deliver()
	send(left, 201)
	x.count("outbox", 3)
	x.restart()
	if _, err = x.db.Exec("UPDATE result_deadlines SET due=0"); err != nil {
		t.Fatal(err)
	}
	// The late callback arrives before the next deadline sweep.
	send(right, 201)
	x.count("outbox", 3)
	status := func(want string) {
		t.Helper()
		if got := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; got != want {
			t.Fatalf("want %s got %v", want, got)
		}
	}
	status("paused")
	x.decide(id, "resume")
	x.restart()
	x.count("outbox", 4)
	join := deliver()
	send(join, 201)
	send(join, 200)
	status("succeeded")
	x.count("actions", 4)
	x.count("delivery_attempts", 4)
	if !strings.Contains(x.review("/history", nil, 200), id) {
		t.Fatal("missing history")
	}
}

func TestWorkflowConcurrentDecisions(t *testing.T) {
	x := newFlowFixture(t)
	ctx := t.Context()
	plan := diamond()
	plan.RequestID = "shared"
	ids := make(chan string, 6)
	for range cap(ids) {
		go func() {
			r := x.workflowRequest(ctx, x.d, x.owner, "", 0, &plan)
			if r.IsError {
				ids <- ""
				return
			}
			ids <- r.StructuredContent.(schemaMap)["workflow_id"].(string)
		}()
	}
	id := <-ids
	for range cap(ids) - 1 {
		if got := <-ids; got != id || got == "" {
			t.Fatal(got, id)
		}
	}
	x.count("workflows", 1)
	x.count("actions", 4)
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	path := "/workflows/" + id
	form := formFor(x.request(h, path, nil, 200), "approve")
	r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", x.d.Access.ReviewOrigin())
	w := httptest.NewRecorder()
	done := make(chan bool)
	go func() { h.ServeHTTP(w, r); done <- w.Code == 303 }()
	withdrawn := !x.workflowRequest(ctx, x.d, x.owner, id, 1, nil).IsError
	approved := <-done
	if approved == withdrawn {
		t.Fatal("expected exactly one winner", approved, withdrawn, w.Code)
	}
	if approved {
		x.count("outbox", 1)
	} else {
		x.count("outbox", 0)
	}
}

func TestWorkflowIsolation(t *testing.T) {
	x := newFlowFixture(t)
	plan := diamond()
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	owner := x.owner
	x.owner.Subject = "another"
	x.d.Roles["operator"] = append(x.d.Roles["operator"], x.owner)
	x.call("get_workflow", schemaMap{"workflow_id": id}, true)
	x.call("withdraw_workflow", schemaMap{"workflow_id": id, "revision": 1}, true)
	x.owner = x.d.Roles["reviewer"][0]
	x.review("/workflows/"+id, nil, 403)
	x.owner = owner
	x.call("withdraw_workflow", schemaMap{"workflow_id": id, "revision": 1}, false)
	if got := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; got != "withdrawn" {
		t.Fatal(got)
	}
	id = x.call("propose_workflow", plan, false)["workflow_id"].(string)
	if _, err := x.db.Exec("UPDATE workflows SET expires=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := x.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; got != "expired" {
		t.Fatal(got)
	}
	x.count("outbox", 0)
}

func TestWorkflowSuspension(t *testing.T) {
	for _, mode := range []string{"drift", "failed", "exhausted", "purged"} {
		t.Run(mode, func(t *testing.T) {
			x := newFlowFixture(t)
			id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
			x.decide(id, "approve")
			ctx := t.Context()
			switch mode {
			case "drift":
				x.d.Connections["personal"].Grants["use"] = nil
				x.restart()
			case "failed":
				v, n, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
				if err != nil {
					t.Fatal(err)
				}
				if err = x.finishAttempt(ctx, v, n, "delivered", 0, 200); err != nil {
					t.Fatal(err)
				}
				token := newToken("akr_")
				if _, err = x.db.Exec("INSERT INTO result_grants VALUES(?,?,?)", digest([]byte(token)), v.Envelope.ExecutionID, time.Now().Unix()+3600); err != nil {
					t.Fatal(err)
				}
				v.Envelope.ResultAccess = webhook.ResultAccess{Token: token, Expires: time.Now().Unix() + 3600}
				r, err := v.Envelope.NewBearerResultRequest(ctx, x.d.Connections["personal"].ResultURL, "hard_fail", time.Now())
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				x.Results(x.d).ServeHTTP(w, r)
				if w.Code != 201 {
					t.Fatal(w.Code)
				}
			case "exhausted":
				v, n, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
				if err != nil {
					t.Fatal(err)
				}
				if err = x.finishAttempt(ctx, v, n, "exhausted", 0, 500); err != nil {
					t.Fatal(err)
				}
				x.review("/history/"+v.ID+"/retry", url.Values{"csrf": {"invalid"}}, 403)
			case "purged":
				if _, err := x.db.Exec("UPDATE actions SET unresolved_at=0 WHERE status='approved'"); err != nil {
					t.Fatal(err)
				}
				if err := x.cleanup(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}"); err != sql.ErrNoRows {
				t.Fatal(err)
			}
			body := x.review("/workflows/"+id, nil, 200)
			if !strings.Contains(body, "paused") || strings.Contains(body, "Resume workflow") {
				t.Fatal(body)
			}
			x.decide(id, "stop")
		})
	}
}

func TestWorkflowRetention(t *testing.T) {
	x := newFlowFixture(t)
	ctx := t.Context()
	plan := diamond()
	plan.RequestID = "retained"
	id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
	x.decide(id, "approve")
	if _, err := x.db.Exec("UPDATE workflows SET status='paused',paused_at=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := x.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; got != "stopped" {
		t.Fatal(got)
	}
	if _, err := x.db.Exec("UPDATE actions SET completed_at=1; UPDATE workflows SET replay_until=1,audit_until=1"); err != nil {
		t.Fatal(err)
	}
	if err := x.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	x.count("workflow_events", 0)
	if body := x.review("/workflows/"+id, nil, 200); strings.Contains(body, "Diamond") || strings.Contains(body, "example</") {
		t.Fatal(body)
	}
	if got := x.call("propose_workflow", plan, false)["workflow_id"]; got == id {
		t.Fatal("expired request ID reused")
	}
}

func TestWorkflowConfig(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"results.json", "note.create.json"} {
		b, err := os.ReadFile("../../examples/config/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "results.json" {
			b = []byte(strings.Replace(string(b), "{", `{"workflow_actions":["note.create"],`, 1))
		}
		if err = os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	d, err := catalog.Load(filepath.Join(dir, "results.json"))
	if err != nil || len(d.WorkflowActions) != 1 {
		t.Fatal(err)
	}
}

// A stop may lose to a lease already taken. It must still fence all
// subsequent claims, including a retry of the in-flight delivery.
func TestWorkflowStopDuringClaim(t *testing.T) {
	x := newFlowFixture(t)
	ctx := t.Context()
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	x.decide(id, "approve")
	actions := actionsByType(x.d)
	done := make(chan error)
	go func() {
		v, n, err := x.claim(ctx, x.d, actions, "[]", "{}")
		if err == nil {
			err = x.finishAttempt(ctx, v, n, "retrying", 0, 503)
		}
		done <- err
	}()
	x.decide(id, "stop")
	if err := <-done; err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	x.restart()
	if _, _, err := x.claim(ctx, x.d, actions, "[]", "{}"); err != sql.ErrNoRows {
		t.Fatal(err)
	}
}

func TestWorkflowIndependentApprovalDenied(t *testing.T) {
	x := newFlowFixture(t)
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	var actionID string
	if err := x.db.QueryRow("SELECT action_id FROM workflow_steps WHERE workflow_id=? LIMIT 1", id).Scan(&actionID); err != nil {
		t.Fatal(err)
	}
	h, err := Review(x.d, x.Store, x.verify)
	if err != nil {
		t.Fatal(err)
	}
	page := x.request(h, "/actions/"+actionID, nil, 200)
	if strings.Contains(page, `name="decision"`) {
		t.Fatal(page)
	}
	form := formFor(x.request(h, "/workflows/"+id, nil, 200), "approve")
	x.request(h, "/actions/"+actionID+"/decision", form, 409)
	form.Set("csrf", "wrong")
	x.request(h, "/workflows/"+id, form, 403)
	x.count("outbox", 0)
}

func TestWorkflowDeadlineBeforeSweep(t *testing.T) {
	for _, stage := range []string{"claim", "advance"} {
		t.Run(stage, func(t *testing.T) {
			x := newFlowFixture(t)
			ctx := t.Context()
			plan := diamond()
			plan.Steps[1].Depends = nil // left and root start independently
			id := x.call("propose_workflow", plan, false)["workflow_id"].(string)
			x.decide(id, "approve")
			left := x.accepted()
			var root webhook.Envelope
			if stage == "advance" {
				root = x.accepted()
			}
			if _, err := x.db.Exec("UPDATE result_deadlines SET due=1 WHERE execution_id=?", left.ExecutionID); err != nil {
				t.Fatal(err)
			}
			if stage == "claim" {
				_, n, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
				if n != 0 || err != nil && err != sql.ErrNoRows {
					t.Fatalf("claimed overdue work: attempt %d, %v", n, err)
				}
			} else {
				r, err := root.NewBearerResultRequest(ctx, x.d.Connections["personal"].ResultURL, "succeeded", time.Now())
				if err != nil {
					t.Fatal(err)
				}
				x.report(r, 201)
			}
			x.count("outbox", 2)
			if got := x.call("get_workflow", schemaMap{"workflow_id": id}, false)["status"]; got != "paused" {
				t.Fatal(got)
			}
		})
	}
}

func TestWorkflowStoppedLeaseRetention(t *testing.T) {
	x := newFlowFixture(t)
	ctx := t.Context()
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	x.decide(id, "approve")
	v, _, err := x.claim(ctx, x.d, actionsByType(x.d), "[]", "{}")
	if err != nil {
		t.Fatal(err)
	}
	x.restart()
	x.decide(id, "stop")
	if _, err = x.db.Exec("UPDATE actions SET unresolved_at=1 WHERE id=?", v.ID); err != nil {
		t.Fatal(err)
	}
	for _, expired := range []bool{false, true} {
		lease := time.Now().Add(time.Hour).UnixNano()
		if expired {
			lease = 1
		}
		if _, err = x.db.Exec("UPDATE outbox SET lease_until=?", lease); err != nil {
			t.Fatal(err)
		}
		if err = x.cleanup(ctx); err != nil {
			t.Fatal(err)
		}
		var purged, empty bool
		if err = x.db.QueryRow("SELECT a.purged,length(o.envelope)=0 FROM actions a JOIN outbox o ON a.id=o.action_id WHERE a.id=?", v.ID).Scan(&purged, &empty); err != nil {
			t.Fatal(err)
		}
		if purged != expired || empty != expired {
			t.Fatalf("expired=%t purged=%t empty=%t", expired, purged, empty)
		}
	}
	x.count("delivery_attempts", 1)
}

func TestWorkflowReplayAfterPolicyChange(t *testing.T) {
	x := newFlowFixture(t)
	plan := diamond()
	plan.RequestID = "original"
	id := x.call("propose_workflow", plan, false)["workflow_id"]
	x.d.Actions[0].Rules = []catalog.Rule{{ID: "deny", Decision: "reject"}}
	x.restart()
	if got := x.call("propose_workflow", plan, false); got["workflow_id"] != id || got["status"] != "stopped" {
		t.Fatal(got)
	}
	plan.Title = "different"
	if got := x.call("propose_workflow", plan, true); got["code"] != "request_id_conflict" {
		t.Fatal(got)
	}
	plan.RequestID = "fresh"
	x.call("propose_workflow", plan, true)
	x.count("workflows", 1)
}

func TestWorkflowHistoryAliases(t *testing.T) {
	x := newFlowFixture(t)
	owner := x.owner
	reviewer := x.d.Roles["reviewer"][0]
	x.d.Roles["operator"] = append(x.d.Roles["operator"], reviewer)
	x.d.Aliases = map[string]map[string]string{
		owner.Issuer: {owner.Subject: "Alice & Co", reviewer.Subject: "Bob"},
		"another":    {owner.Subject: "Wrong issuer"},
	}
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	check := func(path string, names ...string) {
		t.Helper()
		body := x.review(path, nil, 200)
		for _, name := range names {
			if !strings.Contains(body, name) || strings.Contains(body, "Wrong issuer") {
				t.Errorf("%s missing %q or wrong issuer", path, name)
			}
		}
	}
	check("/", "Alice &amp; Co")
	x.owner = reviewer
	x.decide(id, "approve")
	var root string
	if err := x.db.QueryRow("SELECT action_id FROM workflow_steps WHERE workflow_id=? AND name='root'", id).Scan(&root); err != nil {
		t.Fatal(err)
	}
	check("/history", "Alice &amp; Co")
	check("/workflows/"+id, "Alice &amp; Co", "Bob")
	check("/history/"+root, "Alice &amp; Co", "Bob")
	x.d.Aliases = nil
	check("/history/"+root, owner.Subject, reviewer.Subject)
	check("/workflows/"+id, owner.Subject, reviewer.Subject)

	// A retry-only operator can see delivery state but no actor identities.
	x.d.Aliases = map[string]map[string]string{owner.Issuer: {owner.Subject: "Private alias"}}
	delete(x.d.Connections["personal"].Grants, "history")
	body := x.review("/history", nil, 200)
	if !strings.Contains(body, "/history/"+root) || strings.Contains(body, "Private alias") || strings.Contains(body, owner.Subject) || strings.Contains(body, owner.Issuer) {
		t.Fatal("retry-only history must show the delivery without the proposer")
	}
}

func TestWorkflowHistoryGrouping(t *testing.T) {
	x := newFlowFixture(t)
	path := func() string {
		return "/workflows/" + x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	}
	older := path()
	x.decide(strings.TrimPrefix(older, "/workflows/"), "reject")
	action := x.call("propose_note_create", schemaMap{"connection": "personal", "payload": schemaMap{"title": "test", "content": "standalone"}}, false)
	solo := "/history/" + action["action_id"].(string)
	newer := path()
	if strings.Contains(x.review("/history", nil, 200), newer) {
		t.Fatal("pending workflow in history")
	}
	x.decide(strings.TrimPrefix(newer, "/workflows/"), "approve")
	body := x.review("/history", nil, 200)
	if strings.Count(body, "history-flow") != 2 || strings.Count(body, "history-step") != 8 || !strings.Contains(body, solo) || strings.Index(body, newer) > strings.Index(body, solo) || strings.Index(body, solo) > strings.Index(body, older) {
		t.Fatal("expected one entry per submission, newest first")
	}
	for _, q := range []string{"status=running", "status=running&type=note.create&account=personal", "execution=queued"} {
		body = x.review("/history?"+q, nil, 200)
		if !strings.Contains(body, newer) || strings.Contains(body, older) || strings.Contains(body, solo) || !strings.Contains(body, "1 matching") {
			t.Errorf("wrong match for %s", q)
		}
	}
	for range 23 {
		x.decide(strings.TrimPrefix(path(), "/workflows/"), "reject")
	}
	first := x.review("/history", nil, 200)
	second := x.review("/history?page=2", nil, 200)
	if !strings.Contains(first, "Page 1 of 2") || strings.Contains(first, older) || !strings.Contains(first, solo) || !strings.Contains(second, older) || strings.Contains(second, solo) {
		t.Fatal("pagination split a workflow")
	}
}

func TestWorkflowGraph(t *testing.T) {
	x := newFlowFixture(t)
	id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
	body := x.review("/workflows/"+id, nil, 200)
	if strings.Count(body, `class="graph-layer"`) != 3 || strings.Count(body, `data-parents="root"`) != 2 || !strings.Contains(body, `data-step="join" data-parents="left right"`) || strings.Index(body, `href="#step-root"`) > strings.Index(body, `href="#step-join"`) {
		t.Fatal("incorrect fork or join")
	}
}
