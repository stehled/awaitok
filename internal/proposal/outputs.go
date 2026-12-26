package proposal

import (
	"awaitok/internal/catalog"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func normalizeOutput(a catalog.Action, outcome string, raw json.RawMessage) ([]byte, bool) {
	if outcome != "succeeded" || a.OutputValidator == nil {
		return nil, len(raw) == 0
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil || a.OutputValidator.Validate(value) != nil {
		return nil, false
	}
	data, err := json.Marshal(value)
	return data, err == nil
}

func published(ctx context.Context, q queryer, d *catalog.Deployment, p catalog.Principal, id string) (map[string]json.RawMessage, error) {
	if len(d.PublishedOutputs) == 0 {
		return nil, nil
	}
	var kind, conn, pin string
	var data []byte
	err := q.QueryRowContext(ctx, `SELECT a.type,a.connection_id,json_extract(CAST(r.envelope AS TEXT),'$.contract_sha256'),o.data
 FROM actions a JOIN execution_outputs o ON o.action_id=a.id JOIN revisions r ON r.action_id=a.id AND r.revision=a.current_revision
 WHERE a.id=? AND a.issuer=? AND a.subject=? AND a.purged=0`, id, p.Issuer, p.Subject).Scan(&kind, &conn, &pin, &data)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a := actionsByType(d)[kind]
	if pin != a.SHA256 || !d.Allows(p, a, "propose") || !d.AllowsConnection(p, a, conn, "use") {
		return nil, nil
	}
	var output map[string]json.RawMessage
	if err = json.Unmarshal(data, &output); err != nil {
		return nil, err
	}
	visible := map[string]json.RawMessage{}
	for _, e := range d.PublishedOutputs {
		key := strings.TrimPrefix(e.Path, "/")
		if e.Action == kind && e.Connection == conn && a.Outputs[key].Scalar() {
			visible[key] = output[key]
		}
	}
	return visible, nil
}
