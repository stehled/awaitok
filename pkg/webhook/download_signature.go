package webhook

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const downloadComponents = `("@method" "@target-uri" "authorization")`
const rangeComponents = `("@method" "@target-uri" "authorization" "range")`
const nonceSuffix = `;nonce="([a-zA-Z0-9_-]{32})"$`

var downloadInput = regexp.MustCompile("^" + regexp.QuoteMeta(downloadComponents) + strings.TrimSuffix(suffix, "$") + nonceSuffix)
var rangeInput = regexp.MustCompile("^" + regexp.QuoteMeta(rangeComponents) + strings.TrimSuffix(suffix, "$") + nonceSuffix)

// downloadBase accepts only the external target from local configuration.
// Proxies may terminate TLS but must preserve Host and the request target.
func downloadBase(r *http.Request, target string) (string, func(string) []byte, error) {
	u, err := url.Parse(target)
	auth := field(r, "Authorization")
	if err != nil || u.Host == "" || u.User != nil || u.Host != r.Host || u.RequestURI() != r.URL.RequestURI() ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || r.URL.IsAbs() && r.URL.String() != target ||
		r.Method != http.MethodGet && r.Method != http.MethodHead ||
		!strings.HasPrefix(auth, "Bearer ") || !downloadToken.MatchString(strings.TrimPrefix(auth, "Bearer ")) {
		return "", nil, invalid
	}
	covered := downloadComponents
	prefix := fmt.Sprintf("\"@method\": %s\n\"@target-uri\": %s\n\"authorization\": %s\n", r.Method, target, auth)
	if len(r.Header.Values("Range")) != 0 {
		value := field(r, "Range")
		if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\r\n") {
			return "", nil, invalid
		}
		covered = rangeComponents
		prefix += "\"range\": " + value + "\n"
	}
	return covered, func(params string) []byte { return []byte(prefix + "\"@signature-params\": " + params) }, nil
}

// SignDownload signs a single GET or HEAD after Authorization and optional
// Range are set. Sign each retry separately and disable HTTP redirects.
func (s Signer) SignDownload(r *http.Request, now time.Time) error {
	if err := s.Validate(); err != nil {
		return err
	}
	covered, base, err := downloadBase(r, r.URL.String())
	if err != nil {
		return err
	}
	var random [24]byte
	rand.Read(random[:])
	nonce := base64.RawURLEncoding.EncodeToString(random[:])
	return s.sign(r, covered, now, `;nonce="`+nonce+`"`, base)
}

// VerifyDownload checks the signatures. The caller must independently verify
// the grant and atomically consume the returned nonce before serving bytes.
func (v Verifier) VerifyDownload(r *http.Request) (nonce string, expires int64, err error) {
	covered, base, err := downloadBase(r, v.TargetURI)
	if err != nil {
		return "", 0, err
	}
	pattern := downloadInput
	if covered == rangeComponents {
		pattern = rangeInput
	}
	if !v.verifyFields(r, pattern, v.unixTime(), base) {
		return "", 0, invalid
	}
	// A hybrid request is one proof with one nonce and one validity window.
	for i, member := range strings.Split(field(r, "Signature-Input"), ", ") {
		_, params, _ := strings.Cut(member, "=")
		m := pattern.FindStringSubmatch(params)
		if m == nil {
			return "", 0, invalid
		}
		end, _ := strconv.ParseInt(m[2], 10, 64)
		if i > 0 && (nonce != m[5] || expires != end) {
			return "", 0, invalid
		}
		nonce, expires = m[5], end
	}
	return nonce, expires, nil
}
