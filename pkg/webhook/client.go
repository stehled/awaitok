package webhook

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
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

func (c ExecutorClient) send(req *http.Request, op string, timeout time.Duration, accepted ...int) (*http.Response, error) {
	client := http.Client{Transport: c.Transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(accepted, res.StatusCode) {
		_ = res.Body.Close()
		return nil, &HTTPError{op, res.StatusCode}
	}
	return res, nil
}

func (c ExecutorClient) result(ctx context.Context, e Envelope, body any, op string, accepted ...int) (*http.Response, error) {
	if !e.resultTarget(c.ResultURL) {
		return nil, invalid
	}
	var req *http.Request
	var err error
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
	return c.send(req, op, 15*time.Second, accepted...)
}

// Report sends an outcome after delivery acknowledgment. An identical
// previously accepted report is also success.
func (c ExecutorClient) Report(ctx context.Context, e Envelope, outcome string, message ...string) error {
	if !ValidOutcome(outcome) {
		return invalid
	}
	res, err := c.result(ctx, e, resultBody(outcome, message), "result", http.StatusOK, http.StatusCreated)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// ReportOutput reports success with the contract's output object. The optional
// message is shown in History.
func (c ExecutorClient) ReportOutput(ctx context.Context, e Envelope, output any, message ...string) error {
	body := map[string]any{"outcome": "succeeded", "output": output}
	if note := ResultMessage(strings.Join(message, "\n")); note != "" {
		body["message"] = note
	}
	res, err := c.result(ctx, e, body, "result", http.StatusOK, http.StatusCreated)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Download writes to staging storage. Discard the bytes on any error.
func (c ExecutorClient) Download(ctx context.Context, e Envelope, id string, dst io.Writer) error {
	return e.download(ctx, c.FilesOrigin, id, dst, c.Signer, c.Transport)
}

// exactReader fails unless src holds exactly the declared bytes. It withholds
// the last ones, so a source with a wrong size never completes an upload.
type exactReader struct {
	src       *bufio.Reader
	remaining int64
}

func (r *exactReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n, err := r.src.Read(p[:min(int64(len(p)), r.remaining)])
	r.remaining -= int64(n)
	if r.remaining > 0 {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return n, err
	}
	if _, err := r.src.Peek(1); err != io.EOF {
		if err == nil {
			err = errors.New("upload source exceeds its declared size")
		}
		return 0, err
	}
	return n, nil
}

var uploadGrant = regexp.MustCompile("^aku_[A-Za-z0-9_-]{43}$")

// UploadOutput reserves a generated file, streams its bytes and returns the
// UUID for ReportOutput. A ready reservation reuses its original bytes.
func (c ExecutorClient) UploadOutput(ctx context.Context, e Envelope, file OutputUpload, src io.Reader) (string, error) {
	if !filesOrigin(c.FilesOrigin) || file.Size <= 0 || src == nil {
		return "", invalid
	}
	res, err := c.result(ctx, e, map[string]any{"upload": file}, "reservation", http.StatusCreated)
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
	// The wrapper also avoids handing ownership of an open file to net/http.
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, &exactReader{bufio.NewReader(src), file.Size})
	if err != nil {
		return "", err
	}
	req.ContentLength = file.Size
	req.Header.Set("Authorization", "Bearer "+grant.Token)
	req.Header.Set("Content-Type", file.ContentType)
	req.Header.Set("If-None-Match", "*")
	uploaded, err := c.send(req, "upload", 5*time.Minute, http.StatusCreated)
	if err != nil {
		return "", err
	}
	_ = uploaded.Body.Close()
	return reply.ID, nil
}
