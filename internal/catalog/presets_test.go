package catalog

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type object = map[string]any

// loadSignature applies a change to a private copy of the signature example.
func loadSignature(t *testing.T, change func(deployment, contract object, dir string)) (*Deployment, error) {
	t.Helper()
	dir := t.TempDir()
	var files [2]object
	for i, name := range []string{"signature.json", "email.signature.json"} {
		raw, err := os.ReadFile("../../examples/config/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &files[i]); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("signature.html", []byte("<b>Alex</b>"))
	deployment, contract := files[0], files[1]
	presets(deployment)["/signature"] = object{"file": "signature.html"}
	if change != nil {
		change(deployment, contract, dir)
	}
	raw, err := json.Marshal(contract)
	if err != nil {
		t.Fatal(err)
	}
	write("email.signature.json", raw)
	deployment["actions"].([]any)[0].(object)["sha256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
	raw, err = json.Marshal(deployment)
	if err != nil {
		t.Fatal(err)
	}
	write("deployment.json", raw)
	return Load(filepath.Join(dir, "deployment.json"))
}

func presets(d object) object {
	return d["connections"].(object)["office"].(object)["presets"].(object)["email.send"].(object)
}
func input(c object) object    { return c["inputSchema"].(object) }
func property(c object) object { return input(c)["properties"].(object) }

func TestPresetsHiddenFromProposers(t *testing.T) {
	d, err := loadSignature(t, func(d, c object, _ string) {
		input(c)["$defs"] = object{"private": object{"type": "string", "description": "signature secret"}, "address": object{"type": "string", "format": "email"}}
		property(c)["to"] = object{"$ref": "#/$defs/address"}
		property(c)["extra"] = object{"type": "integer"}
		presets(d)["/extra"] = 7
	})
	if err != nil {
		t.Fatal(err)
	}
	a := d.Actions[0]
	schema := string(a.ProposalSchema)
	if strings.Contains(schema, "signature") || strings.Contains(schema, "extra") || strings.Contains(schema, "private") || !strings.Contains(schema, `"address"`) {
		t.Fatal(schema)
	}
	payload := object{"to": "a@example.org", "subject": "Hi", "body": "Text"}
	if err := a.ProposalValidator.Validate(payload); err != nil {
		t.Fatal(err)
	}
	filled := a.Fill("office", payload)
	if len(payload) != 3 || filled["signature"] != "<b>Alex</b>" || a.Validator.Validate(filled) != nil {
		t.Fatal(payload, filled)
	}
	if a.ProposalValidator.Validate(filled) == nil {
		t.Fatal("proposer supplied a preset field")
	}
}

func TestPresetConfiguration(t *testing.T) {
	second := func(d object) {
		connections := d["connections"].(object)
		other := object{}
		for key, value := range connections["office"].(object) {
			other[key] = value
		}
		delete(other, "presets")
		connections["other"] = other
		d["actions"].([]any)[0].(object)["connections"] = []string{"office", "other"}
	}
	for name, test := range map[string]struct {
		change func(d, c object, dir string)
		want   string
	}{
		"missing preset":  {func(d, _ object, _ string) { delete(d["connections"].(object)["office"].(object), "presets") }, "needs a preset"},
		"another account": {func(d, _ object, _ string) { second(d) }, "missing preset for required"},
		"editable": {func(d, _ object, _ string) {
			d["actions"].([]any)[0].(object)["edit_paths"] = []string{"/signature"}
		}, "bindable or editable"},
		"editable text": {func(d, _ object, _ string) { presets(d)["/subject"] = "Fixed" }, "cannot be editable"},
		"bindable text": {func(d, c object, _ string) {
			property(c)["to"].(object)["x-awaitok-bindable"] = true
			presets(d)["/to"] = "a@example.org"
		}, "cannot be bindable"},
		"bindable HTML": {func(_, c object, _ string) { property(c)["signature"].(object)["x-awaitok-bindable"] = true }, "x-awaitok-bindable"},
		"nested HTML": {func(_, c object, _ string) {
			property(c)["notes"] = object{"type": "array", "items": object{"type": "string", "x-awaitok-media-type": "text/html"}}
		}, "only top-level input"},
		"HTML output": {func(_, c object, _ string) {
			c["outputSchema"] = object{"type": "object", "additionalProperties": false, "properties": object{"page": object{"type": "string", "x-awaitok-media-type": "text/html"}}}
		}, "only top-level input"},
		"wrong type":    {func(d, _ object, _ string) { presets(d)["/signature"] = 1 }, "does not match"},
		"unknown field": {func(d, _ object, _ string) { presets(d)["/other"] = "x" }, "top-level scalar"},
		"unknown action": {func(d, _ object, _ string) {
			d["connections"].(object)["office"].(object)["presets"].(object)["chat.send"] = object{"/body": "x"}
		}, "unavailable action"},
		"outside directory": {func(d, _ object, _ string) {
			presets(d)["/signature"] = object{"file": "../signature.html"}
		}, "escapes"},
		"oversized": {func(_, _ object, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "signature.html"), make([]byte, MaxPresetBytes+1), 0600); err != nil {
				t.Fatal(err)
			}
		}, "exceeds"},
		"unsafe HTML": {func(d, _ object, _ string) { presets(d)["/signature"] = "<script>alert(1)</script>" }, "<script> is not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadSignature(t, test.change); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q, got %v", test.want, err)
			}
		})
	}
	// An optional field may stay empty on some accounts but is hidden on all.
	d, err := loadSignature(t, func(d, c object, _ string) {
		second(d)
		input(c)["required"] = []string{"to", "subject", "body"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := d.Actions[0]; strings.Contains(string(a.ProposalSchema), "signature") || len(a.PresetFields("other")) != 0 {
		t.Fatal("optional preset exposed")
	}
}

func TestPresetsPerConnection(t *testing.T) {
	d, err := loadSignature(t, func(d, _ object, _ string) {
		connections := d["connections"].(object)
		other := object{}
		for key, value := range connections["office"].(object) {
			other[key] = value
		}
		other["presets"] = object{"email.send": object{"/signature": "<i>Sales</i>"}}
		connections["sales"] = other
		d["actions"].([]any)[0].(object)["connections"] = []string{"office", "sales"}
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"office": "<b>Alex</b>", "sales": "<i>Sales</i>"} {
		if got := d.Actions[0].Fill(id, object{})["signature"]; got != want {
			t.Errorf("%s: %v", id, got)
		}
	}
}

func TestPresetRules(t *testing.T) {
	d, err := loadSignature(t, func(d, _ object, _ string) {
		d["actions"].([]any)[0].(object)["rules"] = []object{{"id": "fixed", "decision": "reject", "conditions": []object{{"path": "/signature", "op": "eq", "value": "<b>Alex</b>"}}}}
	})
	if err != nil {
		t.Fatal(err)
	}
	a := d.Actions[0]
	payload := a.Fill("office", object{"to": "a@example.org", "subject": "Hi", "body": "Text"})
	if got := a.Evaluate(Principal{}, nil, payload); got.Decision != "reject" {
		t.Fatal(got)
	}
}

func TestPresetHTML(t *testing.T) {
	const png = "data:image/png;base64,iVBORw0KGgo="
	for _, source := range []string{
		"", "Alex & Co < 5", `<p style="color: #123">Hi<br/><b>Alex</b></p>`,
		`<table cellpadding="0"><tr><td><img src="` + png + `" alt="Logo"></td></tr></table>`,
		`<a href="https://example.org/?a=1">Web</a> <a href="mailto:a@example.org">Mail</a>`,
	} {
		if err := checkHTML(source); err != nil {
			t.Errorf("%s: %v", source, err)
		}
	}
	for _, source := range []string{
		"<script>alert(1)</script>", "<SCRIPT src=x>", "<style>p{}</style>", "<svg onload=alert(1)>", "<iframe srcdoc=x></iframe>",
		"<form action=x></form>", "<input>", `<meta http-equiv="refresh">`, "<link>", "<base href=x>", "<object></object>",
		"<p onclick=alert(1)>x</p>", `<b id="x">x</b>`, "<!-- [if mso]> -->", "<!doctype html>", "<p>open", "open</p>", "<b><i></b></i>", "<div/>",
		`<a href="javascript:alert(1)">x</a>`, `<a href=" java&#10;script:alert(1)">x</a>`, `<a href="JaVaScRiPt&colon;alert(1)">x</a>`, `<a href="data:text/html,x">x</a>`, `<a href="/local">x</a>`,
		`<p style="background: URL(https://example.org/x)">x</p>`, `<p style="background: u\72l(x)">x</p>`, `<p style="width: expression(alert(1))">x</p>`,
		"<img>", `<img src="logo.png">`, `<img src="https://example.org/x.png">`, `<img src="cid:logo">`, `<img src="` + png + `" srcset="https://example.org/x">`,
		`<img src="data:image/svg+xml;base64,PHN2Zz4=">`, `<img src="data:image/jpeg;base64,iVBORw0KGgo=">`, `<img src="data:image/png;base64,***">`, `<img src="` + png + `" onerror="x">`,
	} {
		if checkHTML(source) == nil {
			t.Errorf("accepted %s", source)
		}
	}
}
