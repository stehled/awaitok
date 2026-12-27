package webhook_test

import (
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecutorClient(t *testing.T) {
	for _, mode := range []string{"bearer", webhook.Ed25519, webhook.MLDSA44, webhook.Hybrid} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			signer, verifier := profiles(t, "client")
			signer.Profile, verifier.Profile, verifier.Now = mode, mode, nil
			const id = "6f0b976d-b00e-40be-b88f-63bc2dfa0029"
			const path = "/v1/uploads/" + id + "/content"
			content := strings.Repeat("PDF!", 65537)
			token := "aku_" + strings.Repeat("x", 43)
			e := webhook.Envelope{ActionID: "5562f85c-1d3c-4c36-801b-fd3e2f6d0488", Revision: 2, ConnectionID: "billing", ConfigSHA256: strings.Repeat("a", 64), ExecutionID: "ake_" + strings.Repeat("a", 43)}
			if mode == "bearer" {
				e.ResultAccess = webhook.ResultAccess{Token: "akr_" + strings.Repeat("b", 43), Expires: time.Now().Unix() + 300}
			}
			var uploads, reports atomic.Int32
			var files string
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					if r.URL.Path != "/v1/actions/"+e.ActionID+"/revisions/2/files/"+id || r.Header.Get("Authorization") != "Bearer akd_"+strings.Repeat("a", 43) {
						t.Error("wrong download")
						w.WriteHeader(401)
						return
					}
					if mode != "bearer" {
						v := verifier
						v.TargetURI = files + r.URL.Path
						if _, _, err := v.VerifyDownload(r); err != nil {
							t.Error(err)
							w.WriteHeader(401)
							return
						}
					}
					_, _ = w.Write([]byte{0, 10, 255})
					return
				}
				if r.Method == "PUT" && r.URL.Path == path {
					// An aborted TLS upload may otherwise only surface at the next keepalive.
					_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(3 * time.Second))
					data, err := io.ReadAll(r.Body)
					if err != nil {
						return // The client aborted a source with a wrong size.
					}
					if string(data) != content || r.ContentLength != int64(len(content)) || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Content-Type") != "application/pdf" || r.Header.Get("If-None-Match") != "*" {
						t.Error("wrong upload")
					}
					uploads.Add(1)
					w.WriteHeader(201)
					return
				}
				if r.Method != "POST" || r.URL.Path != "/v1/results/billing" || r.Header.Get("AwaitOK-Execution-ID") != e.ExecutionID {
					t.Error("wrong callback")
					w.WriteHeader(400)
					return
				}
				var raw []byte
				if mode == "bearer" {
					if r.Header.Get("Authorization") != "Bearer "+e.ResultAccess.Token {
						t.Error("wrong grant")
					}
					raw, _ = io.ReadAll(r.Body)
				} else {
					v := verifier
					v.TargetURI = "https://" + r.Host + r.URL.Path
					signed, _, err := v.Verify(r)
					if err != nil || signed.Type != "awaitok.result.v1" || signed.ActionID != e.ActionID || signed.ConfigSHA256 != e.ConfigSHA256 {
						t.Error("bad signature", err)
						w.WriteHeader(401)
						return
					}
					raw = signed.Payload
				}
				var payload struct {
					Upload           webhook.OutputUpload
					Output           map[string]string
					Outcome, Message string
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Error(err)
				}
				if payload.Outcome == "soft_fail" {
					w.WriteHeader(409)
					return
				}
				if payload.Outcome == "succeeded" && payload.Output == nil {
					http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
					return
				}
				if payload.Upload.Path == "/pdf" {
					w.WriteHeader(201)
					if uploads.Load() > 0 {
						_, _ = fmt.Fprintf(w, `{"file_id":%q,"status":"ready"}`, id)
						return
					}
					_, _ = fmt.Fprintf(w, `{"file_id":%q,"status":"pending_upload","upload":{"url":%q,"method":"PUT","token":%q,"expires_at":%d}}`, id, files+path, token, time.Now().Unix()+300)
					return
				}
				if payload.Outcome == "succeeded" && payload.Output["pdf"] == id && payload.Message == "issued" {
					reports.Add(1)
					w.WriteHeader(201)
					return
				}
				if payload.Outcome == "hard_fail" && payload.Message == "declined" {
					reports.Add(1)
					w.WriteHeader(200)
					return
				}
				w.WriteHeader(400)
			})
			server := httptest.NewTLSServer(handler)
			defer server.Close()
			files = server.URL
			if mode == webhook.Ed25519 {
				// A shared network namespace serves files over loopback HTTP.
				local := httptest.NewServer(handler)
				defer local.Close()
				files = local.URL
			}
			c := webhook.ExecutorClient{ResultURL: server.URL + "/v1/results/billing", FilesOrigin: files, Transport: server.Client().Transport}
			if mode != "bearer" {
				c.Signer = &signer
			}
			file := webhook.OutputUpload{Path: "/pdf", Filename: "file.pdf", ContentType: "application/pdf", Size: int64(len(content))}
			for i := 0; i < 2; i++ {
				got, err := c.UploadOutput(t.Context(), e, file, strings.NewReader(content))
				if err != nil || got != id {
					t.Fatal(got, err)
				}
			}
			checkTransfers(t, c, e, id, content, &uploads)
			// The declared size must match the source, or nothing gets sealed.
			for _, size := range []int64{file.Size - 1, file.Size + 1} {
				uploads.Store(0)
				wrong := file
				wrong.Size = size
				if _, err := c.UploadOutput(t.Context(), e, wrong, strings.NewReader(content)); err == nil || uploads.Load() != 0 {
					t.Fatal("accepted a wrong upload size", size, err)
				}
			}
			uploads.Store(1)
			if err := c.ReportOutput(t.Context(), e, map[string]string{"pdf": id}, "issued"); err != nil {
				t.Fatal(err)
			}
			if err := c.Report(t.Context(), e, "hard_fail", "declined"); err != nil {
				t.Fatal(err)
			}
			if uploads.Load() != 1 || reports.Load() != 2 {
				t.Fatal("unexpected transfers")
			}
			if os.Getenv("AWAITOK_NATIVE_SDK") == "1" {
				for _, lang := range []string{"python3", "node"} {
					uploads.Store(0)
					reports.Store(0)
					testNativeClient(t, lang, server, signer, e, id, files)
					if uploads.Load() != 1 || reports.Load() != 2 {
						t.Fatal("unexpected native transfers", lang)
					}
				}
			}
		})
	}
}

