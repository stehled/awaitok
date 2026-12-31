# Configure a proposal and review

Use `awaitok init` as a starting point. The embedded
[deployment schema](../pkg/schema/deployment-v1.json)
and [contract schema](../pkg/schema/contract-v1.json)
describe the file formats. Run `awaitok validate deployment.json` before
each restart. It checks files and policy offline. Check actual secrets,
network reachability and provider configuration separately.

## Export embedded schemas

```sh
awaitok schema deployment > deployment.schema.json
awaitok schema contract > contract.schema.json
awaitok schema notification > notification.schema.json
awaitok schema manifest > manifest.schema.json
awaitok schema rule-test > rule-test.schema.json
```

Deployment covers access, roles, actions, Connections, rules and notification
settings. Contract describes each integration file. Notification describes
the outgoing event. Manifest describes [provider discovery](operator-cli.md#import-a-provider-contract).
Rule-test describes [offline policy cases](operator-cli.md#test-a-rule-set).
Go callers can use [schema.Read](../pkg/schema/schema.go).
Use the exported files for editor checks. Run validate for cross-file checks,
contract hashes, field paths and role references. The integration's pinned
inputSchema validates payloads. Runtime contracts, deployment and secrets
remain external. The UI, init templates and schemas ship in the executable.

## Add an action type

1. Write one contract per operation with a positive integer version, dotted
   type, description and inputSchema. See the [note example](../examples/config/note.create.json).
   Use a JSON Schema 2020-12 object with properties and
   `additionalProperties: false` on **every** object. Supported forms include
   required fields, arrays with items, maxItems and uniqueItems, primitive
   types, enum, minimum and maximum, minLength and maxLength, titles,
   descriptions and local `#/$defs/name` references. Formats are date, time,
   date-time, email, uri and uuid. Avoid duplicate keys, remote references and
   keywords outside this list and the annotations below.
2. Review the exact bytes and record the lowercase hex digest from
   `shasum -a 256 note.create.json` in the corresponding action's sha256.
   Even a newline changes the pin. Set contract to a local file name or actions.d/name.json and
   type to the matching operation. Resolve tool name collisions before launch.
3. Choose allowed [Connections](connections.md) and grant each permission
   on both the action and account. Use a single-person role for a private
   account. Separate proposal, approval, history and retry rights. Select
   exact editable JSON Pointers and an approval TTL in seconds. To require
   an extra review step set `"approval":{"require_confirmation":true}`.
4. Set timeout, initial and maximum backoff in seconds and max_attempts
   including attempt one. Only HTTP 200 and 201 acknowledge delivery.
   Other outcomes retry with jitter and the same delivery key. The executor
   must deduplicate even if an earlier response was lost.

To fix a value such as an email signature and hide it from agents, use a
[preset](presets.md) on the Connection.

A contract may also declare an [`outputSchema`](workflows.md#report-outputs-from-an-executor)
for results. These annotations on a field enable optional features.

| Annotation | Effect |
| --- | --- |
| `x-awaitok-file` | The UUID refers to an [attachment](attachments.md#configuration) with the given types and size limit. |
| `x-awaitok-bindable` | A workflow may fill the input from an [earlier step's output](workflows.md#pass-data-between-steps). |
| `x-awaitok-media-type` | The string is [HTML](presets.md#html-and-images). `text/html` is the only value, and only a preset can fill the field. |

## Workflow settings

The [workflow guide](workflows.md) covers the MCP tools and the
[invoice deployment](../examples/workflow/deployment.json) shows all four settings together.

| Setting | Scope | Effect |
| --- | --- | --- |
| `workflow_actions` | Deployment | Enable eligible action types for workflow steps. An empty list disables workflow tools. |
| `workflow_transfers` | Deployment | Allow a particular output field and account to supply a particular input field and account. |
| `published_outputs` | Deployment | Show selected scalar fields in producer History and expose them to the authorized original proposer through MCP. Scope each field to its Action type and Connection. |
| `workflow.checkpoint` | Action | Set the minimum review policy to `none`, `after_resolution` or `always`. |

A step may request a stricter [checkpoint](workflows.md#checkpoints).
Set `after_resolution` on an email action to require review when it uses
a generated subject or attachment. Grant reviewers history and approval
rights on every step and file read access on the receiving account and action.

## Policy and workflow

See [operators and precedence](rules.md). An empty rules array requires manual review. For example, to prohibit a
particular title use this rule in the note action.

```json
{"id":"reserved","decision":"reject","conditions":[{"path":"/title","op":"eq","value":"Reserved"}]}
```

Conditions combine with AND without type coercion. Reject wins over manual,
then approve. An unresolved prohibition blocks approval. Other indeterminate
rules require review. Automatic grants must include role or identity and
apply only at proposal time. Test rules offline with evaluate, replacing
`--role operator` with `--issuer URL --subject ID` to simulate membership.
Only put information safe for proposers in public_message.

Discover tools per user. Call `propose_note_create` with, for example,

```json
{"connection":"local","payload":{"title":"Shopping","content":"Tea"},"request_id":"shopping-01"}
```

Even a single available Connection is required. Retry an uncertain submission
with the same original values. Within a proposer's type and request ID a
different payload or Connection conflicts (MCP tool error with structured
status 409). A matching retry keeps later edits. Without an ID each call is
independent. The proposer can call `get_action` with the returned action_id.

Open review_url or Inbox, inspect the account, destination and raw data,
save edits separately and approve the current revision or reject it.
Self-approval requires the same interactive authorization. Edits preserve
the deadline. Correct missing information on blocked work where allowed.
Such work stays in the Inbox until someone corrects or rejects it.
After configuration drift nothing can be decided, so the action leaves the
Inbox and remains in History as `blocked` until its deadline. Review the
change and submit a fresh proposal with a new ID. Changes to the account also require a new proposal.

Check History for decisions, delivery attempts and execution. After
exhaustion or suspension reconcile the outcome, restore the original binding
and use **Retry delivery** in the action's history if appropriate. The button
requires the retry grant.

## Delivered and executed

History shows the decision and the execution state separately. Filter by
either one, for example decision `approved` with execution `failed`.

| Execution state | Meaning |
| --- | --- |
| `queued`, `retrying` | Approved and waiting for an acknowledgment |
| `delivered` | The webhook returned HTTP 200 or 201. Completion is not confirmed. |
| `executed` | The executor reported `succeeded` for this revision |
| `failed` | The executor reported `hard_fail`. This is final and cannot be retried. |
| `overdue` | Delivered, but no result arrived before the configured timeout |
| `exhausted`, `suspended` | Delivery stopped. An authorized operator can retry it. |
| `unknown` | The content expired before delivery was acknowledged |

Only Connections with [result reporting](#execution-results) can reach
`executed`. Without it `delivered` is the last known state.

## Order displayed fields

By default the review lists payload fields alphabetically and editors in
`edit_paths` order. Set `field_order` on an action to choose the order.

```json
{"field_order": ["/to", "/subject", "/body", "/items", "/items/*/name"]}
```

Entries are JSON Pointers into the pinned contract. Use `*` for every item of
an array. Listed fields come first, the rest follow in the default order.
The setting applies to the review detail, the editor, the comparison with
revision 1 and the choice of inbox preview fields. Raw JSON stays unchanged.
Order affects display only. After a restart it also applies to open proposals
without invalidating them.

## Limit concurrent requests

One MCP listener serves every agent. These optional settings in `access.mcp`
stop one user from taking all of its capacity.

```json
{"max_concurrent_requests": 64, "max_concurrent_requests_per_user": 16}
```

| Setting | Default | Response above the limit |
| --- | --- | --- |
| `max_concurrent_requests` | 64 | HTTP 503 |
| `max_concurrent_requests_per_user` | A quarter of the total, at least 1 | HTTP 429 |

The per-user value cannot exceed the total. Several agents acting for the same
person share that person's limit. Attachments have
[separate transfer limits](attachments.md#configuration).

JSON numbers can have at most 128 characters and an exponent from -400 to 400.
This limit is fixed. AwaitOK rejects larger numbers because comparing them
exactly is expensive.

## Set retention

Add `retention` to the deployment, or to one action to override it. Values are
whole days. An omitted value on an action uses the deployment's setting.

```json
{"retention": {"payload_days": 30, "audit_days": 365, "idempotency_days": 365, "unresolved_delivery_days": 90}}
```

| Setting | Default | Keeps |
| --- | --- | --- |
| `payload_days` | 30 | Payloads after acknowledgment, rejection or expiry |
| `audit_days` | 365 | Each audit event |
| `idempotency_days` | 365 | Request IDs after completion |
| `unresolved_delivery_days` | 90 | Payloads and retry rights after the first exhaustion, suspension or `soft_fail` |

See [what happens on expiry](operations.md#retention-and-recovery). Attachments
have their own [shorter windows](attachments.md#storage-and-retention).

## Try a policy before enabling it

In the [three-account deployment](../examples/config/accounts.json), replace
the empty rules array on note.create with this array. Work on a private
copy alongside the pinned contract. The example grants automation to the
operator on **every Connection they may use for this type**. Use a separate
action type if shared notes must always receive human review.

```json
[
  {
    "id": "reserved-title",
    "decision": "reject",
    "conditions": [{"path": "/title", "op": "eq", "value": "Reserved"}]
  },
  {
    "id": "allow-demo",
    "decision": "approve",
    "role": "operator",
    "conditions": [{"path": "/title", "op": "eq", "value": "Demo"}]
  }
]
```

From the directory containing the modified deployment.json, run

```sh
awaitok validate
for title in Shopping Demo Reserved; do
  printf '{"title":"%s","content":"Synthetic note"}\n' "$title" > sample-note.json
  awaitok evaluate --type note.create --role operator --payload sample-note.json
done
```

| Title | Expected decision | Reason |
| --- | --- | --- |
| Shopping | manual | No matching grant |
| Demo | approve | Simulated operator matches allow-demo |
| Reserved | reject | Explicit prohibition |

The command simulates policy only. A real request still requires permission
to propose and to use the selected Connection. A caller controls the title
and could put any content in a Demo note. Use this rule only in the sandbox.
For general email sending leave rules empty and require manual approval.

## Execution results

To track completion after HTTP receipt, configure a result listener and
[callback authentication](webhook.md#execution-results) on the Connection.
See the [bearer example](../examples/config/results.json). A workflow can
[subscribe to notification events](notifications.md#resume-an-agent-workflow)
for terminal outcomes.

## Attachments

See [attachment configuration](attachments.md#configuration) for the optional Files API,
the `x-awaitok-file` contract annotation and the separate upload and read grants.
