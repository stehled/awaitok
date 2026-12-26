# Review several actions together

A Workflow asks one person to review the fixed inputs, dependencies and output references for a set of Steps.
The agent can disconnect after submitting it. AwaitOK sends independent Steps
through its existing delivery workers. A dependent Step waits until every parent
Executor has reported authenticated success.

## Enable workflows

[Back up the database](backup.md) before upgrading. Startup upgrades SQLite to
version 10 even when workflows are disabled. Older binaries cannot open the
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

History shows the Workflow to reviewers with history rights on all Steps.
Follow each Step link to inspect its delivery attempts and outcome. The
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
| `published_outputs` | The original Proposer may see a selected scalar field in `get_action.output` and `get_workflow.steps[].output` while authorized. |

Both settings use exact top-level paths such as `/number`. Field names containing
`/` or `~` cannot be bound. Use direct property definitions with explicit types.
The source contract declares a closed object in `outputSchema` and marks the
source property required. The receiving contract marks its input property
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

If the destination Action lists `/subject` in `edit_paths`, **Edit step**
lets a reviewer change the text around the invoice number. For example,
change the prefix to `Receipt ` and add a suffix such as ` is ready`.
Saving creates a pending Workflow revision. The source Step, output path
and order of references stay fixed. Only `concat` allows text edits.

A direct reference such as `{"step":"invoice","path":"/number"}` preserves
the scalar type. Integer outputs can also fill numeric fields. A `concat`
contains at most 64 string literals and string references with at least one
reference. AwaitOK treats the resulting text as data. Each Step can bind
up to 32 inputs. File inputs use an ordered array of references. Each generated
file has a single consumer. A Workflow cannot include literal file IDs in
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
execution and output path. The Go helpers are `Envelope.NewBearerOutputRequest`
and `Signer.NewOutputRequest`. The initial accepted report returns 201,
an identical replay returns 200 and a different valid output returns 409.
Correct invalid output and report the same execution again without repeating
the external operation. Values are removed with the producing payload.

### Upload a generated file

1. Enable the [Files API](attachments.md) and declare the output as a required
   top-level UUID string with an `x-awaitok-file` policy. On the destination,
   mark an array bindable and put the file policy on its items. Configure the
   destination Connection's file limits.
2. Use the same authenticated result endpoint and Execution ID to send this
   reservation object before reporting success. Go provides
   `Envelope.NewBearerUploadRequest` and `Signer.NewUploadRequest`.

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
   Unattached files expire under the Files settings, even while a join
   waits. Set that lifetime to cover expected delays.

Generated documents are unseen at approval. Only enable a transfer if the
reviewer can trust that exact producer and destination. If a person must
read the generated document, create a separate review with the actual file.
