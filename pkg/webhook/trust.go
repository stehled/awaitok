package webhook

import (
	"awaitok/internal/contract"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Trust pins everything one executor endpoint accepts. Fill it from local
// configuration only, never from a request. Use one target URL per Trust.
type Trust struct {
	Verifier
	Connection string
	// Account is empty for a binding without an external account ID.
	Account string
	// Results is "none", "bearer" or "signature".
	Results string
	// Contract holds the exact bytes of the approved action contract.
	Contract []byte
	// Files allows deliveries with a signed input manifest.
	Files bool
	// Credential comes from Credential.Pin. The zero value requires
	// signature-only authentication.
	Credential CredentialCheck
}

// Verify checks the signatures and then the authentication mode, connection,
// account, result mode, contract pin and payload schema. A nil error means the
// delivery is authorized for this endpoint. Deduplicate the returned key
// durably before acting.
func (t Trust) Verify(r *http.Request) (Envelope, string, error) {
	e, key, body, err := t.verify(r)
	if err != nil {
		return Envelope{}, "", err
	}
	if contract.CheckJSON(body) != nil || !t.authorizes(e, r.Header) || t.validate(e) != nil {
		return Envelope{}, "", invalid
	}
	return e, key, nil
}

func (t Trust) authorizes(e Envelope, h http.Header) bool {
	mode, header := t.Credential.mode()
	if !t.Credential.Matches(h) || e.AuthMode != mode || !strings.EqualFold(e.AuthHeader, header) {
		return false
	}
	execution, grant := e.ExecutionID != "", e.ResultAccess.Token != ""
	switch t.Results {
	case "none":
		if execution || grant {
			return false
		}
	case "signature":
		if !execution || grant {
			return false
		}
	case "bearer":
		if !execution || !grant {
			return false
		}
	default:
		return false
	}
	return t.Connection != "" && e.ConnectionID == t.Connection && e.ExternalAccountID == t.Account &&
		e.SignatureProfile == t.Profile && (t.Files || len(e.Files) == 0)
}

type pinnedContract struct {
	kind  string
	input *jsonschema.Schema
}

// Compiled schemas by contract digest. Only locally pinned contracts get here.
var pinned sync.Map

func (t Trust) validate(e Envelope) error {
	pin := fmt.Sprintf("%x", sha256.Sum256(t.Contract))
	if e.ContractSHA256 != pin {
		return invalid
	}
	cached, ok := pinned.Load(pin)
	if !ok {
		c, err := contract.Inspect(t.Contract)
		if err != nil {
			return err
		}
		input, err := contract.Compile(c.InputSchema)
		if err != nil {
			return err
		}
		cached, _ = pinned.LoadOrStore(pin, pinnedContract{c.Type, input})
	}
	p := cached.(pinnedContract)
	if e.Type != p.kind {
		return invalid
	}
	return contract.Validate(p.input, e.Payload)
}

// AddKey trusts a raw public key for Ed25519 or MLDSA44 under a key ID.
func (v *Verifier) AddKey(algorithm, id string, raw []byte) error {
	if !keyName.MatchString(id) {
		return errors.New("invalid key ID")
	}
	switch algorithm {
	case MLDSA44:
		key, err := mldsa.NewPublicKey(mldsa.MLDSA44(), raw)
		if err != nil {
			return errors.New("invalid ML-DSA-44 public key")
		}
		if v.Keys == nil {
			v.Keys = map[string]*mldsa.PublicKey{}
		}
		v.Keys[id] = key
	case Ed25519:
		if len(raw) != ed25519.PublicKeySize {
			return errors.New("invalid Ed25519 public key")
		}
		if v.Ed25519Keys == nil {
			v.Ed25519Keys = map[string]ed25519.PublicKey{}
		}
		v.Ed25519Keys[id] = raw
	default:
		return errors.New("unsupported key algorithm")
	}
	return nil
}

// AddKeyFile trusts a raw public key written by awaitok keygen.
func (v *Verifier) AddKeyFile(algorithm, id, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return v.AddKey(algorithm, id, raw)
}

// SignerFiles names the executor's own private keys. The ML-DSA-44 file holds a
// raw 32-byte seed, the Ed25519 file its seed followed by the public key.
type SignerFiles struct {
	Profile        string
	MLDSAKeyID     string
	MLDSAKeyFile   string
	Ed25519KeyID   string
	Ed25519KeyFile string
}

// LoadSigner reads and validates the keys that the profile requires.
func LoadSigner(f SignerFiles) (*Signer, error) {
	s := &Signer{Profile: f.Profile}
	for _, alg := range algorithms(f.Profile) {
		path := f.MLDSAKeyFile
		if alg == Ed25519 {
			path = f.Ed25519KeyFile
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if alg == Ed25519 {
			s.Ed25519KeyID, s.Ed25519Key = f.Ed25519KeyID, raw
			continue
		}
		s.MLDSAKeyID = f.MLDSAKeyID
		if s.MLDSAKey, err = mldsa.NewPrivateKey(mldsa.MLDSA44(), raw); err != nil {
			return nil, errors.New("invalid ML-DSA-44 signing key")
		}
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}
