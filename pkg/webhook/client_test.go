package webhook_test

import (
	"awaitok/pkg/webhook"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecutorClient(t *testing.T) {
	for _, mode := range []string{"bearer", webhook.Ed25519, webhook.MLDSA44, webhook.Hybrid} {
		t.Run(mode, func(t *testing.T) {
			signer, verifier := profiles(t, "client")
			signer.Profile, verifier.Profile, verifier.Now = mode, mode, nil
			const id = "6f0b976d-b00e-40be-b88f-63bc2dfa0029"
			const path = "/v1/uploads/" + id + "/content"
			token := "aku_" + strings.Repeat("x", 43)
			e := webhook.Envelope{ActionID: "5562f85c-1d3c-4c36-801b-fd3e2f6d0488", Revision: 2, ConnectionID: "billing", ConfigSHA256: strings.Repeat("a", 64), ExecutionID: "ake_" + strings.Repeat("a", 43)}
			if mode == "bearer" {
				e.ResultAccess = webhook.ResultAccess{Token: "akr_" + strings.Repeat("b", 43), Expires: time.Now().Unix() + 300}
			}
			var uploads, reports atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					if r.URL.Path != "/v1/actions/"+e.ActionID+"/revisions/2/files/"+id || r.Header.Get("Authorization") != "Bearer akd_"+strings.Repeat("a", 43) {
						t.Error("wrong download")
						w.WriteHeader(401)
						return
					}
					if mode != "bearer" {
						v := verifier
						v.TargetURI = "https://" + r.Host + r.URL.Path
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
					data, err := io.ReadAll(r.Body)
					if err != nil || string(data) != "PDF!" || r.ContentLength != 4 || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Content-Type") != "application/pdf" || r.Header.Get("If-None-Match") != "*" {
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
					_, _ = fmt.Fprintf(w, `{"file_id":%q,"status":"pending_upload","upload":{"url":%q,"method":"PUT","token":%q,"expires_at":%d}}`, id, "https://"+r.Host+path, token, time.Now().Unix()+300)
					return
				}
				if payload.Outcome == "succeeded" && payload.Output["pdf"] == id {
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
			}))
			defer server.Close()
			c := webhook.ExecutorClient{ResultURL: server.URL + "/v1/results/billing", FilesOrigin: server.URL, Transport: server.Client().Transport}
			if mode != "bearer" {
				c.Signer = &signer
			}
			file := webhook.OutputUpload{Path: "/pdf", Filename: "file.pdf", ContentType: "application/pdf", Size: 4}
			for i := 0; i < 2; i++ {
				got, err := c.UploadOutput(t.Context(), e, file, strings.NewReader("PDF!"))
				if err != nil || got != id {
					t.Fatal(got, err)
				}
			}
			if err := c.ReportOutput(t.Context(), e, map[string]string{"pdf": id}); err != nil {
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
					testNativeClient(t, lang, server, signer, e, id)
					if uploads.Load() != 1 || reports.Load() != 2 {
						t.Fatal("unexpected native transfers", lang)
					}
				}
			}
		})
	}
}

func TestExecutorClientRejectsBadReservations(t *testing.T) {
	for _, mode := range []string{"origin", "path", "expired", "redirect", "put-redirect", "conflict"} {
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
			c := webhook.ExecutorClient{ResultURL: s.URL + "/v1/results/test", FilesOrigin: s.URL, Transport: s.Client().Transport}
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
