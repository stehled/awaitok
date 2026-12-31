# Production deployment

![Approval and delivery boundaries](assets/flow.svg)

Start with [quick setup](../QUICKSTART.md) or [install from GHCR](docker.md#install-from-ghcr).
Only use a trusted image. Prefer a pinned release tag, sha tag or digest, a single replica, local persistent
storage and a backup location outside the container.

## Before accepting proposals

1. Configure [Cloudflare](operations.md#establish-the-trust-boundaries)
   or a [JWT gateway](gateway.md). Give the proxy access to loopback via
   `network_mode: "service:awaitok"` in Compose or a sidecar in the same Pod.
   Keep the management listener off public routes. Verify TLS and MFA.
2. Route the agent hostname to 127.0.0.1:8080 and the review hostname to
   127.0.0.1:8081. Preserve Host, Origin and the signed assertion. Use
   `https://mcp.example.org/mcp`. The path /mcp/ redirects to /mcp with
   HTTP 308. Verify an MCP token is rejected at the review host.
3. Review [rules](rules.md), [permissions](connections.md) and
   [executor verification](publishing-webhooks.md). Test against a sandbox
   executor. Protect the private signing key and back up deduplication data.
4. Run doctor and validate again. Confirm expected tools, one approved test
   delivery and the durable receipt. Health checks alone cannot verify login,
   authorization or the executor.

## Optional executor routes

Ordinary webhook delivery needs outbound access only. If enabled, route
[uploads and downloads](attachments.md#configuration) to the Files API
and `POST /v1/results/{connection}` to the configured
[results listener](webhook.md#execution-results). Use separate HTTPS hosts,
preserve Host and authentication headers, disable token logging and keep
these endpoints separate from interactive login. Test a valid callback and
a rejected request without credentials before enabling the Connection.

## Monitor outstanding executions

For Connections that report results, configure a [result timeout](webhook.md#missing-results).
Alert on `awaitok_executions_overdue > 0` and filter History by
execution state `overdue`.
History shows revisions, decisions, delivery attempts and reported outcomes
in chronological order. Confirm the executor state before deciding how to
recover. The alert itself never authorizes another execution.

## Management

Optional top-level settings in deployment.json default to

```json
{"management":{"listen":"127.0.0.1:8082","metrics":false}}
```

| GET | HTTP 200 | Failure |
| --- | --- | --- |
| /health/startup | Initialization including migrations completed | Connection unavailable during initialization |
| /health/live | HTTP process responds | Connection unavailable if stopped |
| /health/ready or /health | SQLite outbox readable and service accepting work | 503 on drain or failed check |
| /metrics | Prometheus gauges and counters when enabled | 404 by default |

Probes are unauthenticated. Restrict network access. No external dependency
is polled. Retained action and delivery counts are gauges and can fall after
purges. These samples use the `awaitok_` prefix. For files see
[attachment metrics and alert examples](attachments.md#attachment-metrics).

| Suffix | Meaning |
| --- | --- |
| `actions_pending`, `actions_approved`, `actions_rejected` | Retained actions by decision |
| `webhook_attempts`, `webhook_failures` | Retained delivery attempts and those without a 200 or 201 |
| `outbox_pending` | Approved revisions waiting for delivery or a retry |
| `outbox_oldest_age_seconds` | Age of the oldest waiting revision, measured from its approval |
| `executions_overdue` | Executions past their [result deadline](webhook.md#missing-results) |

Use `docker compose exec -T awaitok /awaitok healthcheck /install/config/deployment.json`
for a custom bind address. See [Kubernetes](../examples/kubernetes/README.md)
for Pod IP probes. SIGTERM marks readiness unavailable and stops new work.
Allow at least 30 seconds for the bounded drain and database close.

## Upgrade and rollback

1. Back up the configuration including [preset](presets.md) files, secrets and [database and attachments](backup.md).
   `docker compose exec -T awaitok /awaitok backup --output /backups/before-upgrade.db`
   requires an unused filename.
2. Review release notes and compare Compose files. Change AWAITOK_IMAGE
   in .env to the new [published tag](docker.md#image-tags), or keep `dev` to
   follow `main`. Run `docker compose pull`. For offline upgrades
   load the new archive separately and set its exact local image tag.
3. Run validate with the new image, then
   `docker compose up -d --wait`. Recreate any sidecar
   sharing the old namespace. Review logs, probes and delivery history.
4. An older image rejects configuration it does not know, such as `presets`
   or `max_concurrent_requests`.
   On failure stop the service. Restore the matching configuration and
   pre-upgrade snapshot in a clean data directory, pin the previous image
   and reconcile executor receipts before resuming. Do not assume database
   downgrades or safe replay of external effects.
