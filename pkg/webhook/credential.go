package webhook

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Credential configures optional authentication in addition to signatures.
type Credential struct {
	Mode, Header string
	SecretFile   string `json:"secret_file"`
}

var keyHeader = regexp.MustCompile(`(?i)^x-([a-z0-9-]+-)?api-key$`)
var token = regexp.MustCompile(`^[!-~]+$`)
var invalidCredential = errors.New("invalid or unreadable webhook credential")

// SafeKeyHeader reserves dedicated key headers outside proxy routing.
func SafeKeyHeader(name string) bool {
	return keyHeader.MatchString(name) && !strings.HasPrefix(strings.ToLower(name), "x-forwarded-")
}

func (c Credential) read() (string, string, error) {
	var name string
	switch {
	case c.Mode == "signature" && c.Header == "" && c.SecretFile == "":
		return "", "", nil
	case c.Mode == "bearer" && c.Header == "":
		name = "Authorization"
	case c.Mode == "api_key" && SafeKeyHeader(c.Header):
		name = http.CanonicalHeaderKey(c.Header)
	default:
		return "", "", invalidCredential
	}
	if !filepath.IsAbs(c.SecretFile) {
		return "", "", invalidCredential
	}
	f, err := os.Open(c.SecretFile)
	if err != nil {
		return "", "", invalidCredential
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4099))
	value, crlf := strings.CutSuffix(string(data), "\r\n")
	if !crlf {
		value = strings.TrimSuffix(value, "\n")
	}
	if err != nil || len(value) > 4096 || !token.MatchString(value) {
		return "", "", invalidCredential
	}
	if c.Mode == "bearer" {
		value = "Bearer " + value
	}
	return name, value, nil
}

func (c Credential) Validate() error {
	_, _, err := c.read()
	return err
}

// Apply loads the current credential for one signed delivery attempt.
func (c Credential) Apply(h http.Header) error {
	name, value, err := c.read()
	if err != nil {
		return err
	}
	if !(CredentialCheck{}).Matches(h) {
		return invalidCredential
	}
	if name != "" {
		h.Set(name, value)
	}
	return nil
}

// CredentialCheck pins a receiver's expected header without retaining its value.
type CredentialCheck struct {
	name   string
	digest [sha256.Size]byte
}

func (c Credential) Pin() (CredentialCheck, error) {
	name, value, err := c.read()
	if err != nil {
		return CredentialCheck{}, err
	}
	return CredentialCheck{name, sha256.Sum256([]byte(value))}, nil
}

// mode returns the envelope's auth_mode and auth_header for this credential.
func (c CredentialCheck) mode() (string, string) {
	switch c.name {
	case "":
		return "signature", ""
	case "Authorization":
		return "bearer", ""
	default:
		return "api_key", c.name
	}
}

// Matches rejects extra or duplicate credentials, including in signature-only mode.
func (c CredentialCheck) Matches(h http.Header) bool {
	for k := range h {
		if (strings.EqualFold(k, "Authorization") || keyHeader.MatchString(k)) && k != c.name {
			return false
		}
	}
	if c.name == "" {
		return true
	}
	values := h.Values(c.name)
	if len(values) != 1 {
		return false
	}
	got := sha256.Sum256([]byte(values[0]))
	return subtle.ConstantTimeCompare(got[:], c.digest[:]) == 1
}
