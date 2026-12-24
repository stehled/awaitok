package webhook_test

import (
	"awaitok/pkg/webhook"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFileAccessSignatures(t *testing.T) {
	for _, profile := range []string{webhook.Ed25519, webhook.MLDSA44, webhook.Hybrid} {
		t.Run(profile, func(t *testing.T) {
			s, v := profiles(t, "files")
			s.Profile, v.Profile = profile, profile
			now := v.Now()
			grant := webhook.FileAccess{Token: "akd_" + strings.Repeat("a", 43), Expires: now.Unix() + 30}
			var e webhook.Envelope
			if err := json.Unmarshal([]byte(body), &e); err != nil {
				t.Fatal(err)
			}
			e.Files = []webhook.File{{ID: "6f0b976d-b00e-40be-b88f-63bc2dfa0029", Filename: "file.txt", Size: 4, ContentType: "text/plain", SHA256: strings.Repeat("a", 64)}}
			data, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			request := func() *http.Request {
				r, err := s.NewFileRequest(t.Context(), target, key, data, now, grant)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			execution := "ake_" + strings.Repeat("x", 43)
			for _, tamper := range []bool{false, true} {
				r, err := s.NewExecutionRequest(t.Context(), target, key, data, now, grant, execution)
				if err != nil {
					t.Fatal(err)
				}
				if tamper {
					r.Header.Set("AwaitOK-Execution-ID", "ake_"+strings.Repeat("y", 43))
				}
				event, _, err := v.Verify(r)
				if tamper && err == nil || !tamper && (err != nil || event.ExecutionID != execution || event.Access != grant) {
					t.Fatal("execution id binding", err)
				}
			}
			result := webhook.ResultAccess{Token: "akr_" + strings.Repeat("b", 43), Expires: now.Unix() + 60}
			for _, header := range []string{"", "AwaitOK-Result-Token", "AwaitOK-Result-Expires"} {
				r, err := s.NewDeliveryRequest(t.Context(), target, key, data, now, grant, execution, result)
				if err != nil {
					t.Fatal(err)
				}
				if header != "" {
					r.Header.Del(header)
				}
				e, _, err := v.Verify(r)
				if header == "" && (err != nil || e.ResultAccess != result || e.Access != grant) || header != "" && err == nil {
					t.Fatal("result grant signature", header, err)
				}
			}
			verified, _, err := v.Verify(request())
			if err != nil || verified.Access != grant {
				t.Fatal("grant verification", err)
			}
			for _, header := range []string{"AwaitOK-Files-Token", "AwaitOK-Files-Expires"} {
				r := request()
				r.Header.Add(header, r.Header.Get(header))
				if _, _, err = v.Verify(r); err == nil {
					t.Fatal("duplicate header", header)
				}
				r = request()
				r.Header.Del(header)
				if _, _, err = v.Verify(r); err == nil {
					t.Fatal("missing header", header)
				}
			}
			v.Now = func() time.Time { return now.Add(30 * time.Second) }
			if _, _, err := v.Verify(request()); err == nil {
				t.Fatal("expired grant")
			}
		})
	}
}

func TestDownloadVerifiesStagedBytes(t *testing.T) {
	id := "6f0b976d-b00e-40be-b88f-63bc2dfa0029"
	e := webhook.Envelope{ActionID: "5562f85c-1d3c-4c36-801b-fd3e2f6d0488", Revision: 2,
		Files:  []webhook.File{{ID: id, Filename: "note.txt", ContentType: "text/plain", Size: 4, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("note")))}},
		Access: webhook.FileAccess{Token: "akd_" + strings.Repeat("a", 43), Expires: time.Now().Unix() + 60}}
	for _, content := range []string{"note", "nope", "not", "notes", "redirect"} {
		t.Run(content, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					t.Error("redirect followed")
					return
				}
				if content == "redirect" {
					http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
					return
				}
				_, _ = io.WriteString(w, content)
			}))
			defer server.Close()
			err := e.Download(t.Context(), server.URL, id, io.Discard)
			if (err == nil) != (content == "note") {
				t.Fatal("unexpected integrity check", err)
			}
		})
	}
}

func TestDownloadProof(t *testing.T) {
	for _, profile := range []string{webhook.Ed25519, webhook.MLDSA44, webhook.Hybrid} {
		t.Run(profile, func(t *testing.T) {
			s, v := profiles(t, "executor")
			s.Profile, v.Profile = profile, profile
			v.TargetURI = "https://files.example.org/v1/actions/one/revisions/1/files/two"
			now := v.Now()
			makeRequest := func(method string) *http.Request {
				req, err := http.NewRequest(method, v.TargetURI, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer akd_"+strings.Repeat("a", 43))
				req.Header.Set("Range", "bytes=0-9")
				if err := s.SignDownload(req, now); err != nil {
					t.Fatal(err)
				}
				return req
			}
			req := makeRequest(http.MethodGet)
			nonce, end, err := v.VerifyDownload(req)
			if err != nil || nonce == "" || end != now.Unix()+60 {
				t.Fatal("invalid download proof", err)
			}
			other, _, err := v.VerifyDownload(makeRequest(http.MethodHead))
			if err != nil || nonce == other {
				t.Fatal("HEAD or nonce reuse", err)
			}
			for name, change := range map[string]func(*http.Request){
				"token":           func(r *http.Request) { r.Header.Set("Authorization", "Bearer akd_"+strings.Repeat("b", 43)) },
				"range":           func(r *http.Request) { r.Header.Set("Range", "bytes=0-10") },
				"removed range":   func(r *http.Request) { r.Header.Del("Range") },
				"duplicate range": func(r *http.Request) { r.Header.Add("Range", "bytes=0-9") },
				"method":          func(r *http.Request) { r.Method = http.MethodHead },
				"uri":             func(r *http.Request) { r.URL.Path += "/other" },
				"signature":       func(r *http.Request) { r.Header.Del("Signature") },
			} {
				changed := req.Clone(t.Context())
				change(changed)
				if _, _, err := v.VerifyDownload(changed); err == nil {
					t.Fatalf("accepted modified %s", name)
				}
			}
			_, wrong := profiles(t, "executor")
			wrong.Profile, wrong.TargetURI = profile, v.TargetURI
			if _, _, err := wrong.VerifyDownload(req); err == nil {
				t.Fatal("wrong public key")
			}
			v.Now = func() time.Time { return now.Add(time.Minute) }
			if _, _, err := v.VerifyDownload(req); err == nil {
				t.Fatal("expired signature")
			}
		})
	}
}
