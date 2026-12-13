# Separate delegated proposals from human approval

Managed OAuth identifies the person on whose behalf a proposal is made. Even when that person is an approver, accepting the delegated credential for approval would let the agent bypass review. Require a separate Access application and audience for interactive approval and never infer an agent identity from the proposer.

An authorized approver may approve their own proposal through the UI. Requiring two different people would exclude single-user deployments.
