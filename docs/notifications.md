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
and `delivery.delivered`. Only actual state transitions enqueue events.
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

In update mode the selected events create the first message. Later
transitions update that message even when absent from the creation list.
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
