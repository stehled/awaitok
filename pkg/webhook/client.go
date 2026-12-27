package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/google/uuid"
)

// ExecutorClient uses locally configured endpoints. Leave Signer nil for
// bearer credentials. Pass only envelopes returned by the verifier.
type ExecutorClient struct {
	ResultURL   string
	FilesOrigin string
	Signer      *Signer
	Transport   http.RoundTripper
}

// HTTPError contains no credentials, response body or file data.
type HTTPError struct {
	Operation string
	Status    int
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s failed: HTTP %d", e.Operation, e.Status) }

func (c ExecutorClient) send(req *http.Request, op string, timeout time.Duration) (*http.Response, error) {
	client := http.Client{Transport: c.Transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusCreated && (op != "result" || res.StatusCode != http.StatusOK) {
		_ = res.Body.Close()
		return nil, &HTTPError{op, res.StatusCode}
	}
	return res, nil
}

func (c ExecutorClient) result(ctx context.Context, e Envelope, body any, op string) (*http.Response, error) {
	target, err := url.Parse(c.ResultURL)
	if err != nil || target.Hostname() == "" || target.User != nil || e.ConnectionID == "" || c.ResultURL != "https://"+target.Host+"/v1/results/"+e.ConnectionID {
		return nil, invalid
	}
	var req *http.Request
	if c.Signer == nil {
		req, err = e.bearerReport(ctx, c.ResultURL, body, time.Now())
	} else {
		if e.ResultAccess.Token != "" {
			return nil, invalid
		}
		raw, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			return nil, marshalErr
		}
		req, err = c.Signer.signedReport(ctx, c.ResultURL, e, raw, time.Now())
	}
	if err != nil {
		return nil, err
	}
	if req.ContentLength > 16384 {
		return nil, fmt.Errorf("result exceeds 16 KiB")
	}
	return c.send(req, op, 15*time.Second)
}

// Report sends an outcome after delivery acknowledgment. An identical
// previously accepted report is also success.
func (c ExecutorClient) Report(ctx context.Context, e Envelope, outcome string, message ...string) error {
	if !ValidOutcome(outcome) {
		return invalid
	}
	res, err := c.result(ctx, e, resultBody(outcome, message), "result")
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// ReportOutput reports success with the contract's output object.
func (c ExecutorClient) ReportOutput(ctx context.Context, e Envelope, output any) error {
	res, err := c.result(ctx, e, map[string]any{"outcome": "succeeded", "output": output}, "result")
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Download writes to staging storage. Discard the bytes on any error.
func (c ExecutorClient) Download(ctx context.Context, e Envelope, id string, dst io.Writer) error {
	return e.download(ctx, c.FilesOrigin, id, dst, c.Signer, c.Transport)
}

var uploadGrant = regexp.MustCompile("^aku_[A-Za-z0-9_-]{43}$")

// UploadOutput reserves a generated file, streams its bytes and returns the
// UUID for ReportOutput. A ready reservation reuses its original bytes.
func (c ExecutorClient) UploadOutput(ctx context.Context, e Envelope, file OutputUpload, src io.Reader) (string, error) {
	origin, err := url.Parse(c.FilesOrigin)
	if err != nil || origin.Hostname() == "" || origin.User != nil || c.FilesOrigin != "https://"+origin.Host || file.Size <= 0 || src == nil {
		return "", invalid
	}
	res, err := c.result(ctx, e, map[string]any{"upload": file}, "reservation")
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	var reply struct {
		ID     string `json:"file_id"`
		Status string
		Upload struct {
			URL, Method, Token string
			Expires            int64 `json:"expires_at"`
		}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 16385))
	if err != nil || len(data) > 16384 || json.Unmarshal(data, &reply) != nil {
		return "", invalid
	}
	id, err := uuid.Parse(reply.ID)
	if err != nil || id.String() != reply.ID {
		return "", invalid
	}
	if reply.Status == "ready" {
		return reply.ID, nil
	}
	grant := reply.Upload
	target := c.FilesOrigin + "/v1/uploads/" + reply.ID + "/content"
	if reply.Status != "pending_upload" || grant.Method != "PUT" || grant.URL != target || !uploadGrant.MatchString(grant.Token) || grant.Expires <= time.Now().Unix() {
		return "", invalid
	}
	// LimitReader avoids handing ownership of an open file to net/http.
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, io.LimitReader(src, file.Size))
	if err != nil {
		return "", err
	}
	req.ContentLength = file.Size
	req.Header.Set("Authorization", "Bearer "+grant.Token)
	req.Header.Set("Content-Type", file.ContentType)
	req.Header.Set("If-None-Match", "*")
	uploaded, err := c.send(req, "upload", 5*time.Minute)
	if err != nil {
		return "", err
	}
	_ = uploaded.Body.Close()
	return reply.ID, nil
}
