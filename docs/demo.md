# Try AwaitOK

![Proposal, review and delivery](assets/flow.svg)

In an empty directory, download the Compose file and start only the demo.
If you already have a checkout or [downloaded bundle](../QUICKSTART.md),
skip the download and run the second command there.

```sh
curl -fsSLO https://raw.githubusercontent.com/stehled/awaitok/main/compose.yaml
docker compose --profile demo up demo
```

1. Open [Inbox](http://localhost:8081/) using localhost as the hostname.
   Open the pending note, edit its content, save and approve the new revision.
2. Open History. The automatic approval and rejection were created through
   the same MCP handler when the demo started. Inspect the rule and
   delivery result for each note. A delivered note reached the local
   signature-verifying test executor.
3. Click **Create sample proposal** in Inbox to send another MCP request.
   You can also point a local Streamable HTTP client at
   `http://localhost:8080/mcp` and call propose_note_create with
   `{"connection":"local","payload":{"title":"List","content":"Tea"}}`.
4. Stop with Ctrl+C then run `docker compose --profile demo rm -f demo`.
   Data and keys are disposable. No external webhook or identity provider
   is needed.

If ports 8080 or 8081 are busy, free them or use a separate Docker host.
The demo checks the exact Host and browser Origin. Do not expose it through
a public proxy or use real data. The container variant listens on all
container interfaces for Docker port forwarding. Keep it on its dedicated
network with both host bindings restricted to loopback. For a standalone
binary run `awaitok demo` without the container option.
