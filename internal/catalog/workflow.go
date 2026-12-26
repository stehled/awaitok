package catalog

import (
	"fmt"
	"slices"
	"strings"
)

func (d *Deployment) validateWorkflowActions() error {
	if len(d.WorkflowActions) == 0 {
		return nil
	}
	for _, a := range d.Actions {
		if a.ToolName() == "propose_workflow" {
			return fmt.Errorf("tool name collision: propose_workflow")
		}
	}
	for _, kind := range d.WorkflowActions {
		found := false
		for _, a := range d.Actions {
			if a.Type != kind {
				continue
			}
			for _, id := range a.Connections {
				c := d.Connections[id]
				if c.ResultTimeout > 0 && c.ResultURL != "" && (a.FileSchema == nil || c.Files.Enabled) {
					found = true
				}
			}
		}
		if !found {
			return fmt.Errorf("workflow_actions: %q needs a compatible Connection with result reporting and timeout", kind)
		}
	}
	return nil
}

func (d *Deployment) AllowsStep(p Principal, a Action, id string) bool {
	c := d.Connections[id]
	return slices.Contains(d.WorkflowActions, a.Type) && (a.FileSchema == nil || c.Files.Enabled) && c.ResultURL != "" && c.ResultTimeout > 0 && d.Allows(p, a, "propose") && d.AllowsConnection(p, a, id, "use")
}

type Plan struct {
	Title     string `json:"title"`
	Steps     []Step `json:"steps"`
	RequestID string `json:"request_id,omitempty"`
}

// Checkpoint returns the stricter of the deployment policy and the request.
func (a Action) Checkpoint(request string) string {
	for _, mode := range []string{"always", "after_resolution"} {
		if a.Workflow.Checkpoint == mode || request == mode {
			return mode
		}
	}
	return "none"
}

type Step struct {
	Checkpoint string         `json:"checkpoint,omitempty"`
	Bindings   map[string]any `json:"bindings,omitempty"`
	ID         string         `json:"id"`
	Action     string         `json:"action"`
	Connection string         `json:"connection"`
	Depends    []string       `json:"depends_on,omitempty"`
	Payload    map[string]any `json:"payload"`
}

// Check dependencies independently of display order. Wire schemas enforce
// identifier syntax, size limits and unique entries within each parent list.
func (plan Plan) GraphError() (string, string) {
	if strings.TrimSpace(plan.Title) == "" {
		return "/title", "expected a title"
	}
	nodes := map[string]Step{}
	for i, s := range plan.Steps {
		if _, ok := nodes[s.ID]; ok {
			return fmt.Sprintf("/steps/%d/id", i), "duplicate step"
		}
		nodes[s.ID] = s
	}
	visited := map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if done, ok := visited[id]; ok {
			return done
		}
		visited[id] = false
		for _, parent := range nodes[id].Depends {
			if !visit(parent) {
				return false
			}
		}
		visited[id] = true
		return true
	}
	for i, s := range plan.Steps {
		for j, id := range s.Depends {
			if _, ok := nodes[id]; !ok {
				return fmt.Sprintf("/steps/%d/depends_on/%d", i, j), "unknown step"
			}
		}
		if !visit(s.ID) {
			return fmt.Sprintf("/steps/%d/depends_on", i), "cyclic dependency"
		}
	}
	return "", ""
}
