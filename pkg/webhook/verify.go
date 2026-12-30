package webhook

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// KeyWindow limits a key to [NotBefore, NotAfter) in Unix seconds.
// A zero bound leaves that end open.
type KeyWindow struct{ NotBefore, NotAfter int64 }

// Verifier uses only locally supplied trust settings. TargetURI must be
// the exact external URL. Forwarding headers are ignored.
type Verifier struct {
	// When set, every required key ID must have a local trust window.
	KeyWindows  map[string]KeyWindow
	Profile     string
	TargetURI   string
	Ed25519Keys map[string]ed25519.PublicKey
	Keys        map[string]*mldsa.PublicKey
	Now         func() time.Time
}

// OutputRequested reports whether AwaitOK requested an optional output path.
// Required outputs are always due on success.
func (e Envelope) OutputRequested(path string) bool { return slices.Contains(e.RequestedOutputs, path) }

type Envelope struct {
	// PresetFields lists payload paths that AwaitOK filled from operator configuration.
	PresetFields      []string        `json:"preset_fields,omitempty"`
	RequestedOutputs  []string        `json:"requested_outputs,omitempty"`
	ResultAccess      ResultAccess    `json:"-"`
	ExecutionID       string          `json:"-"`
	Files             []File          `json:"files,omitempty"`
	Access            FileAccess      `json:"-"`
	ActionID          string          `json:"action_id"`
	Revision          int64           `json:"revision"`
	Type              string          `json:"type"`
	SignatureProfile  string          `json:"signature_profile,omitempty"`
	AuthMode          string          `json:"auth_mode,omitempty"`
	AuthHeader        string          `json:"auth_header,omitempty"`
	ConnectionLabel   string          `json:"connection_label,omitempty"`
	ConnectionID      string          `json:"connection_id,omitempty"`
	ExternalAccountID string          `json:"external_account_id,omitempty"`
	Destination       string          `json:"destination"`
	Payload           json.RawMessage `json:"payload"`
	ContractSHA256    string          `json:"contract_sha256"`
	ConfigSHA256      string          `json:"config_sha256"`
	ContentDigest     string          `json:"-"`
}

var executionID = regexp.MustCompile("^ake_[A-Za-z0-9_-]{43}$")
var executionInput = regexp.MustCompile("^" + regexp.QuoteMeta(strings.TrimSuffix(components, ")")+executionComponent) + suffix)
var fileExecutionInput = regexp.MustCompile("^" + regexp.QuoteMeta(strings.TrimSuffix(fileComponents, ")")+executionComponent) + suffix)
var resultInput = regexp.MustCompile("^" + regexp.QuoteMeta(strings.TrimSuffix(components, ")")+strings.TrimSuffix(executionComponent, ")")+resultComponents) + suffix)
var fileResultInput = regexp.MustCompile("^" + regexp.QuoteMeta(strings.TrimSuffix(fileComponents, ")")+strings.TrimSuffix(executionComponent, ")")+resultComponents) + suffix)
var invalid = errors.New("invalid AwaitOK webhook")
var input = regexp.MustCompile("^" + regexp.QuoteMeta(components) + suffix)
var fileInput = regexp.MustCompile("^" + regexp.QuoteMeta(fileComponents) + suffix)

const suffix = `;created=([0-9]{1,15});expires=([0-9]{1,15});keyid="([a-zA-Z0-9._-]{1,128})";alg="(ml-dsa-44|ed25519)"$`

