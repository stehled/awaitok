package catalog

import "testing"

func TestWorkflowTransferPolicy(t *testing.T) {
	for _, mode := range []string{"prohibition", "no opt-in", "type", "publish file", "account", "file policy", "optional"} {
		t.Run(mode, func(t *testing.T) {
			d, err := Load("../../examples/workflow/deployment.json")
			if err != nil {
				t.Fatal(err)
			}
			input := &d.Actions[1]
			switch mode {
			case "prohibition":
				input.Rules = []Rule{{Decision: "reject", Conditions: []Condition{{Path: "/files/0"}}}}
			case "no opt-in":
				d.WorkflowTransfers[0].To.Path = "/to"
			case "type":
				input.Inputs["subject"] = FieldSpec{Type: "integer", Bindable: true}
			case "publish file":
				d.PublishedOutputs[0].Path = "/pdf"
			case "account":
				d.WorkflowTransfers[0].From.Connection = "office"
			case "file policy":
				input.Inputs["files"].Items.File.ContentTypes = []string{"text/plain"}
			case "optional":
				d.Actions[0].OutputValidator.Required = []string{"pdf"}
			}
			if err := d.validateTransfers(); err == nil {
				t.Fatal("unsafe transfer allowed")
			}
		})
	}
}
