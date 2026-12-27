# Approve an immutable workflow before its outputs exist

A Workflow approval covers the entire dependency graph and fixed inputs in one revision. Each released Step uses a concrete Action revision and the ordinary signed delivery protocol.

## Output references

An invoice number may be unknown at review time, so a Workflow approval binds the fixed inputs and each permitted substitution to its exact producing Step and destination. Keep ordinary Approval specific to a concrete Revision, record how each resolved Revision follows from the Workflow approval, and require authenticated success before using an output or releasing a dependent Step.

## Checkpoints

The reviewed plan includes the stricter of the requested and configured Checkpoint modes. An Approver can add a Checkpoint to a pending plan and remove one added this way. Each change creates a new Workflow revision. Checkpoints requested by the Proposer or configured by the deployment cannot be removed. An `after_resolution` Checkpoint applies only while the Step has bound inputs, so an edit that replaces them all with literals ends it. `always` survives edits. AwaitOK resolves the inputs once and stores the concrete Revision before requesting a decision. A Checkpoint gates delivery of that Revision. Other eligible Steps can proceed. Rejection or expiry stops remaining work because the graph has no semantics for skipping a required dependency. Executors use the same output contract inside and outside Workflows.

## Output requests and shared attachments

Derive optional output paths from reviewed references and include them in the signed producing Action. Keep required outputs unconditional. A successful report seals one immutable file. Each receiving Step acquires its own reference after policy checks. Authorize reads through that Action and retain the bytes until the last reference expires. Start the producer's file window at accepted success. Retain the output manifest until payload purge. Restrict scalar previews in producer History to published fields for that Action and Connection.

## Consequences

The Approver trusts a specified Executor to supply a value. Show that trust explicitly during review and let the deployment restrict the flow between accounts. An unresolved prohibition still prevents approval under [ADR 0004](0004-rule-precedence.md). A delivery acknowledgment alone cannot release work under [ADR 0002](0002-delivery-acknowledgment.md).
