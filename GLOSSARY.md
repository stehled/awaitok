# AwaitOK

AwaitOK lets people review actions proposed on their behalf before an executor may carry them out.

## Language

**Proposer**:
The person on whose behalf an agent submits an **Action**.
_Avoid_: Agent identity

**Approver**:
A person authorized to review and decide on an **Action**.

**Action type**:
A kind of operation defined by a versioned description and the data it accepts.

**Action**:
One proposed operation of a particular **Action type**, retaining its identity across edits.

**Revision**:
An immutable version of an **Action** containing the exact data presented for a decision.
_Avoid_: Schema version

**Approval**:
Permission to carry out one specific **Revision**.

**Executor**:
The recipient responsible for carrying out an approved **Revision** and recognizing repeat deliveries.

**Proposal request ID**:
An optional identifier chosen by the caller to recognize retries of the original proposal by the same **Proposer** for the same **Action type**. It survives later edits to the **Action**.
_Avoid_: Action ID, delivery key

**Approval deadline**:
The last boundary for deciding on an **Action**. All its **Revisions** share the same deadline.

**Delivery acknowledgment**:
Confirmation from the **Executor** that it has accepted responsibility for an approved **Revision**. It does not establish that an external effect has completed.

**Delivered**:
An approved **Revision** has a **Delivery acknowledgment** and no reported outcome.
_Avoid_: Done, completed

**Executed**:
The **Executor** confirmed through an **Execution result** that it carried out the approved **Revision**.
_Avoid_: Delivered

**Action contract**:
The integration author's versioned description of an **Action type** and the data it accepts.

**Approval policy**:
The operator's rules for who may approve an **Action** and when a **Revision** requires manual review, qualifies for automatic **Approval** or must be rejected.

**Blocked action**:
An **Action** that cannot receive **Approval** because a prohibition cannot be evaluated or the applicable **Action contract** or **Approval policy** has changed. Only the former can still be corrected or rejected, so only it waits in the inbox.

**Connection**:
A named authorization to use one **Execution account** for one or more **Action types**. A **Connection** may be personal or shared, and every **Action** selects exactly one.

**Preset**:
A value an operator fixes for one field of an **Action type** on a **Connection**. It is added to each new **Action** before review and withheld from proposers.
_Avoid_: Default, template

**Execution account**:
The account under which an **Executor** performs an approved **Action**. It may belong to a person or organization distinct from the **Proposer** and **Approver**.

**Delivery key**

The HTTP `Idempotency-Key` combines the action ID and revision with a dot. It stays fixed across all attempts to deliver that approved revision.

**Execution ID**

A value assigned by AwaitOK when a Connection uses result reporting. Transport retries keep it. A retry following a confirmed `soft_fail` receives a new ID under the same delivery key.

**Execution result**

An authenticated callback for one execution ID. The executor reports `succeeded`, `hard_fail` or `soft_fail`. An optional message explains the result to reviewers. Only `soft_fail` requests another attempt and requires certainty that no effect occurred.

## Workflows

**Workflow**:
A set of **Steps** proposed together for an initial decision, including which must succeed before others can start.

**Step**:
One planned operation in a **Workflow** with a chosen **Action type**, **Connection** and inputs.

**Output reference**:
An instruction to fill a particular input from a named output of an earlier **Step** in the same **Workflow**.

**Workflow revision**:
An immutable version of a **Workflow** including every **Step**, dependency, fixed value and **Output reference** presented for review.

**Workflow approval**:
Permission to carry out one **Workflow revision** using only the reviewed inputs and substitutions, subject to its **Checkpoints**.

**Checkpoint**:
A required human decision on the final inputs of one **Step** before delivery. Independent branches can continue while the decision is pending.
