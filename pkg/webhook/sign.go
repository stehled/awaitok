// Package webhook signs and authenticates AwaitOK executor requests offline.
package webhook

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const Hybrid = "hybrid"
const Ed25519 = "ed25519"
const MLDSA44 = "ml-dsa-44"
const components = `("@method" "@target-uri" "content-type" "content-digest" "idempotency-key")`

var keyName = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

func digest(body []byte) string {
	hash := sha256.Sum256(body)
	return "sha-256=:" + base64.StdEncoding.EncodeToString(hash[:]) + ":"
}

const fileComponents = `("@method" "@target-uri" "content-type" "content-digest" "idempotency-key" "awaitok-files-token" "awaitok-files-expires")`

const resultTokenHeader = "AwaitOK-Result-Token"
const resultExpiryHeader = "AwaitOK-Result-Expires"
const resultComponents = ` "awaitok-result-token" "awaitok-result-expires")`
const executionHeader = "AwaitOK-Execution-ID"
const executionComponent = ` "awaitok-execution-id")`

func signatureBase(target, hash, key, params string, access FileAccess, execution string, grant ResultAccess) []byte {
	extra := ""
	if access.Token != "" {
		extra = fmt.Sprintf("\n\"awaitok-files-token\": %s\n\"awaitok-files-expires\": %d", access.Token, access.Expires)
	}
	if execution != "" {
		extra += "\n\"awaitok-execution-id\": " + execution
	}
	if grant.Token != "" {
		extra += fmt.Sprintf("\n\"awaitok-result-token\": %s\n\"awaitok-result-expires\": %d", grant.Token, grant.Expires)
	}
	return fmt.Appendf(nil, `"@method": POST
"@target-uri": %s
"content-type": application/json
"content-digest": %s
"idempotency-key": %s%s
"@signature-params": %s`, target, hash, key, extra, params)
}

// NewRequest signs the exact approved bytes for one delivery attempt.
// Use a client with redirects disabled.
func NewRequest(ctx context.Context, target, key string, body []byte, keyID string, private *mldsa.PrivateKey, now time.Time) (*http.Request, error) {
	return (Signer{Profile: MLDSA44, MLDSAKeyID: keyID, MLDSAKey: private}).NewRequest(ctx, target, key, body, now)
}

type Signer struct {
	Profile      string
	MLDSAKeyID   string
	MLDSAKey     *mldsa.PrivateKey
	Ed25519KeyID string
	Ed25519Key   ed25519.PrivateKey
}

func algorithms(profile string) []string {
	switch profile {
	case MLDSA44, Ed25519:
		return []string{profile}
	case Hybrid:
		return []string{MLDSA44, Ed25519}
	default:
		return nil
	}
}

func (s Signer) Validate() error {
	if algorithms(s.Profile) == nil {
		return errors.New("unsupported signature profile")
	}
	if s.Profile != Ed25519 && (s.MLDSAKey == nil || s.MLDSAKey.PublicKey().Parameters() != mldsa.MLDSA44() || !keyName.MatchString(s.MLDSAKeyID)) {
		return errors.New("invalid ML-DSA-44 signing key or ID")
	}
	if s.Profile != MLDSA44 && (len(s.Ed25519Key) != ed25519.PrivateKeySize || !keyName.MatchString(s.Ed25519KeyID) || !bytes.Equal(ed25519.NewKeyFromSeed(s.Ed25519Key.Seed()), s.Ed25519Key)) {
		return errors.New("invalid Ed25519 signing key or ID")
	}
	if s.Profile == Hybrid && (s.MLDSAKeyID == s.Ed25519KeyID || bytes.Equal(s.MLDSAKey.Bytes(), s.Ed25519Key.Seed())) {
		return errors.New("hybrid keys require distinct seeds and IDs")
	}
	return nil
}

// NewRequest signs the approved bytes under the configured profile.
func (s Signer) NewRequest(ctx context.Context, target, key string, body []byte, now time.Time) (*http.Request, error) {
	return s.NewFileRequest(ctx, target, key, body, now, FileAccess{})
}

func (s Signer) NewFileRequest(ctx context.Context, target, key string, body []byte, now time.Time, access FileAccess) (*http.Request, error) {
	return s.NewExecutionRequest(ctx, target, key, body, now, access, "")
}

// NewExecutionRequest binds the logical execution ID independently of the
// approved bytes. Transport retries reuse the ID and the delivery key.
func (s Signer) NewExecutionRequest(ctx context.Context, target, key string, body []byte, now time.Time, access FileAccess, execution string) (*http.Request, error) {
	return s.NewDeliveryRequest(ctx, target, key, body, now, access, execution, ResultAccess{})
}

// NewDeliveryRequest covers optional file and result grants in the signature.
func (s Signer) NewDeliveryRequest(ctx context.Context, target, key string, body []byte, now time.Time, access FileAccess, execution string, grant ResultAccess) (*http.Request, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	covered := components
	if access != (FileAccess{}) {
		if !access.valid(now.Unix()) {
			return nil, invalid
		}
		covered = fileComponents
		req.Header.Set(tokenHeader, access.Token)
		req.Header.Set(expiryHeader, fmt.Sprint(access.Expires))
	}
	if execution != "" {
		if !executionID.MatchString(execution) {
			return nil, invalid
		}
		covered = strings.TrimSuffix(covered, ")") + executionComponent
		req.Header.Set(executionHeader, execution)
	}
	if grant != (ResultAccess{}) {
		if execution == "" || !grant.valid(now.Unix()) {
			return nil, invalid
		}
		covered = strings.TrimSuffix(covered, ")") + resultComponents
		req.Header.Set(resultTokenHeader, grant.Token)
		req.Header.Set(resultExpiryHeader, fmt.Sprint(grant.Expires))
	}
	hash := digest(body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Digest", hash)
	req.Header.Set("Idempotency-Key", key)
	err = s.sign(req, covered, now, "", func(params string) []byte { return signatureBase(target, hash, key, params, access, execution, grant) })
	if err != nil {
		return nil, err
	}
	return req, nil
}

// sign uses the same profile and signature ordering for both directions.
func (s Signer) sign(req *http.Request, covered string, now time.Time, extra string, baseFor func(string) []byte) error {
	var inputs, sigs []string
	for i, alg := range algorithms(s.Profile) {
		label := fmt.Sprintf("sig%d=", i+1)
		keyID := s.MLDSAKeyID
		if alg == Ed25519 {
			keyID = s.Ed25519KeyID
		}
		params := fmt.Sprintf(`%s;created=%d;expires=%d;keyid="%s";alg="%s"`, covered, now.Unix(), now.Unix()+60, keyID, alg)
		params += extra
		base := baseFor(params)
		var sig []byte
		var err error
		if alg == Ed25519 {
			sig = ed25519.Sign(s.Ed25519Key, base)
		} else {
			sig, err = s.MLDSAKey.Sign(nil, base, nil)
		}
		if err != nil {
			return err
		}
		inputs = append(inputs, label+params)
		sigs = append(sigs, label+":"+base64.StdEncoding.EncodeToString(sig)+":")
	}
	req.Header.Set("Signature-Input", strings.Join(inputs, ", "))
	req.Header.Set("Signature", strings.Join(sigs, ", "))
	return nil
}
