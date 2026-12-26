package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Bind the allowed pairs together. Independent IN lists would authorize
// unintended combinations. A JSON parameter avoids SQLite's variable limit.
func scopes(grants map[actionConnection]catalog.Action) string {
	pairs := make([][2]string, 0, len(grants))
	for key := range grants {
		pairs = append(pairs, [2]string{key.actionType, key.connectionID})
	}
	slices.SortFunc(pairs, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	data, _ := json.Marshal(pairs)
	return string(data)
}

// Acknowledgment alone means delivered. Only a confirmed success from the
// executor means executed.
const executionState = `CASE WHEN a.delivery_state='delivered' THEN coalesce(
 (SELECT CASE x.outcome WHEN 'succeeded' THEN 'executed' ELSE 'failed' END FROM execution_results x
 WHERE x.action_id=a.id AND x.revision=a.current_revision),
 (SELECT 'overdue' FROM execution_rounds x JOIN result_deadlines t USING(execution_id)
 WHERE x.action_id=a.id AND x.revision=a.current_revision AND x.outcome IS NULL AND t.alerted=1),
 'delivered') ELSE coalesce(a.delivery_state,'') END`

// Configuration drift leaves nothing to decide. A blocked prohibition can
// still be corrected or rejected, so only that kind stays in the inbox.
const decidable = `(a.status='pending' OR a.status='blocked' AND a.current_revision=1 AND EXISTS(
 SELECT 1 FROM policy_results p WHERE p.action_id=a.id AND p.outcome='blocked' AND p.stale=0))`

const scopeSQL = `WITH allowed(kind,account) AS (
 SELECT json_extract(value,'$[0]'),json_extract(value,'$[1]') FROM json_each(?2)
) `

// Include the earliest live deadline so expiry changes the fingerprint even
// between sweeps. One indexed lookup per authorized pair, independent of page size.
func inboxVersion(ctx context.Context, tx *sql.Tx, now int64, scope string) (string, error) {
	var version string
	err := tx.QueryRowContext(ctx, scopeSQL+`
 SELECT json_group_array(json_array(kind,account,coalesce(v.generation,0),
 (SELECT min(a.expires_at) FROM actions a WHERE a.type=kind AND a.connection_id=account
  AND a.status IN ('pending','blocked') AND a.expires_at>?1)) ORDER BY kind,account)
 FROM allowed LEFT JOIN inbox_versions v ON v.type=kind AND v.connection_id=account`, now, scope).Scan(&version)
	return digest([]byte(version)), err
}

// The audited subset may list actions that never reached delivery.
func (s *Store) renderList(w http.ResponseWriter, r *http.Request, pages *webui.Renderer, name string, grants, audited map[actionConnection]catalog.Action, d *catalog.Deployment) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()
	now, scope := reviewNow().UnixMilli(), scopes(grants)
	n, _ := strconv.ParseInt(r.URL.Query().Get("workflows"), 10, 32)
	flowPage := max(1, int(n))
	flows, total, err := workflowList(ctx, tx, name == webui.InboxPage, scopes(audited), now, (flowPage-1)*webui.PageSize)
	if err != nil {
		http.Error(w, "workflows unavailable", 500)
		return
	}
	var version string
	if name == webui.InboxPage {
		version, err = inboxVersion(ctx, tx, now, scope)
		if err != nil {
			http.Error(w, "inbox unavailable", http.StatusInternalServerError)
			return
		}
		if len(flows) > 0 {
			raw, _ := json.Marshal([]any{total, flows})
			version = digest(append([]byte(version), raw...))
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("AwaitOK-Inbox-Version", version)
		if r.Method == http.MethodHead {
			return
		}
	}
	// Compute counts and read the selected page from the same SQLite snapshot.
	page, err := readList(ctx, tx, r, name, scope, now, grants, audited, d)
	if err != nil {
		http.Error(w, "list unavailable", http.StatusInternalServerError)
		return
	}
	if err := tx.Rollback(); err != nil {
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	for i, flow := range flows {
		flows[i].Alias = d.Aliases[flow.Issuer][flow.Proposer]
	}
	page.Workflows = flows
	page.WorkflowTotal = total
	if flowPage > 1 {
		page.WorkflowPrevious = r.URL.Path + "?workflows=" + strconv.Itoa(flowPage-1)
	}
	if total > flowPage*webui.PageSize {
		page.WorkflowNext = r.URL.Path + "?workflows=" + strconv.Itoa(flowPage+1)
	}
	page.Demo = d.Access.Demo
	page.Fingerprint = version
	pages.Render(w, name, page)
}

func readList(ctx context.Context, tx *sql.Tx, r *http.Request, name, scope string, now int64, grants, audited map[actionConnection]catalog.Action, d *catalog.Deployment) (webui.List, error) {
	var page webui.List
	status, execution, order := reviewStatus, executionState, "a.rowid DESC"
	from := " FROM actions a"
	where := " WHERE a.status<>'waiting' AND (a.type,a.connection_id) IN (SELECT kind,account FROM allowed)"
	args := []any{now, scope}
	if name == webui.InboxPage {
		status, execution = "a.status", "''"
		order = "a.expires_at,a.id"
		where += " AND a.status IN ('pending','blocked') AND a.expires_at>?1 AND " + decidable
	} else if len(audited) < len(grants) {
		where += " AND (a.delivery_state IS NOT NULL OR (a.type,a.connection_id) IN (SELECT json_extract(value,'$[0]'),json_extract(value,'$[1]') FROM json_each(?3)))"
		args = append(args, scopes(audited))
	}
	// Group by indexed stored state. Split pending/blocked counts by deadline
	// without sorting the entire history by an evaluated CASE expression.
	groupStatus, expired := status, "0"
	if name == webui.HistoryPage {
		groupStatus = "a.status"
		expired = "sum(a.status IN ('pending','blocked') AND a.expires_at<=?1)"
	}
	rows, err := tx.QueryContext(ctx, scopeSQL+"SELECT a.type,a.connection_id,"+groupStatus+","+execution+",count(*),"+expired+from+where+" GROUP BY 1,2,3,4", args...)
	if err != nil {
		return page, err
	}
	defer func() { _ = rows.Close() }()
	var groups []webui.Group
	for rows.Next() {
		var g webui.Group
		var past int
		if err := rows.Scan(&g.Type, &g.Account, &g.Status, &g.Execution, &g.Count, &past); err != nil {
			return page, err
		}
		if past > 0 {
			groups = append(groups, webui.Group{Type: g.Type, Account: g.Account, Status: "expired", Execution: g.Execution, Count: past})
			g.Count -= past
		}
		if g.Count > 0 {
			groups = append(groups, g)
		}
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	page = webui.NewList(r.URL.Path, r.URL.Query(), groups)
	if page.Total == 0 {
		return page, nil
	}
	columns := map[string]string{"type": "a.type", "account": "a.connection_id", "status": status, "execution": execution}
	for _, f := range page.Filters {
		if f.Value != "" {
			where += " AND " + columns[f.Name] + "=?"
			args = append(args, f.Value)
		}
	}
	args = append(args, webui.PageSize, (page.Page-1)*webui.PageSize)
	// Scan newest first for history. Avoid sorting all rows
	// by rowid before applying LIMIT.
	if name != webui.InboxPage {
		from = " FROM actions a NOT INDEXED"
	}
	query := scopeSQL + "SELECT a.id,a.type,a.connection_id," + status + "," + execution + " AS execution,a.current_revision,a.expires_at,a.issuer,a.subject" + from + where + " ORDER BY " + order + " LIMIT ? OFFSET ?"
	// Fetch payloads only for the authorized inbox page, in the same snapshot.
	if name == webui.InboxPage {
		query = "SELECT p.*,r.envelope FROM (" + query + ") p LEFT JOIN revisions r ON r.action_id=p.id AND r.revision=p.current_revision ORDER BY p.expires_at,p.id"
	}
	entries, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer func() { _ = entries.Close() }()
	for entries.Next() {
		var e webui.Entry
		var envelope []byte
		dest := []any{&e.ID, &e.Type, &e.AccountID, &e.Status, &e.Execution, &e.Revision, &e.Expires, &e.Issuer, &e.Proposer}
		if name == webui.InboxPage {
			dest = append(dest, &envelope)
		}
		if err := entries.Scan(dest...); err != nil {
			return page, err
		}
		key := actionConnection{e.Type, e.AccountID}
		if _, canAudit := audited[key]; name == webui.InboxPage || canAudit {
			e.Alias = d.Aliases[e.Issuer][e.Proposer]
		} else {
			e.Issuer, e.Proposer = "", ""
		}
		if name == webui.InboxPage {
			inboxPreview(&e, grants[key], envelope)
		}
		page.Items = append(page.Items, e)
	}
	return page, entries.Err()
}

// Use declared fields of the stored revision. Never trust a separate summary.
func inboxPreview(e *webui.Entry, a catalog.Action, envelope []byte) {
	var v struct {
		Contract string                     `json:"contract_sha256"`
		Payload  map[string]json.RawMessage `json:"payload"`
	}
	if a.Validator == nil || json.Unmarshal(envelope, &v) != nil || v.Contract != a.SHA256 || v.Payload == nil {
		return
	}
	e.Title = a.Validator.Title
	if e.Title == "" {
		e.Title = a.Definition.Description
	}
	for _, path := range webui.SortPaths([]string{"/to", "/subject", "/title", "/body", "/message", "/content"}, a.FieldOrder) {
		key := path[1:]
		raw, ok := v.Payload[key]
		if !ok {
			continue
		}
		schema := a.SchemaAt(path)
		var value string
		if schema == nil || json.Unmarshal(raw, &value) != nil {
			continue
		}
		value = strings.Join(strings.Fields(value), " ")
		if value == "" {
			continue
		}
		if chars := []rune(value); len(chars) > 96 {
			value = string(chars[:96]) + "…"
		}
		e.Preview = append(e.Preview, webui.Describe(key, schema, value))
		if len(e.Preview) == 2 {
			break
		}
	}
}
