# Fill operator values before review

Some payload fields belong to the account rather than the proposal, such as an email signature. A Connection can hold a Preset for them. AwaitOK fills it when a proposal is created, so the Approval, revision hash and signed webhook cover the exact value. The Executor receives no unreviewed additions and needs no extra round trip.

## Hidden from proposers

One tool serves all Connections of an Action type. A Preset on any of them removes the field from the published schema for all, and a proposal that names it fails like any unknown field. Reviewers see which fields were added, collapsed by default, because an Approval must not hide content.

## Markup only from the operator

HTML in proposed content could disguise a link or hide text from an Approver. A field marked as HTML therefore accepts only a Preset. Startup rejects markup outside a static subset instead of cleaning it, since a silent change would differ from the operator's file. Images are embedded so they are covered by the hash and cannot change later. The Executor still escapes proposed text, because only it knows the output format.

## Rejected alternatives

An Executor could add the value on its own, but the Approver would not see what is sent. It could also be called after each proposal to complete the payload. That adds a state, timeouts and a dependency on a running Executor for a constant. Such a callback would suit data that differs per proposal and would have to create a Revision before the decision.

## Consequences

Each Revision stores its own copy of the value. A changed value affects only new proposals. Adding or removing a preset field changes the configuration fingerprint and blocks open ones.
