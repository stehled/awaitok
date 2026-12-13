# Local Markdown issue tracker

Use one `.scratch/<feature>/` directory per feature. Create it when publishing the first spec or issue.

- Save the spec as `spec.md`.
- Save each ticket separately as `issues/NN-<slug>.md`, starting at `01`.
- Record `Status:` near the top using `triage-labels.md`.
- Append discussion under `## Comments`.
- Fetch tickets by path or by number within the feature.

## Wayfinder

Keep notes, decisions so far, and open questions in `map.md`.
For each child ticket, include its question, a `Type:` of research,
prototype, grilling, or task, and any dependencies as `Blocked by: NN, NN`.

Choose the lowest-numbered open, unclaimed ticket whose dependencies
are all resolved. Save `Status: claimed` before starting work.
Append the result under `## Answer`, set `Status: resolved`, and add
a summary and link under `## Decisions so far` in `map.md`.
