package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"context"
	"database/sql"
	"net/url"
)

// A workflow owns a contiguous block of action rows created in one transaction.
// Use the first row as the shared submission position, even when filters match
// a later step. Partial access must never reveal the workflow or its other steps.
const historyRows = scopeSQL + `,
 audited(kind,account) AS (SELECT json_extract(value,'$[0]'),json_extract(value,'$[1]') FROM json_each(?3)),
 visible AS MATERIALIZED (
 SELECT w.id, w.title,w.subject,w.issuer,w.revision,
 CASE WHEN w.status='pending' THEN 'expired' ELSE w.status END AS status,
 (SELECT min(a.rowid) FROM workflow_steps s JOIN actions a ON a.id=s.action_id WHERE s.workflow_id=w.id) AS pos
 FROM workflows w WHERE (w.status<>'pending' OR w.expires<=?1)
 AND NOT EXISTS (SELECT 1 FROM workflow_steps s JOIN actions a ON a.id=s.action_id
 WHERE s.workflow_id=w.id AND (a.type,a.connection_id) NOT IN (SELECT kind,account FROM audited))
 ),
 entries AS (
 SELECT coalesce(w.pos,a.rowid) AS pos,w.id AS flow,a.type AS kind,a.connection_id AS account,
 coalesce(w.status,` + reviewStatus + `) AS status,
 CASE WHEN w.id IS NULL THEN ` + executionState + `
 WHEN w.status='stopped' AND a.delivery_state IN ('queued','retrying') THEN 'stopped'
 WHEN EXISTS(SELECT 1 FROM workflow_bindings b WHERE b.action_id=a.id AND b.error IS NOT NULL) THEN 'invalid_input'
 WHEN a.status='waiting' AND EXISTS(SELECT 1 FROM workflow_checkpoints c WHERE c.action_id=a.id AND c.due IS NOT NULL) THEN 'checkpoint'
 ELSE coalesce(nullif(` + executionState + `,''),a.status) END AS execution
 FROM actions a LEFT JOIN workflow_steps s ON s.action_id=a.id LEFT JOIN visible w ON w.id=s.workflow_id
 WHERE (a.type,a.connection_id) IN (SELECT kind,account FROM allowed)
 AND (w.id IS NOT NULL OR (a.status<>'waiting' AND
 (a.delivery_state IS NOT NULL OR (a.type,a.connection_id) IN (SELECT kind,account FROM audited))))
 ) `

func readHistory(ctx context.Context, tx *sql.Tx, query url.Values, now int64, scope string, audited map[actionConnection]catalog.Action, d *catalog.Deployment) (webui.List, error) {
	var page webui.List
	args := []any{now, scope, scopes(audited)}
	rows, err := tx.QueryContext(ctx, historyRows+`
 SELECT kind,account,status,execution,flow IS NOT NULL,count(*) FROM entries GROUP BY 1,2,3,4,5`, args...)
	if err != nil {
		return page, err
	}
	defer func() { _ = rows.Close() }()
	var groups []webui.Group
	hasFlows := false
	for rows.Next() {
		var g webui.Group
		var flow bool
		if err := rows.Scan(&g.Type, &g.Account, &g.Status, &g.Execution, &flow, &g.Count); err != nil {
			return page, err
		}
		if flow {
			hasFlows = true
			g.Count = 0
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	// Match type, account and execution on a single step. Count each matching
	// workflow once before applying the shared page offset.
	where := " WHERE 1=1"
	for _, f := range []struct{ name, col string }{{"type", "kind"}, {"account", "account"}, {"status", "status"}, {"execution", "execution"}} {
		if value := query.Get(f.name); value != "" {
			where += " AND " + f.col + "=?"
			args = append(args, value)
		}
	}
	count := 0
	if hasFlows {
		if err := tx.QueryRowContext(ctx, historyRows+"SELECT count(DISTINCT flow) FROM entries"+where+" AND flow IS NOT NULL", args...).Scan(&count); err != nil {
			return page, err
		}
	}
	page = webui.NewHistoryList(query, groups, count)
	if page.Total == 0 {
		return page, nil
	}
	args = append(args, webui.PageSize, (page.Page-1)*webui.PageSize)
	selection := "SELECT DISTINCT pos,flow FROM entries"
	if !hasFlows {
		// Avoid sorting the entire action history when there is no grouping.
		selection = "SELECT pos,flow FROM entries"
	}
	items, err := tx.QueryContext(ctx, historyRows+`,
 selected AS (`+selection+where+` ORDER BY pos DESC LIMIT ? OFFSET ?)
 SELECT coalesce(w.id,a.id),coalesce(w.title,''),coalesce(w.revision,a.current_revision),
 coalesce(w.issuer,a.issuer),coalesce(w.subject,a.subject),coalesce(w.status,`+reviewStatus+`),
 a.type,a.connection_id,`+executionState+`,coalesce(s.name,''),a.id,CASE WHEN a.status='waiting' AND c.due IS NOT NULL THEN 'checkpoint' ELSE a.status END,coalesce(b.error,''),
 coalesce((SELECT at FROM audit WHERE action_id=a.id AND event='proposed' LIMIT 1),0)
 FROM selected p LEFT JOIN visible w ON w.id=p.flow
 LEFT JOIN workflow_steps s ON s.workflow_id=w.id
 JOIN actions a ON (a.rowid=p.pos AND p.flow IS NULL) OR a.id=s.action_id
 LEFT JOIN workflow_checkpoints c ON c.action_id=a.id LEFT JOIN workflow_bindings b ON b.action_id=a.id
 ORDER BY p.pos DESC,s.rowid`, args...)
	if err != nil {
		return page, err
	}
	defer func() { _ = items.Close() }()
	for items.Next() {
		var e webui.Entry
		var step webui.HistoryStep
		var problem string
		if err := items.Scan(&e.ID, &e.Title, &e.Revision, &e.Issuer, &e.Proposer, &e.Status, &e.Type, &e.AccountID, &e.Execution, &step.Name, &step.ID, &step.State, &problem, &e.Submitted); err != nil {
			return page, err
		}
		if _, ok := audited[actionConnection{e.Type, e.AccountID}]; ok {
			e.Alias = d.Aliases[e.Issuer][e.Proposer]
		} else {
			e.Issuer, e.Proposer, e.Submitted = "", "", 0
		}
		if step.Name == "" {
			page.Items = append(page.Items, e)
			continue
		}
		if len(page.Items) == 0 || page.Items[len(page.Items)-1].ID != e.ID {
			page.Items = append(page.Items, e)
		}
		parent := &page.Items[len(page.Items)-1]
		step.Type = e.Type
		step.Account = e.AccountID
		step.State = workflowStepState(e.Status, e.Execution, step.State, problem)
		if step.State == "executed" {
			parent.Completed++
		}
		parent.Steps = append(parent.Steps, step)
	}
	return page, items.Err()
}
