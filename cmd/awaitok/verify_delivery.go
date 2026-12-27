package main

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// Local IPC for SDKs. Trust must come from the receiver's configuration.
// Never deserialize a network request directly into this structure.
type verificationInput struct {
	Trust struct {
		Target, Profile, Connection, Account, Results string
		Contract                                      []byte
		MLDSA, Ed25519                                map[string][]byte
		Files                                         bool
	}
	Request struct {
		Method, URL string
		Headers     [][2]string
		Body        []byte
	}
}

func verifyDelivery(input io.Reader, out io.Writer) error {
	invalid := errors.New("invalid delivery")
	raw, err := io.ReadAll(io.LimitReader(input, 4<<20))
	if err != nil || len(raw) >= 4<<20 || catalog.CheckJSON(raw) != nil {
		return invalid
	}
	var in verificationInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil {
		return invalid
	}
	t, q := in.Trust, in.Request
	if t.Target == "" || q.URL != t.Target || q.Method != "POST" || t.Connection == "" || len(q.Body) > webhook.MaxEnvelopeBytes {
		return invalid
	}
	req, err := http.NewRequest(q.Method, q.URL, bytes.NewReader(q.Body))
	if err != nil {
		return invalid
	}
	for _, pair := range q.Headers {
		req.Header.Add(pair[0], pair[1])
	}
	v := webhook.Trust{
		Verifier:   webhook.Verifier{Profile: t.Profile, TargetURI: t.Target},
		Connection: t.Connection, Account: t.Account, Results: t.Results, Contract: t.Contract, Files: t.Files,
	}
	for id, b := range t.MLDSA {
		if v.AddKey(webhook.MLDSA44, id, b) != nil {
			return invalid
		}
	}
	for id, b := range t.Ed25519 {
		if v.AddKey(webhook.Ed25519, id, b) != nil {
			return invalid
		}
	}
	e, key, err := v.Verify(req)
	if err != nil {
		return invalid
	}
	return json.NewEncoder(out).Encode(map[string]any{"envelope": e, "key": key, "digest": e.ContentDigest, "execution_id": e.ExecutionID, "result_token": e.ResultAccess.Token, "result_expires": e.ResultAccess.Expires, "files_token": e.Access.Token, "files_expires": e.Access.Expires})
}
