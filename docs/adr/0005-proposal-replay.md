# Match proposal retries against the original request

A reviewer can edit an action before the proposer retries a lost response. Keep the original normalized payload fingerprint immutable for the lifetime of the proposal request ID so a retry returns the existing action without undoing edits. Webhook deduplication uses the action ID and approved revision independently.
