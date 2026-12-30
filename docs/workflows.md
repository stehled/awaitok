# Review several actions together

A Workflow asks one person to review the fixed inputs, dependencies and output references for a set of Steps.
The agent can disconnect after submitting it. AwaitOK sends independent Steps
through its existing delivery workers. A dependent Step waits until every parent
Executor has reported authenticated success.

## Enable workflows

[Back up the database](backup.md) before upgrading. Startup upgrades SQLite to
version 11 even when workflows are disabled. Older binaries cannot open the
upgraded database.

Add a top-level allowlist to a deployment such as [results.json](../examples/config/results.json).

```json
{
  "workflow_actions": ["note.create"]
}
```

Omit the setting or use an empty array to keep the tools disabled. Each listed
Action type must have at least one Connection with a result URL and positive
result timeout. Configure [result reporting](webhook.md#execution-results)
on every selected account, including the last Step. A Step receiving generated attachments needs a file-enabled Connection. Enabling workflows reserves the MCP name
`propose_workflow`. Validate the deployment and restart AwaitOK. Keep the
review gateway configured to forward `/workflows/` under the same authentication
as `/actions/`.

## Submit a plan over MCP

Call `list_action_types` with an empty object to discover eligible Action types,
their input and output schemas, available Connections and permitted transfers. The caller needs proposal and
Connection use rights for every Step. Call `validate_workflow` with the following
arguments to check the plan without saving it.

```json
{
  "title": "Project handoff",
  "steps": [
    {
      "id": "summary",
      "action": "note.create",
      "connection": "personal",
      "payload": {"title": "Project summary", "content": "The migration is complete."}
    },
    {
      "id": "followup",
      "action": "note.create",
      "connection": "personal",
      "depends_on": ["summary"],
      "payload": {"title": "Follow-up", "content": "Review the migration notes on Monday."}
    }
  ]
}
```

Pass the same arguments to `propose_workflow` and optionally add a top-level
`request_id`. Reuse it for retries of that original submission by the same
Proposer. If the Proposer still has access, an identical retry returns the
original Workflow even if a new prohibition would block a fresh submission.
Edits preserve the original fingerprint. A changed request under that key
conflicts. Store the returned `workflow_id` and give the Approver
the `review_url`.

Use 1–32 Steps with unique IDs matching `^[a-z][a-z0-9_]{0,47}$`. Dependencies
refer to other IDs in the same request. Order only controls presentation.
Cycles, repeated dependencies and missing parents fail validation. To join
parallel branches, list both parents in `depends_on`. Values in `payload` are always literal. Use
`bindings` for explicitly permitted outputs from previous Steps. The entire MCP request
must fit in 1 MiB.

[Presets](presets.md) apply to each Step's Connection. `list_action_types` omits
those fields, and a Step that sets or binds one fails validation. AwaitOK fills
them when the plan is saved, so the Approver reviews them with the other inputs.

The original authorized Proposer can read `get_workflow` with `workflow_id`.
The response includes the overall status, revision, deadline and Step states.
To withdraw a pending Workflow, call `withdraw_workflow` with `workflow_id` and
the current integer `revision`. Only one of approval and withdrawal can win.

## Review and recover

The Inbox shows one entry to reviewers with approval rights on every Action
type and Connection. The earliest approval deadline applies. A prohibition
or an indeterminate prohibition blocks submission. Automatic approval rules
cannot skip the manual decision. Edit an allowed field and save a new
Workflow revision before approving it. If any Step requires confirmation,
the whole Workflow requires confirmation.

The execution graph shows the dependencies reviewed for approval. Select a
Step to inspect its inputs. Arrows require confirmed success. Independent
branches can run in parallel and a join waits for every incoming Step.
The graph shows dependencies, not scheduled times. A **Checkpoint** band on top of a
Step marks where the Workflow pauses for another review.

### Checkpoints

To require a second review of generated content, set this policy on the
receiving Action in the deployment.

```json
{"workflow": {"checkpoint": "after_resolution"}}
```

| Mode | When AwaitOK asks for review |
| --- | --- |
| `none` (default) | Initial Workflow approval suffices. |
| `after_resolution` | Before sending a Step with bound inputs, including files. |
| `always` | Before sending any Step of this type, including a root with literal inputs. |

A proposer can set `"checkpoint": "always"` or `"checkpoint": "after_resolution"`
on a Step. AwaitOK uses the stricter policy and includes it in the reviewed
plan. `list_action_types` reports the deployment minimum alongside the input
and output schemas. `get_workflow` reports each effective mode and, while
awaiting review, status `checkpoint` and `checkpoint_deadline`.

While a Workflow is pending, an Approver can select **Add checkpoint** on the
divider above a dependent Step that would otherwise be sent without a second review. This sets
its mode to `always`. The control is absent on Steps without dependencies because
they start as soon as the plan is approved. To restore the previous mode,
open the checkpoint's menu and select **Remove checkpoint**. Each change saves a new Workflow
revision to review and approve. Only Approvers who could release the checkpoint
can add one: they need history rights on every Step, and `read_files` if the
Step has attachments.

Approvers cannot remove a checkpoint set by the deployment or requested by the
Proposer. `after_resolution` applies only while the Step has bound inputs. If an
Approver replaces the last one with literal text, the initial Workflow approval
covers the final content and no second review follows. Use `always` to require one
regardless of edits.

After the dependencies succeed, AwaitOK resolves and validates the inputs
once. The Inbox links to the final payload, attachment manifest and SHA-256
of the exact revision. Reviewers need history and approval rights on every
Step. Checkpoints with attachments also require `read_files` for approval. Independent branches continue.
Approval queues that revision, with the usual retry rules. Executors receive
the same webhook and report the same contract outputs as for standalone Actions.

The receiving Action's `approval_ttl_seconds` starts when the checkpoint opens
and keeps running during a pause. Rejection or expiry stops remaining work
across the Workflow. Already dispatched work can finish.

### History and recovery

History lists Actions and Workflows together, newest submissions first.
Reviewers with history rights on every Step can expand one Workflow entry
to see progress and open individual Step histories. Other reviewers see
only the individual Actions their grants permit. Type, account and execution
filters must match the same Step. The status filter uses the overall Workflow
state or the decision on a standalone Action. The
existing per-action notifications and audit export cover individual actions.
Workflow decisions are recorded in SQLite and visible in the Workflow view.

- HTTP 200 or 201 means delivered. Executors reporting early must retry a
  result rejected with 409 after the delivery acknowledgment is recorded.
- A confirmed `soft_fail` uses the ordinary bounded retry budget. Transport
  retries keep the Execution ID. Successful ancestors never run again.
- An overdue result, failed execution, exhausted delivery or changed binding
  pauses new dispatches. Already claimed work can finish. A late success
  clears the overdue Step. Reviewers with history and approval rights on all
  Steps can resume once all blockers clear and the original grants still hold.
- Stop suppresses future dispatches and retries. It cannot reverse prior effects.
  An Executor can still upload files and report the outcome of an already
  delivered Step while its result authorization remains valid. Recording
  that outcome leaves the Workflow stopped.
  Individual Step retries are disabled. For permanent failure or an uncertain
  outcome, reconcile with the Executor before proposing any remaining work.
- Removing a required grant or binding at restart stops invalid pending plans
  and pauses active ones. Restore the reviewed configuration before resuming.
  Suspended deliveries may require stopping and reconciliation.

The first payload purge clears the Workflow title and pauses active work.
The shortest unresolved retention window bounds a pause from its first
occurrence. After the Workflow ends, the shortest applicable replay and
audit windows govern its request ID and decision history.

## Exercise the full path locally

Run from the checkout with Go 1.27 or newer.

```sh
go test -count=1 -v ./internal/proposal -run '^TestWorkflow'
```

The execution test uses a disposable SQLite database, an HTTP test receiver,
signed webhook deliveries and authenticated results. It exercises a four-Step
join, restarts, duplicate reports and a late result without external accounts.

## Pass data between Steps

See the [invoice example](../examples/workflow/README.md). Two separate permissions
control where results go. Both default to an empty list.

| Deployment setting | Grants |
| --- | --- |
| `workflow_transfers` | One source Action type, Connection and output path may supply one destination Action type, Connection and input path. |
| `published_outputs` | History readers may see selected scalar fields for the producing Action and Connection. The original Proposer may also see them in `get_action.output` and `get_workflow.steps[].output` while authorized. |

Both settings use exact top-level paths such as `/number`. Field names containing
`/` or `~` cannot be bound. Use direct property definitions with explicit types.
The source contract declares a closed object in `outputSchema`. Required
outputs must be returned on every success. A transfer can also request an
[optional output](#outputs-on-demand). Only required scalar fields can appear
in `published_outputs`. The receiving contract marks its input property
`"x-awaitok-bindable": true`. Update contract hashes after editing them.

For instance, allow this route in the deployment's `workflow_transfers` array.

```json
{
  "from": {"action":"invoice.create","connection":"billing","path":"/number"},
  "to": {"action":"email.send","connection":"office","path":"/subject"}
}
```

The email Step lists `invoice` in `depends_on`, omits `subject` from its literal
payload and sets the following `bindings` object.

```json
{
  "/subject": {"concat":["Invoice ",{"step":"invoice","path":"/number"}]}
}
```

In **Edit step**, place the cursor in the subject or message and choose
**Insert variable**. Only string outputs from direct dependencies with an
explicit transfer to that editable field appear. Select a variable to see
its Step, Connection, path and type. Choose **Move** and click the new
position, or **Remove** to delete it. Removing the last variable leaves
plain text. Typed or pasted placeholder syntax always stays literal.

Saving creates a pending Workflow revision. The server checks the current
`edit_paths` and `workflow_transfers` before storing any references. Without
JavaScript the form still supports editing literal text around existing
references. File references remain fixed.

A direct reference such as `{"step":"invoice","path":"/number"}` preserves
the scalar type. Integer outputs can also fill numeric fields. A `concat`
contains at most 64 string literals and string references with at least one
reference. AwaitOK treats the resulting text as data. Each Step can bind
up to 32 inputs. File inputs use an ordered array of references. Multiple Steps
can use the same generated file. Each Step can reference it once and needs
its own permitted transfer. A Workflow cannot include literal file IDs in
attachment fields. Use an ordinary Action for existing uploads.

The UI shows the field, producing Step, Connection and output path before
approval. After all dependencies succeed, AwaitOK validates the full payload
and checks prohibitions before creating a concrete Revision. A failed
substitution pauses the Workflow with `invalid_input`. Check the approved
values and the Executor result, then reconcile before a fresh proposal.
The upstream success remains recorded.

Keep recipients, amounts and account identifiers fixed unless a deployment
explicitly trusts the producing Executor to determine them. A rejection rule
cannot depend on a dynamic input. Granting a transfer also makes the resolved
value available under the destination's history and retention rules. Publishing
a field can expose retained values from existing matching Actions. Review the
scope before enabling either permission. File IDs cannot be published over MCP.

### Outputs on demand

The [invoice contract](../examples/workflow/invoice.create.json) requires
`number` and declares `pdf` as optional. Creating an invoice alone or using
only its number requires no PDF. When an email references the PDF, the signed
invoice webhook contains `"requested_outputs": ["/pdf"]`. The producer sees
the requested paths without any workflow or recipient identifiers.

AwaitOK derives these paths from the reviewed references. Editing a reference
can change the producer's revision before approval. The list is sorted,
deduplicated and omitted when empty. Retries reuse it. Every requested output
must be present on success. A missing value or an unsolicited optional file
reservation returns HTTP 400. Required files remain mandatory for old contracts.
To adopt this behavior, update the executor, remove the file from `required`
and update the contract pin before submitting a new plan.

## Report outputs from an executor

A contract with `outputSchema` requires an `output` object on every successful
execution report, including standalone Actions. Upgrade the receiver and
Executor together. Preserve the completed result locally before reporting it.
Failures cannot include outputs. Contracts without this schema continue to
use the [original callback format](webhook.md#execution-results).

Send the following object as the bearer request body or the signed
`awaitok.result.v1` payload. Send it on the configured result URL after
delivery acknowledgment. The entire request must fit in 16 KiB.

```json
{"outcome":"succeeded","output":{"number":"FV-42","pdf":"760dc451-10bd-4590-b1a0-3fcf38543212"}}
```

The example UUID must be replaced with a file reserved for this exact
execution and output path. The [executor SDKs](executor-sdks.md) send this with
`ReportOutput`. The initial accepted report returns 201,
an identical replay returns 200 and a different valid output returns 409.
Correct invalid output and report the same execution again without repeating
the external operation. Values are removed with the producing payload.

### Upload a generated file

The [executor SDKs](executor-sdks.md#report-results-and-transfer-files) handle callbacks, uploads and verified downloads.

1. Enable the [Files API](attachments.md) and declare the output as a
   top-level UUID string with an `x-awaitok-file` policy. On the destination,
   mark an array bindable and put the file policy on its items. Configure the
   destination Connection's file limits.
2. Use the same authenticated result endpoint and Execution ID to send this
   reservation object before reporting success.

   ```json
   {"upload":{"path":"/pdf","filename":"invoice.pdf","content_type":"application/pdf","size":12345}}
   ```

3. A 201 response includes `file_id`, `status` and, for a pending upload,
   `upload.url`, `upload.token`, `upload.method` and `upload.expires_at`.
   Check the returned origin against the configured Files origin. Disable
   redirects. PUT exactly the declared bytes with the upload bearer token,
   declared content type, content length and `If-None-Match: *`. Expect 201.
   Repeating the reservation with identical metadata rotates a pending
   token or returns the ready file ID. Keep credentials out of logs.
4. Include the ready ID in the success report. AwaitOK checks ownership
   and seals the digest. When the receiving Step becomes eligible, AwaitOK
   checks both file policies and produces a signed attachment manifest.
   The receiving Executor uses its own [download grant](attachments.md).

Before a successful report, the upload is subject to the unattached file
lifetime. The producer's file retention starts when the success report is accepted.
Payload expiry remains the upper bound. Each
receiving Step acquires a reference when its inputs resolve. Allow enough
delivered file retention for any other dependencies to finish before then.
Once linked, each Action follows its own retention and download grants.
AwaitOK stores the bytes once and removes them after the last reference expires.

To preview the PDF on the producer's History page, enable Files on its
Connection and grant `history` and `read_files` on both that Action type and
Connection. After the file expires, authorized readers can still inspect the
manifest and SHA-256 until payload purge. A recipient's grants do not authorize
access through the producer. Only scalar fields listed in `published_outputs`
for the producer appear in its History output section. Publishing also exposes
those fields to the authorized original proposer through MCP.
The original proposer receives no file ID or download token through MCP.

Generated documents are unseen at initial approval. Configure a
[checkpoint](#checkpoints) on the receiving Action to inspect the generated
document before delivery. Only allow trusted producer and destination pairs.
