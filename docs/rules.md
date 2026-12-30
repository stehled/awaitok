# Rule evaluation

Run [declarative policy tests](operator-cli.md#test-a-rule-set) before changing rules.

Each action has its own rules array. The server checks permission on the
action and Connection and validates the payload before evaluating rules.
A condition contains path, op and value. The left operand is the payload
field at path. The right operand is the JSON constant in value.

| op | Comparison | Example value |
| --- | --- | --- |
| eq | Scalar equals value | `"Tea"` |
| neq | Scalar differs from value | `false` |
| gt | Number greater than value | `10` |
| gte | Number greater than or equal to value | `10` |
| lt | Number less than value | `0.5` |
| lte | Number less than or equal to value | `100` |
| in | Scalar equals any member of a nonempty list | `["Tea","Coffee"]` |
| not_in | Scalar differs from every member of a nonempty list | `[1,2]` |

Use JSON Pointer relative to the payload, e.g. `/lines/0/amount`.
Escape ~ as ~0 and / as ~1. Use fixed zero-based indexes. Wildcards,
unknown paths, untyped fields and incompatible constants fail validation.
Equality supports string, boolean, null and numeric fields of the declared
type. Strings are case sensitive. Numeric comparisons use exact rational
values. An integer accepts 1.0 but rejects 1.5 and "1". Each list member
must match the field type. Arrays and objects cannot be compared directly.

## Precedence and missing fields

Role, identity and all conditions in one rule combine with AND. Any false
test yields no_match. Otherwise a missing optional field or absent array
element makes the rule indeterminate, even for neq and not_in. Missing
required fields fail payload validation. All rules are evaluated.

| Priority (highest first) | Trigger | Result |
| --- | --- | --- |
| 1 | Matching reject | reject |
| 2 | Indeterminate reject | blocked, approval prohibited |
| 3 | Matching manual or another indeterminate rule | manual |
| 4 | Matching approve with explicit role or identity | approve |
| Default | No applicable rule | manual |

The first rule at equal priority supplies the recorded rule ID. Only reject
can specify public_message. An edit always requires another manual review.
Prohibitions are checked against the revised payload and original proposer's
current roles. An action blocked by an
indeterminate reject waits in the Inbox for a correction or rejection. Treat agent-controlled fields as untrusted. Keep unrestricted
email actions manual.

A proposal containing [attachments](attachments.md) requires manual review even
when an approve rule matches. Reject and blocked outcomes keep their precedence.

## Example

Set rules on note.create to the following array.

```json
[
  {"id":"reserve","decision":"reject","conditions":[{"path":"/title","op":"eq","value":"Reserved"}]},
  {"id":"review","decision":"manual","conditions":[{"path":"/title","op":"in","value":["Reserved","Shopping"]}]}
]
```

```sh
awaitok validate deployment.json
printf '%s\n' '{"title":"Reserved","content":"Tea"}' > note.json
awaitok evaluate --type note.create --role operator --payload note.json
```

Conditions can also test a field filled by a [preset](presets.md). Leave that
field out of the simulated payload and select the account with `--connection`.

Both rules match. The result is reject with rule ID reserve regardless of
array order. Shopping selects review. Other titles fall back to manual.