// checkTransfers covers the file and in-memory helpers with one real upload each.
func checkTransfers(t *testing.T, c webhook.ExecutorClient, e webhook.Envelope, id, content string, uploads *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "file.pdf")
	if err := os.WriteFile(source, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	uploads.Store(0)
	if got, err := c.UploadFile(t.Context(), e, "/pdf", source, "application/pdf"); err != nil || got != id || uploads.Load() != 1 {
		t.Fatal("upload file", got, err)
	}
	uploads.Store(0)
	if got, err := c.UploadBytes(t.Context(), e, "/pdf", "file.pdf", "application/pdf", []byte(content)); err != nil || got != id || uploads.Load() != 1 {
		t.Fatal("upload bytes", got, err)
	}
	if _, err := c.UploadFile(t.Context(), e, "/pdf", dir, "application/pdf"); err == nil {
		t.Fatal("uploaded a directory")
	}
	want := []byte{0, 10, 255}
	e.Access = webhook.FileAccess{Token: "akd_" + strings.Repeat("a", 43), Expires: time.Now().Unix() + 300}
	e.Files = []webhook.File{{ID: id, Filename: "input.pdf", ContentType: "application/pdf", Size: 3, SHA256: fmt.Sprintf("%x", sha256.Sum256(want))}}
	if got, err := c.DownloadBytes(t.Context(), e, id, 3); err != nil || !bytes.Equal(got, want) {
		t.Fatal("download bytes", got, err)
	}
	if _, err := c.DownloadBytes(t.Context(), e, id, 2); err == nil {
		t.Fatal("ignored the download limit")
	}
	target := filepath.Join(dir, "input.pdf")
	if err := c.DownloadFile(t.Context(), e, id, target); err != nil {
		t.Fatal(err)
	}
	e.Files[0].SHA256 = strings.Repeat("0", 64)
	if err := c.DownloadFile(t.Context(), e, id, target); err == nil {
		t.Fatal("published a corrupt file")
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, want) {
		t.Fatal("replaced the existing file", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatal("left staging files", entries, err)
	}
}

func TestExecutorClientRejectsBadReservations(t *testing.T) {
	for _, mode := range []string{"origin", "path", "plain", "expired", "redirect", "put-redirect", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			const id = "6f0b976d-b00e-40be-b88f-63bc2dfa0029"
			var puts atomic.Int32
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect" {
					t.Error("followed redirect")
					w.WriteHeader(500)
					return
				}
				if r.Method == "PUT" {
					puts.Add(1)
					http.Redirect(w, r, "/redirect", http.StatusSeeOther)
					return
				}
				if mode == "redirect" {
					http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
					return
				}
				if mode == "conflict" {
					w.WriteHeader(409)
					return
				}
				target := "https://" + r.Host + "/v1/uploads/" + id + "/content"
				expires := time.Now().Unix() + 300
				switch mode {
				case "origin":
					target = "https://other.invalid/" + id
				case "path":
					target += "?extra"
				case "expired":
					expires = 1
				}
				w.WriteHeader(201)
				_, _ = fmt.Fprintf(w, `{"status":"pending_upload","file_id":%q,"upload":{"url":%q,"token":%q,"expires_at":%d,"method":"PUT"}}`, id, target, "aku_"+strings.Repeat("x", 43), expires)
			}))
			defer s.Close()
			origin := s.URL
			if mode == "plain" {
				origin = "http://files.example"
			}
			c := webhook.ExecutorClient{ResultURL: s.URL + "/v1/results/test", FilesOrigin: origin, Transport: s.Client().Transport}
			e := webhook.Envelope{ConnectionID: "test", ExecutionID: "ake_" + strings.Repeat("a", 43), ResultAccess: webhook.ResultAccess{Token: "akr_" + strings.Repeat("a", 43), Expires: time.Now().Unix() + 300}}
			_, err := c.UploadOutput(t.Context(), e, webhook.OutputUpload{Path: "/pdf", Filename: "a.pdf", ContentType: "application/pdf", Size: 1}, strings.NewReader("a"))
			if err == nil || (mode == "put-redirect") != (puts.Load() == 1) {
				t.Fatal(err, puts.Load())
			}
			var status *webhook.HTTPError
			if mode == "conflict" && (!errors.As(err, &status) || status.Status != 409) {
				t.Fatal(err)
			}
		})
	}
}