func field(r *http.Request, name string) string {
	values := r.Header.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

// MaxEnvelopeBytes bounds the serialized webhook body, including all metadata.
const MaxEnvelopeBytes = 1 << 20

// Verify consumes at most 1 MiB plus one overflow byte. The caller must
// independently deduplicate the returned key before executing the action.
func (v Verifier) Verify(r *http.Request) (Envelope, string, error) {
	e, key, _, err := v.verify(r)
	return e, key, err
}

func (v Verifier) verify(r *http.Request) (Envelope, string, []byte, error) {
	target, err := url.Parse(v.TargetURI)
	if err != nil || target.Host == "" || target.Host != r.Host || target.RequestURI() != r.URL.RequestURI() ||
		(r.URL.IsAbs() && r.URL.String() != v.TargetURI) ||
		(r.TLS != nil && target.Scheme != "https") ||
		r.Method != "POST" || field(r, "Content-Type") != "application/json" || r.Body == nil {
		return Envelope{}, "", nil, invalid
	}
	key, hash := field(r, "Idempotency-Key"), field(r, "Content-Digest")
	var access FileAccess
	if len(r.Header.Values(tokenHeader))+len(r.Header.Values(expiryHeader)) > 0 {
		access.Token = field(r, tokenHeader)
		raw := field(r, expiryHeader)
		access.Expires, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || access.Token == "" || fmt.Sprint(access.Expires) != raw {
			return Envelope{}, "", nil, invalid
		}
	}
	execution := field(r, executionHeader)
	if len(r.Header.Values(executionHeader)) > 0 && !executionID.MatchString(execution) {
		return Envelope{}, "", nil, invalid
	}
	var grant ResultAccess
	if len(r.Header.Values(resultTokenHeader))+len(r.Header.Values(resultExpiryHeader)) > 0 {
		grant.Token = field(r, resultTokenHeader)
		raw := field(r, resultExpiryHeader)
		grant.Expires, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || execution == "" || grant.Token == "" || fmt.Sprint(grant.Expires) != raw {
			return Envelope{}, "", nil, invalid
		}
	}
	if !v.verifySignatures(r, key, hash, access, execution, grant) {
		return Envelope{}, "", nil, invalid
	}

	const limit = MaxEnvelopeBytes
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(body) > limit || digest(body) != hash {
		return Envelope{}, "", nil, invalid
	}
	// Only omission may defer identification to the receiver's local mapping.
	var wire struct {
		Envelope
		External json.RawMessage `json:"external_account_id"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return Envelope{}, "", nil, invalid
	}
	e := wire.Envelope
	if (len(e.Files) > 0) != (access.Token != "") {
		return Envelope{}, "", nil, invalid
	}
	seen := map[string]bool{}
	for _, f := range e.Files {
		if !f.valid() || seen[f.ID] {
			return Envelope{}, "", nil, invalid
		}
		seen[f.ID] = true
	}
	e.Access = access
	e.ExecutionID = execution
	e.ResultAccess = grant
	if wire.External != nil && (json.Unmarshal(wire.External, &e.ExternalAccountID) != nil || strings.TrimSpace(e.ExternalAccountID) == "") {
		return Envelope{}, "", nil, invalid
	}
	if e.Destination != v.TargetURI || e.Revision < 1 || key != fmt.Sprintf("%s.%d", e.ActionID, e.Revision) {
		return Envelope{}, "", nil, invalid
	}
	id, err := uuid.Parse(e.ActionID)
	if err != nil || id.String() != e.ActionID {
		return Envelope{}, "", nil, invalid
	}
	e.ContentDigest = hash
	return e, key, body, nil
}

func (v Verifier) verifySignatures(r *http.Request, key, hash string, access FileAccess, execution string, grant ResultAccess) bool {
	ts := v.unixTime()
	pattern := input
	if access.Token != "" {
		if !access.valid(ts) {
			return false
		}
		pattern = fileInput
	}
	if execution != "" {
		pattern = executionInput
		if access.Token != "" {
			pattern = fileExecutionInput
		}
	}
	if grant.Token != "" {
		if !grant.valid(ts) {
			return false
		}
		pattern = resultInput
		if access.Token != "" {
			pattern = fileResultInput
		}
	}
	return v.verifyFields(r, pattern, ts, func(params string) []byte {
		return signatureBase(v.TargetURI, hash, key, params, access, execution, grant)
	})
}

func (v Verifier) unixTime() int64 {
	now := time.Now
	if v.Now != nil {
		now = v.Now
	}
	return now().Unix()
}

func (v Verifier) verifyFields(r *http.Request, pattern *regexp.Regexp, ts int64, baseFor func(string) []byte) bool {
	required := algorithms(v.Profile)
	inputs := strings.SplitN(field(r, "Signature-Input"), ", ", 3)
	sigs := strings.SplitN(field(r, "Signature"), ", ", 3)
	if required == nil || len(inputs) != len(required) || len(sigs) != len(required) {
		return false
	}
	var previousID string
	for i, alg := range required {
		label := fmt.Sprintf("sig%d=", i+1)
		params, ok := strings.CutPrefix(inputs[i], label)
		m := pattern.FindStringSubmatch(params)
		if !ok || m == nil || alg != m[4] || previousID == m[3] {
			return false
		}
		previousID = m[3]
		created, _ := strconv.ParseInt(m[1], 10, 64)
		expires, _ := strconv.ParseInt(m[2], 10, 64)
		if v.KeyWindows != nil {
			w, ok := v.KeyWindows[m[3]]
			if !ok || w.NotBefore != 0 && created < w.NotBefore || w.NotAfter != 0 && ts >= w.NotAfter {
				return false
			}
		}
		if expires-created != 60 || ts < created || ts >= expires {
			return false
		}
		sig, ok := strings.CutPrefix(sigs[i], label+":")
		size := mldsa.MLDSA44().SignatureSize()
		if alg == Ed25519 {
			size = ed25519.SignatureSize
		}
		if !ok || len(sig) != base64.StdEncoding.EncodedLen(size)+1 || !strings.HasSuffix(sig, ":") {
			return false
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(sig[:len(sig)-1])
		if err != nil || len(raw) != size {
			return false
		}
		base := baseFor(params)
		if alg == Ed25519 {
			pk := v.Ed25519Keys[m[3]]
			if len(pk) != ed25519.PublicKeySize || !ed25519.Verify(pk, base, raw) {
				return false
			}
		} else if pk := v.Keys[m[3]]; pk == nil || pk.Parameters() != mldsa.MLDSA44() || mldsa.Verify(pk, base, raw, nil) != nil {
			return false
		}
	}
	return true
}
