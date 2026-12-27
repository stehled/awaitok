package webhook

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/google/uuid"
)

const tokenHeader = "AwaitOK-Files-Token"
const expiryHeader = "AwaitOK-Files-Expires"

var downloadToken = regexp.MustCompile("^akd_[A-Za-z0-9_-]{43}$")
var fingerprint = regexp.MustCompile("^[0-9a-f]{64}$")

type File struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
}

type FileAccess struct {
	Token   string `json:"-"`
	Expires int64
}

func (a FileAccess) valid(now int64) bool {
	return downloadToken.MatchString(a.Token) && a.Expires > now && a.Expires <= now+86400
}
func (f File) valid() bool {
	id, err := uuid.Parse(f.ID)
	return err == nil && id.String() == f.ID && f.Size > 0 && f.Size <= 1<<40 && fingerprint.MatchString(f.SHA256) && f.Filename != "" && f.ContentType != ""
}

// Download streams one verified manifest member into staging storage. Only
// publish the bytes after a nil error. Supply the origin from local config.
func (e Envelope) Download(ctx context.Context, origin, id string, dst io.Writer) error {
	return e.download(ctx, origin, id, dst, nil, nil)
}

// DownloadSigned requires a local executor key. It never retries unsigned.
func (e Envelope) DownloadSigned(ctx context.Context, origin, id string, dst io.Writer, signer Signer) error {
	return e.download(ctx, origin, id, dst, &signer, nil)
}

// filesOrigin accepts HTTPS, or HTTP on a numeric loopback address when AwaitOK
// and the executor share a network namespace.
func filesOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Hostname() != "" && u.User == nil && origin == u.Scheme+"://"+u.Host &&
		(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func (e Envelope) download(ctx context.Context, origin, id string, dst io.Writer, signer *Signer, transport http.RoundTripper) error {
	if !filesOrigin(origin) || !e.Access.valid(time.Now().Unix()) {
		return invalid
	}
	for _, f := range e.Files {
		if f.ID != id || !f.valid() {
			continue
		}
		target := fmt.Sprintf("%s/v1/actions/%s/revisions/%d/files/%s", origin, e.ActionID, e.Revision, id)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+e.Access.Token)
		if signer != nil {
			if err := signer.SignDownload(req, time.Now()); err != nil {
				return err
			}
		}
		client := http.Client{Transport: transport, Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			return &HTTPError{"download", res.StatusCode}
		}
		hash := sha256.New()
		size, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(res.Body, f.Size+1))
		if err != nil {
			return err
		}
		if size != f.Size || fmt.Sprintf("%x", hash.Sum(nil)) != f.SHA256 {
			return invalid
		}
		return nil
	}
	return invalid
}
