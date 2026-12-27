package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func normalizeOutput(a catalog.Action, requested []string, outcome string, raw json.RawMessage) ([]byte, bool) {
	if outcome != "succeeded" || a.OutputValidator == nil {
		return nil, len(raw) == 0
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil || a.OutputValidator.Validate(value) != nil {
		return nil, false
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	for _, path := range requested {
		if _, present := fields[strings.TrimPrefix(path, "/")]; !present {
			return nil, false
		}
	}
	data, err := json.Marshal(value)
	return data, err == nil
}

func loadHistoryOutputs(ctx context.Context, tx *sql.Tx, v *webui.Operation, d *catalog.Deployment) error {
	a := actionsByType(d)[v.Type]
	var raw []byte
	var pin string
	err := tx.QueryRowContext(ctx, `SELECT o.data,json_extract(CAST(r.envelope AS TEXT),'$.contract_sha256')
 FROM execution_outputs o JOIN revisions r ON r.action_id=o.action_id
 WHERE o.action_id=? AND r.revision=?`, v.ID, v.Revision).Scan(&raw, &pin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if pin == a.SHA256 {
		data, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		fields, _ := data.(map[string]any)
		for key := range fields {
			if !a.Outputs[key].Scalar() || !slices.Contains(d.PublishedOutputs, catalog.Endpoint{Action: v.Type, Connection: v.Connection, Path: "/" + key}) {
				delete(fields, key)
			}
		}
		v.Output = webui.Describe("", a.OutputValidator, fields).Children
	}
	if v.CanReadFiles {
		files, err := outputAttachments(ctx, tx, v.ID, v.Revision)
		if err != nil {
			return err
		}
		v.OutputFiles = webui.Attachments{ActionID: v.ID, Revision: v.Revision, Files: files, CanRead: true}
		if len(files) > 0 {
			return filesExpired(ctx, tx, v.ID, true, &v.OutputFiles.Expired)
		}
	}
	return nil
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
