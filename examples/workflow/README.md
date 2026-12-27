# Invoice, email and chat

This local walkthrough runs the [plan](plan.json) through the MCP handler,
browser review handlers, SQLite and a disposable HTTP executor. It uses
synthetic PDF test bytes and sends no external messages.

Run from the repository root with Go 1.27 or newer.

```sh
go run ./cmd/awaitok validate examples/workflow/deployment.json
go test -count=1 -v ./internal/proposal -run '^TestWorkflowInvoice$'
```

The [test](../../internal/proposal/output_files_test.go) replaces the example
destinations with a loopback server and generates temporary signing keys.
It checks three contracts.

1. [Invoice](invoice.create.json) always returns a number. The email binding
   requests `/pdf`, so the executor also uploads a PDF. A second Workflow
   tries to claim that file and is denied.
2. AwaitOK holds [Email](email.send.json) for a checkpoint. The reviewer
   sees the final subject and a PDF preview link. After approval, Email receives the edited subject `Receipt FV-42 ready` and a signed
   manifest. The test fetches the exact PDF using the email delivery's grant.
3. [Chat](chat.send.json) waits through an overdue email result. The test
   confirms the email and resumes the Workflow before accepting the message.

Expect `succeeded` and three `executed` Steps. The Proposer sees the invoice
number. Only authorized reviewers can preview the PDF in History. The test
also shares a single PDF between parallel recipients and expires their
references independently. Run `TestOptionalFileNotRequested` to check that
the same contract works without an upload.

[Deployment](deployment.json) contains example hosts, identity settings,
permissions and pinned contract hashes. Supply your own accounts, keys and
executors before using the [integration guide](../../docs/workflows.md).
