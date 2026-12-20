package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Rule struct {
	ID, Decision, Role string
	Identity           *Principal
	PublicMessage      string `json:"public_message,omitempty"`
	Conditions         []Condition
}

type Condition struct {
	Path, Op  string
	Value     json.RawMessage
	constants []any
}

type Evaluation struct {
	Decision      string            `json:"decision"`
	RuleID        string            `json:"rule_id,omitempty"`
	Results       map[string]string `json:"results"`
	PublicMessage string            `json:"-"`
}

func (d *Deployment) RolesFor(p Principal) []string {
	var roles []string
	for role, members := range d.Roles {
		if slices.Contains(members, p) {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return roles
}

func (a Action) Evaluate(p Principal, roles []string, payload map[string]any) Evaluation {
	result := Evaluation{Decision: "manual", Results: map[string]string{}}
	precedence := map[string]int{"reject": 4, "blocked": 3, "manual": 2, "approve": 1}
	best := 0
	for _, r := range a.Rules {
		match := r.match(p, roles, payload)
		result.Results[r.ID] = match
		if match == "no_match" {
			continue
		}
		decision := r.Decision
		if match == "indeterminate" {
			if decision == "reject" {
				decision = "blocked"
			} else {
				decision = "manual"
			}
		}
		if precedence[decision] > best {
			best = precedence[decision]
			result.Decision = decision
			result.RuleID = r.ID
			result.PublicMessage = r.PublicMessage
		}
	}
	// A file manifest always needs human review. Keep negative outcomes.
	if result.Decision == "approve" && a.FileSchema != nil {
		if refs, err := a.FileRefs(payload); err != nil || len(refs) > 0 {
			result.Decision = "manual"
			result.RuleID = ""
			result.PublicMessage = ""
		}
	}
	return result
}

func (r Rule) match(p Principal, roles []string, payload map[string]any) string {
	if r.Role != "" && !slices.Contains(roles, r.Role) || r.Identity != nil && *r.Identity != p {
		return "no_match"
	}
	result := "match"
	for _, c := range r.Conditions {
		v, ok, _ := FieldAt(payload, c.Path)
		if !ok {
			result = "indeterminate"
			continue
		}
		if n, numeric := v.(json.Number); numeric {
			// Exponents outside Rat's representable range are unknown facts.
			v, ok = new(big.Rat).SetString(string(n))
			if !ok {
				result = "indeterminate"
				continue
			}
		}
		if !c.matches(v) {
			return "no_match"
		}
	}
	return result
}

func (c Condition) matches(v any) bool {
	x, numeric := v.(*big.Rat)
	found := false
	for _, constant := range c.constants {
		if numeric {
			cmp := x.Cmp(constant.(*big.Rat))
			switch c.Op {
			case "gt":
				return cmp > 0
			case "gte":
				return cmp >= 0
			case "lt":
				return cmp < 0
			case "lte":
				return cmp <= 0
			}
			found = cmp == 0
		} else {
			found = v == constant
		}
		if found {
			break
		}
	}
	if c.Op == "neq" || c.Op == "not_in" {
		return !found
	}
	return found
}

func (a Action) validateRules(roles map[string][]Principal) error {
	ids := map[string]bool{}
	for _, r := range a.Rules {
		if ids[r.ID] {
			return fmt.Errorf("duplicate rule %q", r.ID)
		}
		ids[r.ID] = true
		if _, known := roles[r.Role]; r.Role != "" && !known {
			return fmt.Errorf("rule %q: unknown role", r.ID)
		}
		if r.Decision == "approve" && r.Identity == nil && r.Role == "" {
			return fmt.Errorf("rule %q: approval requires identity or role", r.ID)
		}
		if r.Decision != "reject" && r.PublicMessage != "" {
			return fmt.Errorf("rule %q: public_message requires rejection", r.ID)
		}
		for i := range r.Conditions {
			c := &r.Conditions[i]
			schema := a.SchemaAt(c.Path)
			if schema == nil || schema.Types == nil || len(schema.Types.ToStrings()) != 1 {
				return fmt.Errorf("rule %q: unknown or untyped path %q", r.ID, c.Path)
			}
			if !c.compile(schema.Types.ToStrings()[0]) {
				return fmt.Errorf("rule %q: incompatible condition at %q", r.ID, c.Path)
			}
		}
	}
	return nil
}

func (c *Condition) compile(kind string) bool {
	raw, err := jsonschema.UnmarshalJSON(bytes.NewReader(c.Value))
	if err != nil {
		return false
	}
	switch c.Op {
	case "in", "not_in":
		c.constants, _ = raw.([]any)
		if len(c.constants) == 0 {
			return false
		}
	case "eq", "neq":
		c.constants = []any{raw}
	default:
		if kind != "integer" && kind != "number" {
			return false
		}
		c.constants = []any{raw}
	}
	for i, v := range c.constants {
		switch x := v.(type) {
		case json.Number:
			n, ok := new(big.Rat).SetString(string(x))
			if !ok || !(kind == "number" || kind == "integer" && n.IsInt()) {
				return false
			}
			c.constants[i] = n
		case string:
			if kind != "string" {
				return false
			}
		case bool:
			if kind != "boolean" {
				return false
			}
		case nil:
			if kind != "null" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Prohibition checks the complete revision against the original proposer's
// current roles. A correction never qualifies for automatic approval.
func (a Action) Prohibition(p Principal, roles []string, payload map[string]any) string {
	result := a.Evaluate(p, roles, payload)
	if result.Decision == "reject" || result.Decision == "blocked" {
		return result.RuleID
	}
	return ""
}
