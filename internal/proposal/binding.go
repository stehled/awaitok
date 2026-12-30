package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"encoding/json"
	"errors"
	"slices"
)

var errEnvelopeSize = errors.New("serialized webhook exceeds 1 MiB")

func marshalEnvelope(e webhook.Envelope) ([]byte, error) {
	body, err := json.Marshal(e)
	if len(body) > webhook.MaxEnvelopeBytes {
		return nil, errEnvelopeSize
	}
	return body, err
}

// Only the selected account's public binding participates in the fingerprint.
// Membership and credentials are resolved separately and can rotate.
func binding(a catalog.Action, id string, c catalog.Connection) (webhook.Envelope, error) {
	e := webhook.Envelope{
		Type: a.Type, ContractSHA256: a.SHA256,
		ConnectionID: id, ConnectionLabel: c.Label, ExternalAccountID: c.ExternalAccountID,
		Destination: c.Destination, SignatureProfile: c.SignatureProfile,
		AuthMode: c.Auth.Mode, AuthHeader: c.Auth.Header,
		// Bind which fields are preset. Their values are frozen in the payload,
		// so changing one only affects new proposals.
		PresetFields: a.PresetFields(id),
	}
	a.Connections = []string{id}
	// Storage policy and display order do not change the approved operation.
	a.Retention, a.FieldOrder = catalog.Retention{}, nil
	a.Workflow = catalog.WorkflowPolicy{} // Workflow policy is bound to the plan.
	parts := []any{a, e}
	if c.Files.Enabled {
		parts = append(parts, c.Files, c.Files.Origin)
		if c.ExecutorAuth.Mode == "signature" {
			parts = append(parts, c.ExecutorAuth.Fingerprint)
		}
	}
	if c.ResultURL != "" {
		if c.ExecutorAuth.Mode == "bearer" {
			parts = append(parts, "execution-result-bearer-v1", c.ResultURL, c.ResultTokenTTL)
		} else {
			parts = append(parts, "execution-result-v1", c.ResultURL, c.ExecutorAuth.Fingerprint)
		}
	}
	config, err := json.Marshal(parts)
	if err != nil {
		return webhook.Envelope{}, err
	}
	e.ConfigSHA256 = digest(config)
	return e, nil
}

func (v detail) current(a catalog.Action, d *catalog.Deployment) bool {
	e := v.Envelope
	c, ok := d.Connections[e.ConnectionID]
	if !ok || !slices.Contains(a.Connections, e.ConnectionID) || digest(v.Bytes) != v.Hash {
		return false
	}
	expected, err := binding(a, e.ConnectionID, c)
	if err != nil {
		return false
	}
	expected.RequestedOutputs = e.RequestedOutputs
	expected.Files = e.Files
	expected.ActionID, expected.Revision, expected.Payload = v.ID, v.Revision, e.Payload
	data, err := json.Marshal(expected)
	return err == nil && digest(data) == v.Hash
}

func actionsByType(d *catalog.Deployment) map[string]catalog.Action {
	actions := map[string]catalog.Action{}
	for _, a := range d.Actions {
		actions[a.Type] = a
	}
	return actions
}

// BlockStale runs before listeners open. A restored configuration must not
// revive a revision that has already lost its binding.
func (s *Store) BlockStale(d *catalog.Deployment) error {
	if err := s.reconcileWorkflows(d); err != nil {
		return err
	}
	actions := actionsByType(d)
	rows, err := s.db.Query(`SELECT id FROM actions WHERE status IN ('pending','blocked')
 UNION ALL SELECT action_id FROM outbox WHERE delivery_status IN ('queued','retrying','exhausted')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		v, err := loadDetail(context.Background(), s.db, id)
		if err != nil {
			return err
		}
		if !v.current(actions[v.Type], d) {
			if v.Status == "approved" {
				tx, err := s.db.Begin()
				if err != nil {
					return err
				}
				if _, err := tx.Exec("UPDATE outbox SET delivery_status='suspended',lease_until=0,next_attempt_at=0 WHERE action_id=? AND revision=?", id, v.Revision); err != nil {
					tx.Rollback()
					return err
				}
				if err := deliveryClock(context.Background(), tx, id, "suspended"); err != nil {
					tx.Rollback()
					return err
				}
				if err := tx.Commit(); err != nil {
					return err
				}
				continue
			}
			if _, err := s.db.Exec("UPDATE policy_results SET stale=1 WHERE action_id=?", id); err != nil {
				return err
			}
			if _, err := s.db.Exec("UPDATE actions SET status='blocked' WHERE id=? AND status IN ('pending','blocked')", id); err != nil {
				return err
			}
		}
	}
	return nil
}
