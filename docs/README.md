# AwaitOK documentation

AwaitOK lets you decide which actions an agent may perform on your behalf.
For example, an agent can propose a team note. You can correct the text
before letting the notes service write it to the shared account.

![Proposal, interactive review and signed execution](assets/flow.svg)

[Try AwaitOK](demo.md) · [Quick setup](../QUICKSTART.md) · [Production](production.md) · [Kubernetes](../examples/kubernetes/README.md) · [Release workflow](https://github.com/stehled/awaitok/actions/workflows/release.yml)

[Technical whitepaper](whitepaper.md) · [Example contract](../examples/config/note.create.json) · [All examples](../examples/README.md)

[Executor SDKs](executor-sdks.md) · [Interactive configuration](operator-cli.md#generate-a-deployment-interactively) · [Playground](operator-cli.md#run-the-executor-playground)

## Pick a starting point

| I want to… | Start here | What to expect |
| --- | --- | --- |
| Run a container | [Compose](docker.md) | Pull, bootstrap, validate and update |
| Use another identity provider | [JWT gateway](gateway.md) | Configure trusted assertions for each listener |
| Check rules and import contracts | [Operator CLI](operator-cli.md) | Offline tests, optional HTTPS discovery and signed audit exports |
| Tune delivery | [Webhook reliability](webhook.md#delivery-limits) | Concurrency, recovery probes, rotation and authenticated results |
| Write conditions | [Rule reference](rules.md) | Operators, type checks, missing fields and precedence |
| Try a proposal offline | [Quickstart](../README.md#try-a-note-offline) | Inspect a policy decision without sending anything |
| Receive my first signed POST | [Webhook lab](publishing-webhooks.md#run-a-local-receiver) | Five checks and one stored note |
| Connect a real service | [Publish an endpoint](publishing-webhooks.md#publish-an-https-endpoint) | A fixed URL, pinned keys and an account binding |
| Set up a team | [Connections](connections.md) | Separate rights to propose, approve, inspect and retry |
| Configure approvals | [Contracts and policy](configuration.md) | Input validation, editable fields, deadlines and rules |
| Add a signature or fixed values | [Presets](presets.md) | Values agents never see, HTML previews and embedded images |
| Approve dependent actions together | [Workflows](workflows.md) | Review dependencies, pass typed outputs and check generated files before delivery |
| Send files | [Attachments](attachments.md) | Upload, review, signed access and verified downloads |
| Get alerts | [Notifications](notifications.md) | Generic HTTP events or one Discord message per action |

## Follow one note

1. **Propose.** The agent discovers `propose_note_create` and chooses an
   authorized Connection. It receives an action ID and a review link.
2. **Review.** Open the link using your interactive login. Check the account,
   destination and actual text. Saving an edit creates a revision. Approve
   that revision separately. Rejecting the proposal ends the flow.
3. **Deliver.** Approval and the queued delivery are saved together. The
   worker signs the approved bytes. The executor verifies them and records
   the note. Only 200 or 201 acknowledges delivery. The optional
   [execution result](webhook.md#execution-results) reports what happened afterward.
4. **Investigate.** History shows the decision, delivery attempts and confirmed execution.
   A timeout can mean the note was written but the reply was lost.
   Reconcile the outcome before submitting a fresh proposal.

## Reference and operations

- [Build the binary and image](../README.md#build-and-test) · [Access, Tunnel and Docker](operations.md)
- [Write an executor](writing-executors.md) · [Signed HTTP protocol](webhook.md)
- [Diagnostics](operations.md#diagnostics) · [Back up and recover](backup.md)
- [Domain terms](../GLOSSARY.md) · [Architecture decisions](adr/)
