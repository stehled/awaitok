# Notification webhooks v1

Notifications default to off. To enable them, add a named destination to the
deployment. Store its HTTPS URL in a separate secret file. Plain HTTP is
permitted only for loopback IPs in local tests. Redirects are disabled.

```json
{
  "notifications": {
    "team": {
      "provider": "webhook",
      "url_file": "/run/secrets/team-url",
      "mode": "append",
      "types": ["note.create"],
      "events": ["action.pending", "action.blocked", "delivery.exhausted", "delivery.suspended"],
      "max_attempts": 5,
      "timeout_seconds": 5,
      "initial_backoff_seconds": 1,
      "max_backoff_seconds": 60
    }
  }
}
```

Only `provider` and `url_file` are required. Omitting `types` selects all
configured action types across all Connections. The example shows the default
events and retry settings. An explicit event list replaces the defaults.
Also available are `action.approved`, `action.rejected`, `action.expired`
and `delivery.delivered`, plus the optional workflow events described below.
Only actual state transitions enqueue events.
A proposal replay never repeats an event.

The receiver gets an HTTP POST with [JSON v1](../pkg/schema/notification-v1.json).
For the [example body](../testdata/notifications/pending-v1.json) the headers are

```http
Content-Type: application/json
AwaitOK-Version: 1
AwaitOK-Event-ID: c708caa4-ac72-46b2-bb26-ee327039aabf.1
AwaitOK-Sequence: 1
```

Deduplicate by event ID. The sequence starts at one per action and increases
for each transition routed to at least one destination. Filters can cause
gaps and retries may arrive out of order. Return any 2xx to acknowledge.
All other responses and transport failures consume an attempt. Retries use
persisted exponential backoff with 50–100% jitter and honor Retry-After
as a minimum. A changed URL or removed subscription pauses matching queued
work until restored. Each of up to 32 destinations has an independent worker.

The link requires a separate authorized review session. Notifications are
unsigned and confer no approval or execution authority. Use a receiver for
custom formatting. Text templates never change the generic webhook body.

## Resume an agent workflow

Configure a generic webhook on the server. A workflow runner saves the
returned `action_id` alongside its own run ID. It needs no persistent MCP
connection. The agent cannot choose or override the callback destination.

```json
{
  "notifications": {
    "runner": {
      "provider": "webhook",
      "url_file": "/run/secrets/runner-url",
      "types": ["note.create"],
      "connections": ["personal"],
      "proposer": {
        "issuer": "https://your-team.cloudflareaccess.com",
        "subject": "demo"
      },
      "events": [
        "action.approved", "action.rejected", "action.expired",
        "delivery.delivered", "delivery.exhausted", "delivery.suspended",
        "delivery.unknown", "execution.overdue", "execution.soft_fail", "execution.succeeded", "execution.failed"
      ]
    }
  }
}
```

The optional `connections` and `proposer` filters apply to generic webhooks.
All supplied filters must match. AwaitOK checks the original proposer's
issuer and subject and the action's frozen Connection. A delegated identity
may represent several agents. Route individual runs by action ID.
Changing the proposer or Connection filter pauses existing queued events
for that route until the original scope is restored.

| Event | Meaning |
| --- | --- |
| `action.approved` | The approval was recorded. Delivery can still fail. |
| `action.rejected`, `action.expired` | Stop waiting for approval. |
| `delivery.delivered` | The executor acknowledged receipt. |
| `delivery.exhausted`, `delivery.suspended`, `delivery.unknown` | Investigate the outcome before repeating any operation. |
| `execution.overdue` | The configured [result deadline](webhook.md#missing-results) passed. Reconcile before taking action. |
| `execution.soft_fail` | The executor reported no effect. Check the current delivery state for remaining retries. |
| `execution.succeeded`, `execution.failed` | The executor submitted an [authenticated terminal result](webhook.md#execution-results). |

```mermaid
sequenceDiagram
    participant R as Workflow runner
    participant A as AwaitOK
    participant E as Executor
    R->>A: Propose over MCP
    A-->>R: action_id
    R->>R: Save mapping and pause run
    A->>E: Approved webhook
    E-->>A: 201
    E->>A: Authenticated terminal result
    A->>R: Notification with action_id and event
    R-->>A: 204 after durable enqueue
    R->>A: get_action with proposer credentials
    A-->>R: Current authorized state
    R->>R: Resume matching run once
```

Treat an unsigned webhook as a wake-up signal. Protect the endpoint,
persist the event before acknowledging it, and deduplicate by event ID.
Use only a locally known action ID and the original proposer's authenticated
`get_action` response to decide whether to resume. Never follow a supplied
review URL automatically. Recheck status after saving the mapping in case a
fast notification arrived first, and reconcile outstanding runs on recovery
if delivery retries were exhausted. Without result reporting the
last positive signal is receipt. Choose the desired completion point per
executor. AwaitOK cannot restart an inactive model on its own.

## Discord

Create a webhook for a private channel in Discord. Store the complete
webhook URL, including its token, in a file readable only by the service.
Mount it at the path below. AwaitOK reads this file during validation.
Never put the URL in the deployment document or a log.

Merge this entry into the top-level notifications object. To keep the
generic receiver above, place both entries inside the same object.

```json
{
  "notifications": {
    "reviews": {
      "provider": "discord",
      "url_file": "/run/secrets/discord-url",
      "mode": "update",
      "types": ["note.create"],
      "events": ["action.pending", "action.blocked"],
      "templates": {
        "action.pending": "Review {{.Type}} · {{.ReviewURL}}",
        "action.approved": "Approved · {{.ActionID}}",
        "delivery.delivered": "Delivered · {{.ActionID}}"
      }
    }
  }
}
```

In update mode the selected events create the first message. Standard action and delivery transitions update that message even when
absent from the creation list. Include `delivery.unknown`, `execution.overdue`, `execution.soft_fail`, `execution.succeeded`
and `execution.failed` explicitly in `events` for the updates you need.
An immediately approved note does not trigger either creation event above.
Choose append mode for separate posts on subscribed events.

Use only `{{.Event}}`, `{{.ActionID}}`, `{{.Type}}`, `{{.ReviewURL}}`
and `{{.ExpiresAt}}`. Keep the exact spelling and spacing. Account IDs,
proposal data and credentials are unavailable. Review links still require
interactive login. Discord cannot approve an action.

AwaitOK disables mentions and previews. A confirmed deletion stops updates.
Losing the initial response can cause a duplicate message. Notification
failure never changes the approval decision or executor delivery.

## Connect an automation service

Create a POST trigger in your workflow tool, store its private callback
URL in the generic receiver's URL file and configure the trigger to return
a 2xx response. Use [the pending event](../testdata/notifications/pending-v1.json)
as sample data. Deduplicate by AwaitOK-Event-ID before creating a reminder.
For an event arriving after a newer sequence, preserve the newer state.
Keep the callback URL private and restrict network access to the sender.
