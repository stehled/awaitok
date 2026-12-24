package main

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	v := webhook.Verifier{Profile: t.Profile, TargetURI: t.Target, Keys: map[string]*mldsa.PublicKey{}, Ed25519Keys: map[string]ed25519.PublicKey{}}
	for id, b := range t.MLDSA {
		key, err := mldsa.NewPublicKey(mldsa.MLDSA44(), b)
		if err != nil {
			return invalid
		}
		v.Keys[id] = key
	}
	for id, b := range t.Ed25519 {
		if len(b) != ed25519.PublicKeySize {
			return invalid
		}
		v.Ed25519Keys[id] = b
	}
	e, key, err := v.Verify(req)
	if err != nil || catalog.CheckJSON(q.Body) != nil || e.AuthMode != "signature" || e.SignatureProfile != t.Profile || e.ConnectionID != t.Connection || e.ExternalAccountID != t.Account || e.ContractSHA256 != fmt.Sprintf("%x", sha256.Sum256(t.Contract)) || (!t.Files && len(e.Files) > 0) {
		return invalid
	}
	switch t.Results {
	case "none":
		if e.ExecutionID != "" {
			return invalid
		}
	case "signature":
		if e.ExecutionID == "" || e.ResultAccess.Token != "" {
			return invalid
		}
	case "bearer":
		if e.ResultAccess.Token == "" {
			return invalid
		}
	default:
		return invalid
	}
	kind, err := catalog.ValidateExample(t.Contract, e.Payload)
	if err != nil || kind != e.Type {
		return invalid
	}
	return json.NewEncoder(out).Encode(map[string]any{"envelope": e, "key": key, "digest": e.ContentDigest, "execution_id": e.ExecutionID, "result_token": e.ResultAccess.Token, "result_expires": e.ResultAccess.Expires, "files_token": e.Access.Token, "files_expires": e.Access.Expires})
}
