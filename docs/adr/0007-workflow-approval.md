# Approve an immutable workflow before its outputs exist

A Workflow approval covers the entire dependency graph and fixed inputs in one revision. Each released Step uses a concrete Action revision and the ordinary signed delivery protocol.

## Output references

An invoice number may be unknown at review time, so a Workflow approval binds the fixed inputs and each permitted substitution to its exact producing Step and destination. Keep ordinary Approval specific to a concrete Revision, record how each resolved Revision follows from the Workflow approval, and require authenticated success before using an output or releasing a dependent Step.

## Consequences

The Approver trusts a specified Executor to supply a value. Show that trust explicitly during review and let the deployment restrict the flow between accounts. An unresolved prohibition still prevents approval under [ADR 0004](0004-rule-precedence.md). A delivery acknowledgment alone cannot release work under [ADR 0002](0002-delivery-acknowledgment.md).
